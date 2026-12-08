package stepanel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const cpmoveUploadChunkBytes int64 = 32 << 20
const cpmovePartialMetadataBytes int64 = 256 << 10

var errCPMoveSourceIntegrityMismatch = errors.New("committed archive does not match its original source manifest")

// resumableCPMoveUploadDemands reserves the bytes still to be uploaded plus
// the full archive expansion and site staging space. Bytes already uploaded
// consume real disk space and are therefore not reserved a second time.
func resumableCPMoveUploadDemands(cfg Config, size, uploaded int64) []capacityDemand {
	if size < 0 || uploaded < 0 || uploaded > size {
		return nil
	}
	remaining := uint64(size - uploaded)
	archive := uint64(size)
	return []capacityDemand{
		{Path: cfg.ImportRoot, Bytes: saturatingAdd(remaining, archive)},
		{Path: filepath.Join(cfg.WebRoot, "sites"), Bytes: archive},
	}
}

type resumableUploadWriter struct {
	dst         io.Writer
	written     int64
	reservation *capacityReservation
}

func (w *resumableUploadWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		w.written += int64(n)
		if reserveErr := w.reservation.consume(w.written); reserveErr != nil {
			return n, reserveErr
		}
	}
	return n, err
}

type stagedCPMoveUpload struct {
	ID              string `json:"id"`
	Filename        string `json:"filename"`
	Size            int64  `json:"size"`
	UploadedBytes   int64  `json:"uploaded_bytes"`
	Complete        bool   `json:"complete"`
	InspectionState string `json:"inspection_state,omitempty"`
	InspectionError string `json:"inspection_error,omitempty"`
	InspectionJobID string `json:"inspection_job_id,omitempty"`
	RestartRequired bool   `json:"restart_required,omitempty"`
	CreatedAt       string `json:"created_at"`
	ExpiresAt       string `json:"expires_at"`
}

type resumableCPMoveUpload struct {
	ID                 string    `json:"id"`
	Filename           string    `json:"filename"`
	Size               int64     `json:"size"`
	Owner              string    `json:"owner"`
	CreatedAt          time.Time `json:"created_at"`
	ExpiresAt          time.Time `json:"expires_at"`
	CommitVersion      int       `json:"commit_version,omitempty"`
	CommittedBytes     int64     `json:"committed_bytes,omitempty"`
	FingerprintVersion int       `json:"fingerprint_version,omitempty"`
	SourceFingerprint  string    `json:"source_fingerprint,omitempty"`
	ChunkSHA256        []string  `json:"chunk_sha256,omitempty"`
}

func cpmovePartialPath(root, id string) string    { return filepath.Join(root, "upload-"+id+".partial") }
func cpmoveUploadLockPath(root, id string) string { return filepath.Join(root, "upload-"+id+".lock") }
func cpmovePartialMetadataPath(root, id string) string {
	return filepath.Join(root, "upload-"+id+".partial.json")
}

const cpmoveUploadLockCoordinationName = ".cpmove-upload-lock-coordination.lock"

