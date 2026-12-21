package audit

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const maxAuditLogBytes int64 = 256 << 20
const AuditKeyPath = "/etc/stepanel-audit.key"
const emptyAuditLockStaleAfter = time.Second
const fullAuditVerifyInterval = 15 * time.Minute

func fullAuditVerificationDue(lastVerifiedNS int64, now time.Time) bool {
	if lastVerifiedNS <= 0 {
		return true
	}
	lastVerified := time.Unix(0, lastVerifiedNS)
	return lastVerified.After(now) || now.Sub(lastVerified) >= fullAuditVerifyInterval
}

var mu sync.Mutex

// health describes the audit writer's persistence state. LastError is the
// result of the most recent append, so readiness recovers once writes
// succeed again; FailureCount and LastFailure are kept for the life of the
// process so an earlier failure stays visible after recovery.
var health Health

// auditKeyPath is used by tests to mock the key file location
var auditKeyPath = AuditKeyPath

var (
	auditMkdirAll         = os.MkdirAll
	auditStat             = os.Lstat
	auditCreateTemp       = os.CreateTemp
	auditRename           = os.Rename
	auditOpen             = os.Open
	auditOpenFile         = os.OpenFile
	auditChmod            = func(file *os.File, mode os.FileMode) error { return file.Chmod(mode) }
	auditWrite            = func(file *os.File, data []byte) (int, error) { return file.Write(data) }
	auditLockWrite        = func(file *os.File, data []byte) (int, error) { return file.Write(data) }
	auditSync             = func(file *os.File) error { return file.Sync() }
	auditClose            = func(file *os.File) error { return file.Close() }
	auditLockSleep        = time.Sleep
	auditLockTries        = 300
	auditProcessStartTime = processStartTime
)

type defaultLogger struct {
	path string
}

func New(path string) Logger {
	return &defaultLogger{path: path}
}

func (l *defaultLogger) Log(ctx context.Context, action, target, detail string) error {
	return l.LogAs(ctx, "system", action, target, detail)
}

func (l *defaultLogger) LogAs(ctx context.Context, actor, action, target, detail string) error {
	if strings.TrimSpace(l.path) == "" {
		return nil
	}
	waitStart := time.Now()
	mu.Lock()
	defer mu.Unlock()
	writeStart := time.Now()
	err := l.appendEvent(actor, action, target, detail)
	now := time.Now().UTC()
	health.Writes++
	health.LockWait += writeStart.Sub(waitStart)
	health.WriteTime += now.Sub(writeStart)
	health.LastError = err
	if err != nil {
		health.FailureCount++
		health.LastFailure = now
	} else {
		health.LastSuccess = now
	}
	return err
}

// PersistenceError reports whether the most recent audit append failed.
func (l *defaultLogger) PersistenceError() error {
	mu.Lock()
	defer mu.Unlock()
	return health.LastError
}

// Health is a snapshot of audit persistence for this process. Writes counts
// every append attempt; LockWait is the cumulative time appends waited for
// the in-process writer lock, and WriteTime the cumulative time spent
// appending once it was held (including the cross-process file lock).
type Health struct {
	LastError    error
	LastFailure  time.Time
	LastSuccess  time.Time
	FailureCount uint64
	Writes       uint64
	LockWait     time.Duration
	WriteTime    time.Duration
}

func currentHealth() Health {
	mu.Lock()
	defer mu.Unlock()
	return health
}