func acquireCPMoveUploadLock(root, id string, nonblocking bool) (*os.File, error) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		return nil, errors.New("invalid upload ID")
	}
	coordFD, err := syscall.Open(filepath.Join(root, cpmoveUploadLockCoordinationName), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	coord := os.NewFile(uintptr(coordFD), "cpmove-upload-lock-coordination")
	if coord == nil {
		_ = syscall.Close(coordFD)
		return nil, errors.New("could not open cPanel upload lock coordination")
	}
	for {
		if err := syscall.Flock(int(coord.Fd()), syscall.LOCK_EX); err != nil {
			_ = coord.Close()
			return nil, err
		}
		fd, openErr := syscall.Open(cpmoveUploadLockPath(root, id), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
		if openErr != nil {
			_ = syscall.Flock(int(coord.Fd()), syscall.LOCK_UN)
			_ = coord.Close()
			return nil, openErr
		}
		lock := os.NewFile(uintptr(fd), "cpmove-upload-lock")
		if lock == nil {
			_ = syscall.Close(fd)
			_ = syscall.Flock(int(coord.Fd()), syscall.LOCK_UN)
			_ = coord.Close()
			return nil, errors.New("could not open cPanel upload lock")
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			if closeErr := coord.Close(); closeErr != nil {
				_ = lock.Close()
				return nil, closeErr
			}
			return lock, nil
		} else {
			_ = lock.Close()
			unlockErr := syscall.Flock(int(coord.Fd()), syscall.LOCK_UN)
			if unlockErr != nil {
				_ = coord.Close()
				return nil, unlockErr
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
				_ = coord.Close()
				return nil, err
			}
			if nonblocking {
				_ = coord.Close()
				return nil, err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// cleanupCPMoveUploadLockArtifact reclaims an idle per-upload lock file while
// holding the same root coordination lock used by acquireCPMoveUploadLock.
// No process can have opened a competing inode during reclamation.
func cleanupCPMoveUploadLockArtifact(root, name string) (bool, error) {
	if !strings.HasPrefix(name, "upload-") || !strings.HasSuffix(name, ".lock") {
		return false, nil
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, "upload-"), ".lock")
	if !cpmoveUploadIDPattern.MatchString(id) {
		return true, nil
	}
	coordFD, err := syscall.Open(filepath.Join(root, cpmoveUploadLockCoordinationName), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return true, err
	}
	coord := os.NewFile(uintptr(coordFD), "cpmove-upload-lock-coordination")
	if coord == nil {
		_ = syscall.Close(coordFD)
		return true, errors.New("could not open cPanel upload lock coordination")
	}
	defer coord.Close()
	if err := syscall.Flock(int(coord.Fd()), syscall.LOCK_EX); err != nil {
		return true, err
	}
	defer syscall.Flock(int(coord.Fd()), syscall.LOCK_UN)
	lockFD, err := syscall.Open(cpmoveUploadLockPath(root, id), syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return true, nil
		}
		return true, err
	}
	lock := os.NewFile(uintptr(lockFD), "cpmove-upload-lock-cleanup")
	if lock == nil {
		_ = syscall.Close(lockFD)
		return true, errors.New("could not open cPanel upload lock for cleanup")
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return true, nil
		}
		return true, err
	}
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return true, errors.New("cPanel upload lock is not a regular file")
	}
	if err := os.Remove(cpmoveUploadLockPath(root, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	return true, nil
}

func readResumableCPMoveUpload(root, id string) (resumableCPMoveUpload, error) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		return resumableCPMoveUpload{}, errors.New("invalid upload ID")
	}
	data, err := readStateFile(cpmovePartialMetadataPath(root, id), cpmovePartialMetadataBytes)
	if err != nil {
		return resumableCPMoveUpload{}, err
	}
	var upload resumableCPMoveUpload
	if err := json.Unmarshal(data, &upload); err != nil || upload.ID != id || upload.Owner == "" || upload.Size < 1 || upload.Size > maxCPMoveUploadBytesSupported || filepath.Base(upload.Filename) != upload.Filename || strings.ContainsAny(upload.Filename, "\r\n\x00") || upload.CommitVersion < 0 || upload.CommitVersion > 1 || upload.CommitVersion == 1 && (upload.CommittedBytes < 0 || upload.CommittedBytes > upload.Size) || upload.FingerprintVersion < 0 || upload.FingerprintVersion > 1 || upload.FingerprintVersion == 1 && (len(upload.SourceFingerprint) != 2*sha256.Size || !validCPMoveChunkManifest(upload.Size, upload.ChunkSHA256) || upload.SourceFingerprint != cpmoveSourceFingerprint(upload.Size, upload.ChunkSHA256)) {
		return resumableCPMoveUpload{}, errors.New("invalid resumable upload metadata")
	}
	if time.Now().After(upload.ExpiresAt) {
		return resumableCPMoveUpload{}, errors.New("upload has expired")
	}
	return upload, nil
}

func validCPMoveChunkManifest(size int64, chunks []string) bool {
	if size < 1 || int64(len(chunks)) != (size+cpmoveUploadChunkBytes-1)/cpmoveUploadChunkBytes {
		return false
	}
	for _, chunk := range chunks {
		decoded, err := hex.DecodeString(chunk)
		if err != nil || len(decoded) != sha256.Size {
			return false
		}
	}
	return true
}

func cpmoveSourceFingerprint(size int64, chunks []string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "stepanel-cpmove-v1:%d:", size)
	for _, chunk := range chunks {
		_, _ = io.WriteString(h, strings.ToLower(chunk))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func persistCPMovePartial(root string, upload resumableCPMoveUpload) error {
	payload, err := json.Marshal(upload)
	if err != nil {
		return err
	}
	return writeAtomic(cpmovePartialMetadataPath(root, upload.ID), payload, 0600)
}

func recoverCPMoveCommittedOffset(root string, upload *resumableCPMoveUpload) (int64, error) {
	latest, err := readResumableCPMoveUpload(root, upload.ID)
	if err != nil || latest.Owner != upload.Owner {
		return 0, errors.New("partial upload metadata changed or is unavailable")
	}
	*upload = latest
	fd, err := syscall.Open(cpmovePartialPath(root, upload.ID), syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	file := os.NewFile(uintptr(fd), "cpmove-upload-recovery")
	if file == nil {
		_ = syscall.Close(fd)
		return 0, errors.New("could not open partial upload")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, errors.New("partial upload size is invalid")
	}
	offset := upload.CommittedBytes
	if upload.CommitVersion == 0 || upload.FingerprintVersion == 0 {
		offset = 0
	} else if info.Size() < offset {
		return 0, errors.New("partial upload is shorter than its committed offset")
	}
	if info.Size() != offset {
		if err := file.Truncate(offset); err != nil {
			return 0, err
		}
		if err := file.Sync(); err != nil {
			return 0, err
		}
	}
	if upload.CommitVersion == 0 {
		upload.CommitVersion = 1
		upload.CommittedBytes = offset
	}
	if err := persistCPMovePartial(root, *upload); err != nil {
		return 0, err
	}
	return offset, nil
}

// cpmoveUploads lists both completed archives and partial transfers for their
// authenticated owner. Partial bytes are private and cannot be inspected or
// imported until the declared length is received and the archive is validated.
func (a *App) cpmoveUploads(w http.ResponseWriter, r *http.Request) {
	owner := a.Auth.UsernameForRequest(r)
	if owner == "" {
		http.Error(w, "administrator identity is unavailable", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		a.listCPMoveUploads(w, r, owner)
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		a.startCPMoveUpload(w, r, owner)
	case http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		a.discardCPMoveUpload(w, r, owner)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *App) listCPMoveUploads(w http.ResponseWriter, r *http.Request, owner string) {
	entries, err := os.ReadDir(a.Config.ImportRoot)
	if err != nil {
		http.Error(w, "staged migration uploads are unavailable", http.StatusServiceUnavailable)
		return
	}
	uploads := make([]stagedCPMoveUpload, 0, 8)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(name, "upload-") && strings.HasSuffix(name, ".partial.json") {
			id := strings.TrimSuffix(strings.TrimPrefix(name, "upload-"), ".partial.json")
			partial, readErr := readResumableCPMoveUpload(a.Config.ImportRoot, id)
			if readErr != nil || partial.Owner != owner {
				continue
			}
			info, statErr := os.Lstat(cpmovePartialPath(a.Config.ImportRoot, id))
			if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > partial.Size {
				continue
			}
			committed := partial.CommittedBytes
			legacy := partial.CommitVersion == 0 || partial.FingerprintVersion == 0
			if legacy {
				committed = 0
			}
			if info.Size() < committed {
				continue
			}
			uploads = append(uploads, stagedCPMoveUpload{ID: id, Filename: partial.Filename, Size: partial.Size, UploadedBytes: committed, RestartRequired: legacy, CreatedAt: partial.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: partial.ExpiresAt.UTC().Format(time.RFC3339)})
			continue
		}
		if !strings.HasPrefix(name, "upload-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "upload-"), ".json")
		upload, readErr := readCPMoveUploadWithExpiration(a.Config.ImportRoot, id, false)
		if readErr != nil || upload.Owner != owner {
			continue
		}
		if time.Now().After(upload.ExpiresAt) {
			restoreActive, restoreErr := activeCPMoveRestoreReferencesUpload(a.Jobs, id)
			inspectionActive, inspectionErr := activeCPMoveInspectionReferencesUpload(a.Jobs, id)
			if restoreErr != nil || inspectionErr != nil || (!restoreActive && !inspectionActive) {
				continue
			}
		}
		info, statErr := os.Lstat(cpmoveUploadPath(a.Config.ImportRoot, id))
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != upload.Size {
			continue
		}
		inspectionState, inspectionError := a.reconcileCPMoveInspection(upload)
		uploads = append(uploads, stagedCPMoveUpload{ID: upload.ID, Filename: filepath.Base(upload.Filename), Size: upload.Size, UploadedBytes: upload.Size, Complete: true, InspectionState: inspectionState, InspectionError: inspectionError, InspectionJobID: upload.InspectionJobID, CreatedAt: upload.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: upload.ExpiresAt.UTC().Format(time.RFC3339)})
	}
	sort.Slice(uploads, func(i, j int) bool { return uploads[i].CreatedAt > uploads[j].CreatedAt })
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 100 {
			limit = n
		}
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}
	if filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q"))); filter != "" {
		filtered := uploads[:0]
		for _, upload := range uploads {
			if strings.Contains(strings.ToLower(upload.Filename), filter) {
				filtered = append(filtered, upload)
			}
		}
		uploads = filtered
	}
	total := len(uploads)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploads": uploads[offset:end], "total": total, "offset": offset, "limit": limit, "next_offset": end})
}

// reconcileCPMoveInspection reconciles the staged archive's cached state with
// its durable job record. The stable upload lock makes any persisted repair
// atomic with inspection, planning, discard, and retention operations.
func (a *App) reconcileCPMoveInspection(upload cpmoveUpload) (string, string) {
	state, detail := upload.InspectionState, upload.InspectionError
	lock, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, upload.ID, true)
	if lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
			return "pending", "Archive verification is currently running. Refresh shortly for its result."
		}
		return "unavailable", "Archive verification state could not be safely inspected. Refresh or contact your hosting provider."
	}
	defer lock.Close()
	current, err := readCPMoveUploadWithExpiration(a.Config.ImportRoot, upload.ID, false)
	if err != nil || current.Owner != upload.Owner {
		return "unavailable", "Staged archive metadata could not be re-read safely."
	}
	state, detail = current.InspectionState, current.InspectionError
	if state == "ready" && cpmoveUploadHasCurrentInspection(current) {
		return "ready", ""
	}
	if state == "failed" {
		if detail == "" {
			detail = "Archive verification failed. Discard this archive and upload a valid backup."
		}
		return "failed", detail
	}
	if state == "ready" {
		state, detail = "retryable", "The archive changed after verification. Verify it again before planning the migration."
	} else if state == "pending" || state == "retryable" || state == "unavailable" {
		switch {
		case current.InspectionJobID == "":
			active, activeErr := activeCPMoveInspectionReferencesUpload(a.Jobs, current.ID)
			if activeErr != nil {
				state, detail = "unavailable", "The verification queue could not be checked. Keep this archive and refresh later."
			} else if active {
				return "pending", ""
			} else {
				state, detail = "retryable", "Verification was marked pending without a durable operation ID. Retry verification."
			}
		case a.Jobs == nil:
			state, detail = "unavailable", "The durable verification job store is unavailable. Contact your hosting provider before retrying."
		default:
			job, found, getErr := a.Jobs.GetWithError(current.InspectionJobID)
			switch {
			case getErr != nil:
				state, detail = "unavailable", "The verification operation status could not be read. Refresh later; do not discard this archive while its state is unavailable."
			case !found:
				state, detail = "retryable", "The saved verification operation no longer exists. Retry verification."
			case job.State == "queued" || job.State == "running":
				return "pending", ""
			case job.State == "completed":
				if cpmoveUploadHasCurrentInspection(current) {
					state, detail = "ready", ""
					break
				}
				state, detail = "retryable", "Verification completed without a current inspection result. Retry verification before planning the migration."
			case job.State == "failed" || job.State == "cancelled" || job.State == "dead-letter":
				state, detail = "retryable", job.Error
				if detail == "" {
					detail = "Verification stopped before producing a result. Retry verification."
				}
			default:
				state, detail = "unavailable", "The durable verification operation has an unrecognized state. Contact your hosting provider."
			}
		}
	} else if state == "" {
		state, detail = "retryable", "This staged archive has not completed verification. Retry verification before planning the migration."
	} else if state != "retryable" && state != "unavailable" {
		state, detail = "unavailable", "The staged archive has an unrecognized verification state. Contact your hosting provider."
	}
	if state != current.InspectionState || detail != current.InspectionError {
		current.InspectionState, current.InspectionError = state, detail
		if err := persistCPMoveUpload(a.Config.ImportRoot, current); err != nil {
			return "unavailable", "Verification state needs reconciliation, but the repaired state could not be saved. Contact your hosting provider."
		}
	}
	return state, detail
}