func (l *defaultLogger) appendEvent(actor, action, target, detail string) error {
	if actor == "" || action == "" {
		return errors.New("audit actor and action are required")
	}

	_, unlock, err := l.acquireLock()
	if err != nil {
		return fmt.Errorf("audit lock: %w", err)
	}
	defer unlock()

	actor = truncateValue(actor, 128)
	action = truncateValue(action, 128)
	target = truncateValue(target, 512)
	detail = truncateValue(detail, 4096)

	root := filepath.Dir(l.path)
	if err := auditMkdirAll(root, 0750); err != nil {
		return err
	}

	statePath := l.path + ".state"
	if info, statErr := auditStat(l.path); statErr == nil {
		if !info.Mode().IsRegular() {
			return errors.New("audit log path must be a regular file")
		}
		if info.Size() >= maxAuditLogBytes {
			return errors.New("audit log exceeds the 256 MiB retention limit; rotate it after verification")
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}

	s, err := l.loadState(statePath)
	if err != nil {
		return err
	}

	if s.Version == 0 {
		keyCheck, err := auditKeyCheck()
		if err != nil {
			return err
		}
		if info, statErr := auditStat(l.path); statErr == nil && info.Size() > 0 {
			legacy := l.path + ".legacy-" + time.Now().UTC().Format("20060102-150405")
			if err := auditRename(l.path, legacy); err != nil {
				return fmt.Errorf("preserve legacy audit log: %w", err)
			}
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		s = state{Version: 1, KeyCheck: keyCheck}
	}

	info, statErr := auditStat(l.path)
	checkpointMatches := statErr == nil && s.LastValidatedSize == info.Size() && s.LastValidatedSize > 0 &&
		s.LastValidatedModTimeNS == info.ModTime().UnixNano()
	fullVerificationDue := fullAuditVerificationDue(s.LastFullVerifyTimeNS, time.Now())
	if checkpointMatches && !fullVerificationDue {
	} else {
		s, err = l.reconcileTail(s)
		if err != nil {
			return err
		}
		s.LastFullVerifyTimeNS = time.Now().UTC().UnixNano()
		s.LastValidatedSize = 0
		s.LastValidatedModTimeNS = 0
		if info, statErr := auditStat(l.path); statErr == nil {
			s.LastValidatedSize = info.Size()
			s.LastValidatedModTimeNS = info.ModTime().UnixNano()
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}

	event := Event{
		Time:         time.Now().UTC().Format(time.RFC3339Nano),
		Sequence:     s.Sequence + 1,
		Actor:        actor,
		Action:       action,
		Target:       target,
		Detail:       detail,
		PreviousHash: s.Hash,
	}

	var hashErr error
	event.Hash, hashErr = hashEvent(event)
	if hashErr != nil {
		return hashErr
	}

	line, err := json.Marshal(event)
	if err != nil {
		return err
	}

	file, err := auditOpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}

	payload := append(line, '\n')
	if written, writeErr := auditWrite(file, payload); writeErr != nil {
		err = writeErr
	} else if written != len(payload) {
		err = io.ErrShortWrite
	} else {
		err = auditSync(file)
	}
	if closeErr := auditClose(file); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := syncAuditDirectory(root); err != nil {
		return err
	}

	finalSize := int64(0)
	finalModTimeNS := int64(0)
	if info, statErr := os.Stat(l.path); statErr == nil {
		finalSize = info.Size()
		finalModTimeNS = info.ModTime().UnixNano()
	}

	// Always re-sign with the current key, which completes a key rotation.
	currentKeyCheck, err := auditKeyCheck()
	if err != nil {
		return err
	}
	return l.writeState(statePath, state{
		Version:                1,
		Sequence:               event.Sequence,
		Hash:                   event.Hash,
		FirstSequence:          s.FirstSequence,
		FirstPreviousHash:      s.FirstPreviousHash,
		KeyCheck:               currentKeyCheck,
		LastValidatedSize:      finalSize,
		LastValidatedModTimeNS: finalModTimeNS,
		LastFullVerifyTimeNS:   s.LastFullVerifyTimeNS,
	})
}

func (l *defaultLogger) acquireLock() (string, func() error, error) {
	lockFile := l.path + ".lock"

	for attempts := 0; attempts < auditLockTries; attempts++ {
		unlock, err := createAuditLock(lockFile)
		if err == nil {
			return lockFile, unlock, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("create audit lock: %w", err)
		}
		if reclaimStaleLock(lockFile) {
			continue
		}
		auditLockSleep(100 * time.Millisecond)
	}
	return "", nil, errors.New("timeout acquiring audit lock")
}

// createAuditLock writes complete owner metadata to a private temporary inode
// before hard-linking it into the shared lock path. O_CREATE|O_EXCL followed
// by Write exposes a zero-byte lock if a process is killed between those
// syscalls; every other process then treats that unowned file as permanently
// held. Link publishes the already-written contents atomically while still
// failing if another process owns the lock. Keep the inode open until release
// so its identity cannot be reused after unlink.
func createAuditLock(lockPath string) (func() error, error) {
	temp, err := auditCreateTemp(filepath.Dir(lockPath), ".audit-lock-*")
	if err != nil {
		return nil, err
	}
	tempPath := temp.Name()
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tempPath)
			_ = auditClose(temp)
		}
	}()
	metadata := fmt.Sprintf("%d %d %s", os.Getpid(), processStartTime(os.Getpid()), kernelBootID())
	written, writeErr := auditLockWrite(temp, []byte(metadata))
	if writeErr != nil {
		return nil, fmt.Errorf("write audit lock metadata: %w", writeErr)
	}
	if written != len(metadata) {
		return nil, errors.New("write audit lock metadata: short write")
	}
	if err := auditSync(temp); err != nil {
		return nil, fmt.Errorf("sync audit lock metadata: %w", err)
	}
	if err := os.Link(tempPath, lockPath); err != nil {
		return nil, err
	}
	if err := os.Remove(tempPath); err != nil {
		_ = removeAuditLockIfSame(lockPath, temp)
		return nil, fmt.Errorf("remove temporary audit lock: %w", err)
	}
	published = true
	return func() error {
		removeErr := removeAuditLockIfSame(lockPath, temp)
		closeErr := auditClose(temp)
		if removeErr != nil {
			return removeErr
		}
		return closeErr
	}, nil
}

func removeAuditLockIfSame(lockPath string, owner *os.File) error {
	ownerInfo, err := owner.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(lockPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(ownerInfo, current) {
		return nil
	}
	return os.Remove(lockPath)
}

// reclaimStaleLock removes a lock left behind by a process that was killed
// while appending an audit event. Malformed and live-owner locks remain held;
// reclaim only a verifiably dead owner or an aged empty lock from an older
// version that published its path before writing owner metadata.
func reclaimStaleLock(lockFile string) bool {
	judged, err := os.Lstat(lockFile)
	if err != nil || !judged.Mode().IsRegular() {
		return false
	}
	contents, err := os.ReadFile(lockFile)
	if err != nil {
		return false
	}
	fields := strings.Fields(string(contents))
	if len(fields) == 0 {
		// Older versions could leave a zero-byte lock if they were stopped
		// after creating the path but before writing owner metadata. New locks
		// are atomically published with complete contents; only reclaim a
		// legacy empty lock after a short grace period and an inode/size recheck.
		if judged.Size() != 0 || time.Since(judged.ModTime()) < emptyAuditLockStaleAfter {
			return false
		}
		return removeLockIfUnchanged(lockFile, judged)
	}
	if len(fields) != 2 && len(fields) != 3 {
		return false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return false
	}
	startTime, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || startTime == 0 {
		return false
	}
	// A lock written during an earlier boot cannot have a live owner, even if
	// the PID and start tick happen to match a process from this boot. Only
	// trust that conclusion when the current boot ID is known.
	if bootID := kernelBootID(); len(fields) == 3 && bootID != "" && fields[2] != bootID {
		return removeLockIfUnchanged(lockFile, judged)
	}
	observedStartTime := auditProcessStartTime(pid)
	// An unreadable /proc entry is an unknown owner state, not evidence that
	// the owner exited. Reclaiming on a transient inspection failure can let
	// two service processes append from the same chain head.
	if observedStartTime == 0 {
		// /proc inspection can be restricted. Reclaim only when the kernel
		// independently confirms that this PID no longer exists.
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			return false
		}
	} else if observedStartTime == startTime {
		return false
	}
	return removeLockIfUnchanged(lockFile, judged)
}

// removeLockIfUnchanged removes lockFile only if it is still the inode that
// was judged stale. Another waiter may have reclaimed the same stale lock and
// published its own live lock in the meantime; removing by path alone would
// delete that live lock and admit two concurrent writers. The modification
// time and size recheck also guards against the freed inode number being
// reused by the new owner's lock file.
func removeLockIfUnchanged(lockFile string, judged os.FileInfo) bool {
	current, err := os.Lstat(lockFile)
	if err != nil || !os.SameFile(judged, current) || !current.ModTime().Equal(judged.ModTime()) || current.Size() != judged.Size() {
		return false
	}
	return os.Remove(lockFile) == nil
}

// kernelBootID returns the current kernel boot ID, or "" when it is
// unavailable (non-Linux or a restricted /proc). It is constant for the life
// of the process, so it is read once.
var kernelBootID = sync.OnceValue(func() string {
	return readBootID("/proc/sys/kernel/random/boot_id")
})

func readBootID(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func processStartTime(pid int) uint64 {
	if pid <= 0 {
		return 0
	}
	file, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return 0
	}
	closeParen := strings.LastIndexByte(string(data), ')')
	if closeParen < 0 {
		return 0
	}
	fields := strings.Fields(string(data[closeParen+1:]))
	if len(fields) <= 19 {
		return 0
	}
	startTime, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	return startTime
}