func (a *App) discardCPMoveUpload(w http.ResponseWriter, r *http.Request, owner string) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/cpmove/uploads/"), "/")
	if !cpmoveUploadIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	lock, err := acquireCPMoveUploadLock(a.Config.ImportRoot, id, true)
	if err != nil {
		http.Error(w, "upload is currently active; try again when it finishes", http.StatusConflict)
		return
	}
	defer lock.Close()
	if a.Jobs == nil {
		http.Error(w, "operation job state is unavailable; staged archive was retained", http.StatusServiceUnavailable)
		return
	}
	restoreReferenced, refErr := activeCPMoveRestoreReferencesUpload(a.Jobs, id)
	if refErr != nil {
		http.Error(w, "restore job state is unavailable; staged archive was retained", http.StatusServiceUnavailable)
		return
	}
	inspectionReferenced, inspectErr := activeCPMoveInspectionReferencesUpload(a.Jobs, id)
	if inspectErr != nil {
		http.Error(w, "inspection job state is unavailable; staged archive was retained", http.StatusServiceUnavailable)
		return
	}
	if restoreReferenced {
		http.Error(w, "this archive is queued or in use by a restore; discard it after the restore finishes", http.StatusConflict)
		return
	}
	if inspectionReferenced {
		http.Error(w, "this archive is queued for verification; discard it after verification finishes", http.StatusConflict)
		return
	}
	if partial, err := readResumableCPMoveUpload(a.Config.ImportRoot, id); err == nil && partial.Owner == owner {
		for _, path := range []string{cpmovePartialPath(a.Config.ImportRoot, id), cpmovePartialMetadataPath(a.Config.ImportRoot, id)} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				http.Error(w, "could not discard staged upload", 500)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"discarded": true})
		return
	}
	if upload, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil && upload.Owner == owner {
		for _, path := range []string{cpmoveUploadPath(a.Config.ImportRoot, id), cpmoveUploadMetadataPath(a.Config.ImportRoot, id)} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				http.Error(w, "could not discard staged upload", 500)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"discarded": true})
		return
	}
	http.NotFound(w, r)
}