func syncAuditDirectory(root string) error {
	directory, err := auditOpen(root)
	if err != nil {
		return fmt.Errorf("open audit directory for sync: %w", err)
	}
	syncErr := auditSync(directory)
	closeErr := auditClose(directory)
	if syncErr != nil {
		return fmt.Errorf("sync audit directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close audit directory: %w", closeErr)
	}
	return nil
}

func (l *defaultLogger) reconcileTail(s state) (state, error) {
	file, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		s.FirstSequence = s.Sequence + 1
		s.FirstPreviousHash = s.Hash
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer file.Close()

	var first, last Event
	var previous *Event
	verifier, err := newChainVerifier()
	if err != nil {
		return s, err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)

	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return s, errors.New("audit log contains an invalid event")
		}
		if err := validateEvent(event); err != nil {
			return s, err
		}
		if err := verifier.verify(event); err != nil {
			return s, err
		}
		if previous != nil && (event.Sequence != previous.Sequence+1 || event.PreviousHash != previous.Hash) {
			return s, fmt.Errorf("audit chain breaks at event %d", event.Sequence)
		}
		if first.Sequence == 0 {
			first = event
		}
		last = event
		eventCopy := event
		previous = &eventCopy
	}

	if err := scanner.Err(); err != nil {
		return s, err
	}

	if last.Sequence == 0 {
		s.FirstSequence = s.Sequence + 1
		s.FirstPreviousHash = s.Hash
		return s, nil
	}

	if s.FirstSequence == 0 {
		s.FirstSequence = first.Sequence
		s.FirstPreviousHash = first.PreviousHash
	}

	if first.Sequence != s.FirstSequence || first.PreviousHash != s.FirstPreviousHash {
		return s, errors.New("audit log prefix does not match chain state")
	}

	if last.Sequence == s.Sequence {
		if last.Sequence > 0 && last.Hash != s.Hash {
			return s, errors.New("audit log tail does not match chain state")
		}
		return s, nil
	}

	if last.Sequence == s.Sequence+1 && last.PreviousHash == s.Hash {
		return state{
			Version:           1,
			Sequence:          last.Sequence,
			Hash:              last.Hash,
			FirstSequence:     s.FirstSequence,
			FirstPreviousHash: s.FirstPreviousHash,
			KeyCheck:          s.KeyCheck,
		}, nil
	}

	return s, errors.New("audit log and chain state are inconsistent")
}

func (l *defaultLogger) loadState(path string) (state, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state{}, nil
	}
	if err != nil {
		return state{}, err
	}

	keys, err := chainKeys()
	if err != nil {
		return state{}, err
	}

	var s state
	if err := json.Unmarshal(data, &s); err != nil || s.Version != 1 ||
		s.Sequence == 0 && s.Hash != "" ||
		s.Sequence > 0 && len(s.Hash) != sha256.Size*2 ||
		s.FirstSequence > s.Sequence+1 {
		return s, errors.New("invalid audit chain state")
	}
	// The state is signed with the key its key check names: the current key,
	// or a previous key until the first append after a rotation re-signs it.
	stateKey := -1
	for i, key := range keys {
		if hmac.Equal([]byte(s.KeyCheck), []byte(keyCheckWithKey(key))) {
			stateKey = i
			break
		}
	}
	if stateKey < 0 {
		return s, errors.New("invalid audit chain state")
	}
	s.signedWithPrevious = stateKey > 0

	expected, err := signStateWithKey(s, keys[stateKey])
	if err != nil || !hmac.Equal([]byte(s.Signature), []byte(expected)) {
		return s, errors.New("audit chain state has an invalid signature")
	}
	if s.LastValidatedSize > 0 {
		cacheSignature, cacheErr := signCacheStateWithKey(s, keys[stateKey])
		if cacheErr != nil || !hmac.Equal([]byte(s.CacheSignature), []byte(cacheSignature)) ||
			s.LastValidatedModTimeNS <= 0 || s.LastFullVerifyTimeNS <= 0 {
			// The cache is only an optimization. A missing or stale cache
			// signature must force a full chain reconciliation, never make the
			// signed audit state fail open.
			s.LastValidatedSize = 0
			s.LastValidatedModTimeNS = 0
			s.LastFullVerifyTimeNS = 0
			s.CacheSignature = ""
		}
	}

	return s, nil
}

func (l *defaultLogger) writeState(path string, s state) error {
	var err error
	if s.LastValidatedSize > 0 {
		s.CacheSignature, err = signCacheState(s)
		if err != nil {
			return err
		}
	} else {
		s.CacheSignature = ""
		s.LastValidatedModTimeNS = 0
		s.LastFullVerifyTimeNS = 0
	}
	s.Signature, err = signState(s)
	if err != nil {
		return err
	}

	data, err := json.Marshal(s)
	if err != nil {
		return err
	}

	root := filepath.Dir(path)
	temp, err := auditCreateTemp(root, ".audit-state-*.tmp")
	if err != nil {
		return err
	}

	tempName := temp.Name()
	defer os.Remove(tempName)

	if err = auditChmod(temp, 0600); err != nil {
		auditClose(temp)
		return fmt.Errorf("secure audit state file permissions: %w", err)
	}

	payload := append(data, '\n')
	if written, writeErr := auditWrite(temp, payload); writeErr != nil {
		auditClose(temp)
		return fmt.Errorf("write audit state: %w", writeErr)
	} else if written != len(payload) {
		auditClose(temp)
		return fmt.Errorf("write audit state: %w", io.ErrShortWrite)
	}

	if err = auditSync(temp); err != nil {
		auditClose(temp)
		return fmt.Errorf("sync audit state: %w", err)
	}

	if err = auditClose(temp); err != nil {
		return fmt.Errorf("close audit state: %w", err)
	}

	if err := auditRename(tempName, path); err != nil {
		return err
	}

	directory, err := auditOpen(root)
	if err != nil {
		return err
	}

	err = auditSync(directory)
	if closeErr := auditClose(directory); err == nil {
		err = closeErr
	}
	return err
}

func (l *defaultLogger) Verify(path string) (resultErr error) {
	reader := &defaultLogger{path: path}
	_, unlock, err := reader.acquireLock()
	if err != nil {
		return fmt.Errorf("audit lock: %w", err)
	}
	defer func() {
		if err := unlock(); resultErr == nil && err != nil {
			resultErr = fmt.Errorf("release audit lock: %w", err)
		}
	}()
	return reader.verifyLocked(path)
}

func (l *defaultLogger) verifyLocked(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	var first, previous *Event
	verifier, err := newChainVerifier()
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)

	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return err
		}
		if err := validateEvent(event); err != nil {
			return err
		}

		if err := verifier.verify(event); err != nil {
			return err
		}

		if previous != nil && (event.Sequence != previous.Sequence+1 || event.PreviousHash != previous.Hash) {
			return fmt.Errorf("audit chain breaks at event %d", event.Sequence)
		}

		eventCopy := event
		if first == nil {
			first = &eventCopy
		}
		previous = &eventCopy
	}

	if err := scanner.Err(); err != nil {
		return err
	}

	if previous == nil {
		return errors.New("audit log contains no signed events")
	}

	s, err := l.loadState(path + ".state")
	if err != nil {
		return err
	}

	if s.Sequence != previous.Sequence || s.Hash != previous.Hash {
		return errors.New("audit chain state does not match the log tail")
	}

	if first.Sequence != s.FirstSequence || first.PreviousHash != s.FirstPreviousHash {
		return errors.New("audit chain state does not match the log prefix")
	}

	return nil
}

func hashEvent(event Event) (string, error) {
	key, err := auditSigningKey()
	if err != nil {
		return "", err
	}
	return hashEventWithKey(event, key)
}