type durableCPMoveInspectionRequest struct {
	UploadID string `json:"upload_id"`
	Owner    string `json:"owner"`
}

func writeCPMoveInspectionAccepted(w http.ResponseWriter, uploadID, jobID string) {
	writeJSON(w, http.StatusAccepted, map[string]any{
		"upload_id": uploadID, "inspection_state": "pending", "inspection_job_id": jobID,
		"status_url": "/api/jobs/" + jobID,
	})
}

func activeCPMoveInspectionJob(jobs *Jobs, jobID string) (Job, bool, error) {
	if jobs == nil || jobID == "" {
		return Job{}, false, nil
	}
	job, ok, err := jobs.GetWithError(jobID)
	if err != nil || !ok {
		return Job{}, false, err
	}
	return job, job.State == "queued" || job.State == "running", nil
}

// ensureCPMoveInspectionJobLocked must be called while holding the stable
// per-upload lock. The idempotency key binds one inspection job to the exact
// published file identity so process restarts and request retries recover it.
func (a *App) ensureCPMoveInspectionJobLocked(upload *cpmoveUpload) (Job, error) {
	if a.Jobs == nil {
		return Job{}, errors.New("durable inspection queue is unavailable")
	}
	if upload.InspectionState == "failed" {
		return Job{}, errors.New(upload.InspectionError)
	}
	info, err := os.Stat(upload.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != upload.Size {
		return Job{}, errors.New("staged archive is unavailable for inspection")
	}
	if upload.InspectionState == "ready" && upload.Inspection != nil && upload.FileModTimeUnixNano == info.ModTime().UnixNano() {
		if upload.InspectionJobID != "" {
			job, ok, getErr := a.Jobs.GetWithError(upload.InspectionJobID)
			if getErr == nil && ok {
				return job, nil
			}
		}
		return Job{}, nil
	}
	if upload.InspectionState == "pending" && upload.InspectionJobID != "" {
		job, ok, getErr := a.Jobs.GetWithError(upload.InspectionJobID)
		if getErr == nil && ok && (job.State == "queued" || job.State == "running") {
			return job, nil
		}
	}
	if upload.InspectionState != "pending" {
		upload.InspectionState = "pending"
		upload.InspectionError = ""
	}
	if err := persistCPMoveUpload(a.Config.ImportRoot, *upload); err != nil {
		return Job{}, fmt.Errorf("persist pending archive inspection: %w", err)
	}
	payload, err := json.Marshal(durableCPMoveInspectionRequest{UploadID: upload.ID, Owner: upload.Owner})
	if err != nil {
		return Job{}, err
	}
	operationKey := fmt.Sprintf("cpmove.inspect:%s:%d:%d", upload.ID, upload.Size, info.ModTime().UnixNano())
	if upload.InspectionJobID != "" {
		operationKey += ":retry:" + time.Now().UTC().Format("20060102T150405.000000000")
	}
	job, _, err := a.Jobs.EnqueueIdempotent("cpmove.inspect", upload.Owner, operationKey, payload, 3)
	if err != nil {
		return Job{}, err
	}
	upload.InspectionJobID = job.ID
	upload.FileModTimeUnixNano = info.ModTime().UnixNano()
	if err := persistCPMoveUpload(a.Config.ImportRoot, *upload); err != nil {
		return Job{}, fmt.Errorf("persist archive inspection job ID: %w", err)
	}
	return job, nil
}

func (a *App) handleCPMoveInspectionJob(ctx context.Context, job Job) ([]byte, error) {
	var request durableCPMoveInspectionRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil || request.Owner == "" || job.User != request.Owner || !cpmoveUploadIDPattern.MatchString(request.UploadID) {
		return nil, errors.New("invalid durable cPanel inspection request")
	}
	lock, err := acquireCPMoveUploadLock(a.Config.ImportRoot, request.UploadID, false)
	if err != nil {
		return nil, fmt.Errorf("lock staged cPanel archive for inspection: %w", err)
	}
	defer lock.Close()
	upload, err := readCPMoveUploadForAcceptedInspection(a.Config.ImportRoot, request.UploadID)
	if err != nil || upload.Owner != request.Owner {
		return nil, errors.New("staged cPanel archive is unavailable to the inspection job")
	}
	if upload.InspectionState == "ready" && upload.Inspection != nil && upload.FileModTimeUnixNano != 0 {
		if info, statErr := os.Stat(upload.Path); statErr == nil && info.Size() == upload.Size && info.ModTime().UnixNano() == upload.FileModTimeUnixNano {
			response := upload.Inspection.response(upload.ID, a.Config)
			response.Compatibility = cpmoveCompatibilityChecks(a.Config, *upload.Inspection)
			return json.Marshal(response)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stat, err := os.Stat(upload.Path)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != upload.Size {
		return nil, errors.New("staged cPanel archive changed before inspection")
	}
	originalModTime := stat.ModTime()
	var checksum string
	if len(upload.SourceChunkSHA256) > 0 {
		checksum, err = verifyCPMoveSourceManifestAndSHA(upload.Path, upload.Size, upload.SourceChunkSHA256)
		if errors.Is(err, errCPMoveSourceIntegrityMismatch) {
			return nil, a.failCPMoveInspection(&upload, "uploaded archive failed source integrity verification", err)
		}
		if err != nil {
			return nil, fmt.Errorf("verify source archive manifest: %w", err)
		}
	} else {
		checksum, err = fileSHA256(upload.Path)
		if err != nil {
			return nil, fmt.Errorf("hash staged cPanel archive: %w", err)
		}
	}
	stored, err := os.Open(upload.Path)
	if err != nil {
		return nil, fmt.Errorf("open staged cPanel archive: %w", err)
	}
	inspection, inspectErr := InspectCPMove(stored, &multipart.FileHeader{Filename: upload.Filename, Size: upload.Size})
	closeErr := stored.Close()
	if closeErr != nil {
		return nil, fmt.Errorf("close staged cPanel archive: %w", closeErr)
	}
	if inspectErr != nil {
		upload.SHA256 = checksum
		return nil, a.failCPMoveInspection(&upload, "backup archive could not be inspected", inspectErr)
	}
	if required, _, freeErr := cpmoveRequiredFreeBytes(a.Config, upload.Size, inspection.ExpandedBytes, inspection.pathObjects); freeErr == nil {
		inspection.RequiredFreeBytes = int64(required)
	}
	inspection.UploadID = upload.ID
	if err := a.checkCPMoveCapacity(inspection.ExpandedBytes, inspection.DatabaseBytes, false, inspection.pathObjects); err != nil {
		return nil, fmt.Errorf("archive inspection capacity check: %w", err)
	}
	stat, err = os.Stat(upload.Path)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != upload.Size || !stat.ModTime().Equal(originalModTime) {
		return nil, errors.New("staged cPanel archive changed during inspection")
	}
	applyCPMoveInspection(&upload, inspection, checksum, stat.ModTime(), job.ID)
	if err := persistCPMoveUpload(a.Config.ImportRoot, upload); err != nil {
		return nil, fmt.Errorf("persist cPanel inspection result: %w", err)
	}
	response := inspection.response(upload.ID, a.Config)
	response.Compatibility = cpmoveCompatibilityChecks(a.Config, inspection)
	return json.Marshal(response)
}

func (a *App) failCPMoveInspection(upload *cpmoveUpload, message string, cause error) error {
	upload.InspectionState = "failed"
	upload.InspectionError = message
	if err := persistCPMoveUpload(a.Config.ImportRoot, *upload); err != nil {
		return fmt.Errorf("persist failed cPanel archive inspection: %w (inspection cause: %v)", err, cause)
	}
	return doNotRetry(fmt.Errorf("%s: %w", message, cause))
}

// applyCPMoveInspection is the single metadata mapping for both multipart
// uploads and resumable uploads inspected by a durable worker. Keep planning
// inputs and the user-facing inspection snapshot in sync.
func applyCPMoveInspection(upload *cpmoveUpload, info CPMoveInfo, checksum string, modified time.Time, jobID string) {
	info.UploadID = upload.ID
	upload.SHA256 = checksum
	// The source manifest is needed until the permanent archive checksum has
	// been established. Drop it after successful verification to keep staged
	// metadata bounded independently of the original upload chunk count.
	upload.SourceChunkSHA256 = nil
	upload.ExpandedBytes = info.ExpandedBytes
	upload.DatabaseBytes = info.DatabaseBytes
	upload.PathObjects = info.pathObjects
	upload.Inspection = &info
	upload.FileModTimeUnixNano = modified.UnixNano()
	upload.InspectionState = "ready"
	upload.InspectionJobID = jobID
	upload.InspectionError = ""
	upload.ExpiresAt = time.Now().UTC().Add(24 * time.Hour)
	upload.DomainMappings = append([]MigrationDomainMapping(nil), info.DomainMappings...)
	upload.DomainInventoryStatus = info.DomainInventoryStatus
	upload.DomainInventoryDetails = info.DomainInventoryDetails
	upload.DNSZones = append([]string(nil), info.DNSZones...)
	upload.DNSZoneOmitted = info.DNSZoneOmitted
}

func persistCPMoveUpload(root string, upload cpmoveUpload) error {
	payload, err := json.Marshal(upload)
	if err != nil {
		return err
	}
	return writeAtomic(cpmoveUploadMetadataPath(root, upload.ID), payload, 0600)
}

func (a *App) startCPMoveUpload(w http.ResponseWriter, r *http.Request, owner string) {
	var request struct {
		Filename    string   `json:"filename"`
		Size        int64    `json:"size"`
		UploadID    string   `json:"upload_id"`
		ChunkSHA256 []string `json:"chunk_sha256"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, cpmovePartialMetadataBytes)).Decode(&request); err != nil {
		http.Error(w, "invalid resumable upload request", http.StatusBadRequest)
		return
	}
	request.Filename = strings.TrimSpace(request.Filename)
	limit := cpmoveUploadLimit(a.Config)
	if request.Filename == "." || request.Filename == "" || len(request.Filename) > 255 || filepath.Base(request.Filename) != request.Filename || strings.ContainsAny(request.Filename, "\r\n\x00") || request.Size < 1 || request.Size > limit || request.Size > maxCPMoveUploadBytesSupported {
		http.Error(w, "archive name or size is invalid or exceeds the configured upload limit", http.StatusRequestEntityTooLarge)
		return
	}
	if !validCPMoveChunkManifest(request.Size, request.ChunkSHA256) {
		http.Error(w, "archive source fingerprint is missing or invalid; select the file again", http.StatusBadRequest)
		return
	}
	fingerprint := cpmoveSourceFingerprint(request.Size, request.ChunkSHA256)
	if err := os.MkdirAll(a.Config.ImportRoot, 0700); err != nil {
		http.Error(w, "upload storage is unavailable", http.StatusServiceUnavailable)
		return
	}
	if request.UploadID != "" {
		old, err := readResumableCPMoveUpload(a.Config.ImportRoot, request.UploadID)
		if err != nil || old.Owner != owner || old.Filename != request.Filename || old.Size != request.Size {
			http.Error(w, "matching resumable upload is unavailable", http.StatusNotFound)
			return
		}
		lock, err := acquireCPMoveUploadLock(a.Config.ImportRoot, request.UploadID, false)
		if err != nil {
			http.Error(w, "resumable upload is unavailable", http.StatusServiceUnavailable)
			return
		}
		defer lock.Close()
		old, err = readResumableCPMoveUpload(a.Config.ImportRoot, request.UploadID)
		if err != nil || old.Owner != owner || old.Filename != request.Filename || old.Size != request.Size {
			http.Error(w, "resumable upload state is invalid", http.StatusConflict)
			return
		}
		legacyUnverified := old.CommitVersion == 0 || old.FingerprintVersion == 0
		if old.FingerprintVersion == 1 && old.SourceFingerprint != fingerprint {
			http.Error(w, "this upload belongs to a different archive with the same name and size; start a new upload", http.StatusConflict)
			return
		}
		if old.FingerprintVersion == 0 {
			old.CommitVersion, old.CommittedBytes = 1, 0
			old.FingerprintVersion, old.SourceFingerprint, old.ChunkSHA256 = 1, fingerprint, request.ChunkSHA256
			if err := persistCPMovePartial(a.Config.ImportRoot, old); err != nil {
				http.Error(w, "could not initialize verified upload state", 500)
				return
			}
		}
		offset, err := recoverCPMoveCommittedOffset(a.Config.ImportRoot, &old)
		if err != nil {
			http.Error(w, "resumable upload state is invalid", http.StatusConflict)
			return
		}
		if err := a.capacityLedger().check(a.Config, "cPanel resumable upload", resumableCPMoveUploadDemands(a.Config, old.Size, offset)); err != nil {
			a.writeUploadError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload_id": request.UploadID, "uploaded_bytes": offset, "size": old.Size, "expires_at": old.ExpiresAt.UTC().Format(time.RFC3339), "restarted_unverified": legacyUnverified})
		return
	}
	if err := a.capacityLedger().check(a.Config, "cPanel resumable upload", archiveUploadDemands(a.Config, uint64(request.Size))); err != nil {
		a.writeUploadError(w, r, err)
		return
	}
	id, err := randomSecret()
	if err != nil {
		http.Error(w, "could not create upload ID", http.StatusInternalServerError)
		return
	}
	lock, err := acquireCPMoveUploadLock(a.Config.ImportRoot, id, false)
	if err != nil {
		http.Error(w, "could not create upload coordination state", 500)
		return
	}
	defer lock.Close()
	now := time.Now().UTC()
	partialTTL := 7 * 24 * time.Hour
	if a.Config.StageRetentionHours > 0 {
		configuredTTL := time.Duration(a.Config.StageRetentionHours) * time.Hour
		if configuredTTL < partialTTL {
			partialTTL = configuredTTL
		}
	}
	partial := resumableCPMoveUpload{ID: id, Filename: request.Filename, Size: request.Size, Owner: owner, CreatedAt: now, ExpiresAt: now.Add(partialTTL), CommitVersion: 1, FingerprintVersion: 1, SourceFingerprint: fingerprint, ChunkSHA256: request.ChunkSHA256}
	file, err := os.OpenFile(cpmovePartialPath(a.Config.ImportRoot, id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		http.Error(w, "could not create private upload staging", http.StatusInternalServerError)
		return
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(cpmovePartialPath(a.Config.ImportRoot, id))
		http.Error(w, "could not create private upload staging", http.StatusInternalServerError)
		return
	}
	payload, err := json.Marshal(partial)
	if err == nil {
		err = writeAtomic(cpmovePartialMetadataPath(a.Config.ImportRoot, id), payload, 0600)
	}
	if err != nil {
		_ = os.Remove(cpmovePartialPath(a.Config.ImportRoot, id))
		http.Error(w, "could not persist upload state", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"upload_id": id, "uploaded_bytes": 0, "size": request.Size, "expires_at": partial.ExpiresAt.Format(time.RFC3339)})
}

func (a *App) cpmoveUploadChunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut || !a.Auth.CSRF(r) {
		http.Error(w, "invalid resumable upload request", http.StatusForbidden)
		return
	}
	guardUploadBody(w, r)
	id := uploadPathID(r)
	if strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	lock, err := acquireCPMoveUploadLock(a.Config.ImportRoot, id, false)
	if err != nil {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	defer lock.Close()
	partial, err := readResumableCPMoveUpload(a.Config.ImportRoot, id)
	if err != nil || partial.Owner != a.Auth.UsernameForRequest(r) {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		http.Error(w, "invalid upload offset", http.StatusBadRequest)
		return
	}
	if r.ContentLength < 1 || r.ContentLength > cpmoveUploadChunkBytes || offset > partial.Size-r.ContentLength {
		http.Error(w, "upload chunk size or offset is invalid", http.StatusRequestEntityTooLarge)
		return
	}
	committed, err := recoverCPMoveCommittedOffset(a.Config.ImportRoot, &partial)
	if err != nil {
		http.Error(w, "resumable upload state is unavailable", http.StatusConflict)
		return
	}
	if offset != committed || offset%cpmoveUploadChunkBytes != 0 {
		w.Header().Set("Upload-Offset", strconv.FormatInt(committed, 10))
		http.Error(w, "upload offset changed; resume from the reported offset", http.StatusConflict)
		return
	}
	expectedChunkSHA256, err := hex.DecodeString(r.Header.Get("Upload-Checksum"))
	if err != nil || len(expectedChunkSHA256) != sha256.Size {
		http.Error(w, "upload chunk requires a valid SHA-256 checksum", http.StatusBadRequest)
		return
	}
	reservation, err := a.capacityLedger().reserve(a.Config, "cPanel resumable upload", a.Config.ImportRoot, resumableCPMoveUploadDemands(a.Config, partial.Size, offset))
	if err != nil {
		a.writeUploadError(w, r, err)
		return
	}
	defer reservation.release()
	// Open the existing partial file for writing without following a replaced
	// symlink. openRegularNoFollow is intentionally read-only.
	fd, err := syscall.Open(cpmovePartialPath(a.Config.ImportRoot, id), syscall.O_WRONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	file := os.NewFile(uintptr(fd), "cpmove-upload")
	if file == nil {
		_ = syscall.Close(fd)
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	defer file.Close()
	if info, statErr := file.Stat(); statErr != nil || !info.Mode().IsRegular() {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		http.Error(w, "could not lock upload state", http.StatusServiceUnavailable)
		return
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	info, err := file.Stat()
	if err != nil {
		http.Error(w, "could not read upload state", http.StatusInternalServerError)
		return
	}
	if info.Size() != committed {
		w.Header().Set("Upload-Offset", strconv.FormatInt(committed, 10))
		http.Error(w, "upload offset changed; resume from the reported offset", http.StatusConflict)
		return
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		http.Error(w, "could not seek upload", http.StatusInternalServerError)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, cpmoveUploadChunkBytes)
	chunkHash := sha256.New()
	written, err := io.CopyN(io.MultiWriter(&resumableUploadWriter{dst: file, reservation: reservation}, chunkHash), r.Body, r.ContentLength)
	if err != nil || written != r.ContentLength {
		if truncateErr := file.Truncate(committed); truncateErr != nil {
			http.Error(w, "upload could not be rolled back to its last committed offset; it cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		if syncErr := file.Sync(); syncErr != nil {
			http.Error(w, "upload rollback could not be synchronized; it cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		var networkErr net.Error
		if errors.As(err, &networkErr) && networkErr.Timeout() {
			http.Error(w, "upload paused after an idle connection; retry from the last committed offset", http.StatusRequestTimeout)
			return
		}
		http.Error(w, "upload chunk was incomplete; retry from the reported offset", http.StatusBadRequest)
		return
	}
	if !bytes.Equal(chunkHash.Sum(nil), expectedChunkSHA256) {
		if err := file.Truncate(committed); err != nil {
			http.Error(w, "checksum failed and upload rollback failed; this upload cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		if err := file.Sync(); err != nil {
			http.Error(w, "checksum failed and upload rollback could not be synchronized; this upload cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		http.Error(w, "upload chunk checksum did not match; retry this chunk", http.StatusUnprocessableEntity)
		return
	}
	if err := file.Sync(); err != nil {
		if truncateErr := file.Truncate(committed); truncateErr != nil {
			http.Error(w, "upload persistence failed and rollback failed; this upload cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		if rollbackSyncErr := file.Sync(); rollbackSyncErr != nil {
			http.Error(w, "upload rollback could not be synchronized; it cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		http.Error(w, "could not persist upload chunk", http.StatusInternalServerError)
		return
	}
	chunkIndex := int(offset / cpmoveUploadChunkBytes)
	if partial.FingerprintVersion != 1 || chunkIndex >= len(partial.ChunkSHA256) || !strings.EqualFold(hex.EncodeToString(chunkHash.Sum(nil)), partial.ChunkSHA256[chunkIndex]) {
		if err := file.Truncate(committed); err != nil {
			http.Error(w, "source verification failed and upload rollback failed; this upload cannot be resumed until storage is repaired", http.StatusInternalServerError)
			return
		}
		if err := file.Sync(); err != nil {
			http.Error(w, "source verification failed and upload rollback could not be synchronized", http.StatusInternalServerError)
			return
		}
		http.Error(w, "chunk does not match the selected source archive", http.StatusUnprocessableEntity)
		return
	}
	partial.CommittedBytes = offset + written
	if err := persistCPMovePartial(a.Config.ImportRoot, partial); err != nil {
		// The atomic rename may have committed despite a directory sync error.
		// Leave bytes in place; the next request reconciles from durable metadata.
		http.Error(w, "could not commit upload progress", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(offset+written, 10))
	writeJSON(w, http.StatusOK, map[string]int64{"uploaded_bytes": offset + written, "size": partial.Size})
}

// completeCPMoveUpload promotes the committed archive and schedules its
// potentially expensive checksum and archive inspection as durable work.
func (a *App) completeCPMoveUpload(w http.ResponseWriter, r *http.Request, id, owner string) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		http.Error(w, "invalid upload ID", http.StatusBadRequest)
		return
	}
	if existing, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil {
		if existing.Owner != owner {
			http.NotFound(w, r)
			return
		}
		if existing.InspectionState == "failed" {
			http.Error(w, existing.InspectionError, http.StatusUnprocessableEntity)
			return
		}
		if info, statErr := os.Stat(existing.Path); statErr == nil && info.Mode().IsRegular() && info.Size() == existing.Size {
			if cpmoveUploadHasCurrentInspection(existing) {
				inspection := *existing.Inspection
				inspection.UploadID = id
				inspection.pathObjects = existing.PathObjects
				response := inspection.response(id, a.Config)
				response.Compatibility = cpmoveCompatibilityChecks(a.Config, inspection)
				writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true, "inspection": response})
				return
			}
			if existing.InspectionState == "pending" && existing.InspectionJobID != "" {
				if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, existing.InspectionJobID); jobErr != nil {
					http.Error(w, "archive inspection status is unavailable", http.StatusServiceUnavailable)
					return
				} else if active {
					writeJSON(w, http.StatusAccepted, map[string]any{
						"upload_id": id, "complete": true, "inspection_state": "pending",
						"inspection_job_id": existing.InspectionJobID, "status_url": "/api/jobs/" + existing.InspectionJobID,
					})
					return
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		// Malformed or unsafe metadata must not cause a coordination lock to be
		// created for a request that cannot be associated with an upload.
		http.NotFound(w, r)
		return
	} else if partial, partialErr := readResumableCPMoveUpload(a.Config.ImportRoot, id); partialErr != nil || partial.Owner != owner {
		// A first-time finalization has no completed metadata yet, so establish
		// ownership from its durable partial-upload record before creating lock
		// files. Repeat all state checks after acquiring the lock below.
		http.NotFound(w, r)
		return
	}
	coord, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, id, true)
	if lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
			if existing, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil && existing.Owner == owner && existing.InspectionState == "pending" && existing.InspectionJobID != "" {
				if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, existing.InspectionJobID); jobErr == nil && active {
					writeJSON(w, http.StatusAccepted, map[string]any{
						"upload_id": id, "complete": true, "inspection_state": "pending",
						"inspection_job_id": existing.InspectionJobID, "status_url": "/api/jobs/" + existing.InspectionJobID,
					})
					return
				}
			}
			w.Header().Set("Retry-After", "1")
			http.Error(w, "upload finalization is active; retry shortly", http.StatusConflict)
			return
		}
		http.Error(w, "upload coordination is unavailable", http.StatusServiceUnavailable)
		return
	}
	defer coord.Close()
	if existing, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil && existing.Owner == owner {
		stat, statErr := os.Stat(existing.Path)
		if errors.Is(statErr, os.ErrNotExist) {
			partial, openErr := os.OpenFile(cpmovePartialPath(a.Config.ImportRoot, id), os.O_RDONLY, 0)
			if openErr != nil {
				http.Error(w, "staged archive is unavailable", http.StatusConflict)
				return
			}
			partialInfo, statErr := partial.Stat()
			closeErr := partial.Close()
			if statErr != nil || closeErr != nil || !partialInfo.Mode().IsRegular() || partialInfo.Size() != existing.Size {
				http.Error(w, "staged archive could not be recovered safely", http.StatusConflict)
				return
			}
			partialMeta, metaErr := readResumableCPMoveUpload(a.Config.ImportRoot, id)
			if metaErr != nil || partialMeta.Owner != owner || partialMeta.CommittedBytes != partialMeta.Size || verifyCPMovePartialSource(cpmovePartialPath(a.Config.ImportRoot, id), partialMeta) != nil {
				http.Error(w, "staged archive could not be recovered safely", http.StatusConflict)
				return
			}
			if err := os.Rename(cpmovePartialPath(a.Config.ImportRoot, id), existing.Path); err != nil {
				http.Error(w, "staged archive could not be recovered safely", http.StatusInternalServerError)
				return
			}
			if err := syncDirectory(a.Config.ImportRoot); err != nil {
				http.Error(w, "staged archive was published but directory synchronization failed", http.StatusInternalServerError)
				return
			}
			if err := os.Remove(cpmovePartialMetadataPath(a.Config.ImportRoot, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
				http.Error(w, "staged archive was published but upload cleanup failed", http.StatusInternalServerError)
				return
			}
		} else if statErr != nil || !stat.Mode().IsRegular() || stat.Size() != existing.Size {
			http.Error(w, "staged archive is unavailable", http.StatusConflict)
			return
		}
		var response any
		if existing.InspectionState == "ready" && existing.Inspection != nil && existing.FileModTimeUnixNano == statOrZero(existing.Path) {
			info := *existing.Inspection
			info.UploadID = id
			info.pathObjects = existing.PathObjects
			result := info.response(id, a.Config)
			result.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
			response = result
			writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true, "inspection": response})
			return
		}
		job, err := a.ensureCPMoveInspectionJobLocked(&existing)
		if err != nil {
			http.Error(w, "could not queue archive verification: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		if job.ID == "" {
			http.Error(w, "archive inspection is unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"upload_id": id, "complete": true, "inspection_state": "pending", "inspection_job_id": job.ID, "status_url": "/api/jobs/" + job.ID})
		return
	}
	partial, err := readResumableCPMoveUpload(a.Config.ImportRoot, id)
	if err != nil || partial.Owner != owner {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	partPath := cpmovePartialPath(a.Config.ImportRoot, id)
	file, _, err := openRegularNoFollow(partPath, nil)
	if err != nil {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || partial.CommitVersion != 1 || partial.CommittedBytes != partial.Size || info.Size() != partial.Size {
		http.Error(w, "upload is incomplete", http.StatusConflict)
		return
	}
	if err := file.Sync(); err != nil {
		http.Error(w, "could not synchronize completed upload", http.StatusInternalServerError)
		return
	}
	archivePath := cpmoveUploadPath(a.Config.ImportRoot, id)
	upload := cpmoveUpload{ID: id, Path: archivePath, Filename: partial.Filename, Size: partial.Size, SourceFingerprint: partial.SourceFingerprint, SourceChunkSHA256: append([]string(nil), partial.ChunkSHA256...), Owner: owner, CreatedAt: partial.CreatedAt, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), FileModTimeUnixNano: info.ModTime().UnixNano(), InspectionState: "pending"}
	if err := persistCPMoveUpload(a.Config.ImportRoot, upload); err != nil {
		http.Error(w, "could not persist staged archive", 500)
		return
	}
	if err := os.Rename(partPath, archivePath); err != nil {
		http.Error(w, "could not finalize staged archive", 500)
		return
	}
	if err := syncDirectory(a.Config.ImportRoot); err != nil {
		http.Error(w, "staged archive was published but directory synchronization failed", http.StatusInternalServerError)
		return
	}
	if err := os.Remove(cpmovePartialMetadataPath(a.Config.ImportRoot, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "staged archive was published but upload cleanup failed", http.StatusInternalServerError)
		return
	}
	a.Metrics.ObserveUploadStaged(partial.Size)
	job, err := a.ensureCPMoveInspectionJobLocked(&upload)
	if err != nil {
		http.Error(w, "archive was uploaded but inspection could not be queued: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	if job.ID == "" {
		http.Error(w, "archive was uploaded but inspection is unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"upload_id": id, "complete": true, "inspection_state": "pending", "inspection_job_id": job.ID, "status_url": "/api/jobs/" + job.ID})
}

func statOrZero(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.ModTime().UnixNano()
}

func verifyCPMovePartialSource(path string, partial resumableCPMoveUpload) error {
	return verifyCPMoveSourceManifest(path, partial.Size, partial.ChunkSHA256)
}

func verifyCPMoveSourceManifest(path string, size int64, chunks []string) error {
	_, err := verifyCPMoveSourceManifestAndSHA(path, size, chunks)
	return err
}

func verifyCPMoveSourceManifestAndSHA(path string, size int64, chunks []string) (string, error) {
	if !validCPMoveChunkManifest(size, chunks) {
		return "", errors.New("source chunk manifest is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	buf := make([]byte, cpmoveUploadChunkBytes)
	archiveHash := sha256.New()
	for i, expected := range chunks {
		length := int64(len(buf))
		remaining := size - int64(i)*cpmoveUploadChunkBytes
		if remaining < length {
			length = remaining
		}
		if _, err := io.ReadFull(file, buf[:length]); err != nil {
			return "", err
		}
		sum := sha256.Sum256(buf[:length])
		if !strings.EqualFold(hex.EncodeToString(sum[:]), expected) {
			return "", fmt.Errorf("%w at chunk %d", errCPMoveSourceIntegrityMismatch, i)
		}
		_, _ = archiveHash.Write(buf[:length])
	}
	var extra [1]byte
	if n, err := file.Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("archive grew beyond its declared size")
		}
		return "", err
	}
	return hex.EncodeToString(archiveHash.Sum(nil)), nil
}

func (a *App) cpmoveUploadItem(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := uploadPathID(r)
	if !cpmoveUploadIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodDelete {
		a.discardCPMoveUpload(w, r, a.Auth.UsernameForRequest(r))
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	a.completeCPMoveUpload(w, r, id, a.Auth.UsernameForRequest(r))
}

func uploadPathID(r *http.Request) string {
	if id := r.PathValue("upload_id"); id != "" {
		return id
	}
	return strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/cpmove/uploads/"), "/")
}