func hashEventWithKey(event Event, key []byte) (string, error) {
	event.Hash = ""
	data, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func auditKeyCheck() (string, error) {
	key, err := auditSigningKey()
	if err != nil {
		return "", err
	}
	return keyCheckWithKey(key), nil
}

func keyCheckWithKey(key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("stepanel-audit-state-key-check-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// chainKeys returns the current audit-chain key followed by the keys in
// STEPANEL_AUDIT_PREVIOUS_KEYS (newest first), which only verify.
func chainKeys() ([][]byte, error) {
	current, err := auditSigningKey()
	if err != nil {
		return nil, err
	}
	keys := [][]byte{current}
	for i, raw := range strings.Split(os.Getenv("STEPANEL_AUDIT_PREVIOUS_KEYS"), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if len(raw) < 32 {
			return nil, fmt.Errorf("STEPANEL_AUDIT_PREVIOUS_KEYS entry %d is shorter than 32 characters", i+1)
		}
		key := []byte(auditKeyPrefix + raw)
		for _, existing := range keys {
			if hmac.Equal(existing, key) {
				return nil, fmt.Errorf("STEPANEL_AUDIT_PREVIOUS_KEYS entry %d repeats the current or an earlier key", i+1)
			}
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// chainVerifier checks event signatures against the chain keys. Along the
// chain the signing key may only move to a newer key: once an event verifies
// under a key, no later event may verify only under an older one, so a
// retired key cannot extend the chain after a rotation.
type chainVerifier struct {
	keys   [][]byte
	oldest int
}

func newChainVerifier() (*chainVerifier, error) {
	keys, err := chainKeys()
	if err != nil {
		return nil, err
	}
	return &chainVerifier{keys: keys, oldest: len(keys) - 1}, nil
}

func (v *chainVerifier) verify(event Event) error {
	for i := 0; i <= v.oldest; i++ {
		expected, err := hashEventWithKey(event, v.keys[i])
		if err == nil && hmac.Equal([]byte(expected), []byte(event.Hash)) {
			v.oldest = i
			return nil
		}
	}
	return fmt.Errorf("audit event %d has an invalid signature", event.Sequence)
}

// ChainSignedWithPreviousKey reports whether the audit chain state at path
// is still signed with a key from STEPANEL_AUDIT_PREVIOUS_KEYS, so the next
// appended event completes a key rotation.
func ChainSignedWithPreviousKey(path string) (bool, error) {
	l := &defaultLogger{path: path}
	s, err := l.loadState(path + ".state")
	if err != nil {
		return false, err
	}
	return s.signedWithPrevious, nil
}

func signState(s state) (string, error) {
	key, err := auditSigningKey()
	if err != nil {
		return "", err
	}
	return signStateWithKey(s, key)
}

func signStateWithKey(s state, key []byte) (string, error) {
	// Keep the primary state signature byte-for-byte compatible with the v0.6
	// format. The cache hint is separately authenticated below so an older
	// binary can still verify and recover from a failed upgrade.
	s.LastValidatedSize = 0
	s.LastValidatedModTimeNS = 0
	s.LastFullVerifyTimeNS = 0
	s.CacheSignature = ""
	s.Signature = ""
	data, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("stepanel-audit-state-v1\x00"))
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func signCacheState(s state) (string, error) {
	key, err := auditSigningKey()
	if err != nil {
		return "", err
	}
	return signCacheStateWithKey(s, key)
}

func signCacheStateWithKey(s state, key []byte) (string, error) {
	data, err := json.Marshal(struct {
		Version           int    `json:"version"`
		Sequence          uint64 `json:"sequence"`
		Hash              string `json:"hash"`
		FirstSequence     uint64 `json:"first_sequence"`
		FirstPreviousHash string `json:"first_previous_hash"`
		KeyCheck          string `json:"key_check"`
		Size              int64  `json:"size"`
		ModTimeNS         int64  `json:"mod_time_ns,omitempty"`
		FullVerifyTimeNS  int64  `json:"full_verify_time_ns,omitempty"`
	}{
		Version:           s.Version,
		Sequence:          s.Sequence,
		Hash:              s.Hash,
		FirstSequence:     s.FirstSequence,
		FirstPreviousHash: s.FirstPreviousHash,
		KeyCheck:          s.KeyCheck,
		Size:              s.LastValidatedSize,
		ModTimeNS:         s.LastValidatedModTimeNS,
		FullVerifyTimeNS:  s.LastFullVerifyTimeNS,
	})
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("stepanel-audit-cache-v1\x00"))
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func auditSigningKey() ([]byte, error) {
	key := os.Getenv("STEPANEL_AUDIT_KEY")
	if key == "" {
		if data, err := os.ReadFile(auditKeyPath); err == nil {
			key = strings.TrimSpace(string(data))
		}
	}
	if len(key) < 32 {
		return nil, errors.New("an independent STEPANEL_AUDIT_KEY or protected audit key file with at least 32 characters is required")
	}
	return []byte(auditKeyPrefix + key), nil
}

// auditKeyPrefix domain-separates the audit-chain key from other uses.
const auditKeyPrefix = "stepanel-audit-v1\x00"

func truncateValue(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func validateEvent(event Event) error {
	if event.Sequence == 0 || strings.TrimSpace(event.Actor) == "" || strings.TrimSpace(event.Action) == "" {
		return errors.New("audit log contains an event with invalid identity or sequence")
	}
	if _, err := time.Parse(time.RFC3339Nano, event.Time); err != nil {
		return errors.New("audit log contains an invalid event timestamp")
	}
	return nil
}
