package stepanel

import (
	"bytes"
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

func acquireCPMoveUploadLock(root, id string, nonblocking bool) (*os.File, error) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		return nil, errors.New("invalid upload ID")
	}
	fd, err := syscall.Open(cpmoveUploadLockPath(root, id), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), "cpmove-upload-lock")
	flags := syscall.LOCK_EX
	if nonblocking {
		flags |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(lock.Fd()), flags); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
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
		upload, readErr := readCPMoveUpload(a.Config.ImportRoot, id)
		if readErr != nil || upload.Owner != owner {
			continue
		}
		info, statErr := os.Lstat(cpmoveUploadPath(a.Config.ImportRoot, id))
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != upload.Size {
			continue
		}
		uploads = append(uploads, stagedCPMoveUpload{ID: upload.ID, Filename: filepath.Base(upload.Filename), Size: upload.Size, UploadedBytes: upload.Size, Complete: true, CreatedAt: upload.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: upload.ExpiresAt.UTC().Format(time.RFC3339)})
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

// completeCPMoveUpload verifies and atomically promotes a fully received
// partial archive into the same immutable, inspected upload format used by the
// existing migration preview and restore pipeline.
func (a *App) completeCPMoveUpload(w http.ResponseWriter, r *http.Request, id, owner string) {
	coord, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, id, false)
	if lockErr != nil {
		http.Error(w, "upload coordination is unavailable", http.StatusServiceUnavailable)
		return
	}
	defer coord.Close()
	if existing, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil && existing.Owner == owner {
		stat, statErr := os.Stat(existing.Path)
		if errors.Is(statErr, os.ErrNotExist) {
			partialPath := cpmovePartialPath(a.Config.ImportRoot, id)
			partial, openErr := os.Open(partialPath)
			if openErr != nil {
				http.Error(w, "staged archive is unavailable", http.StatusConflict)
				return
			}
			partialInfo, statErr := partial.Stat()
			checksum, hashErr := fileSHA256(partialPath)
			closeErr := partial.Close()
			if statErr != nil || !partialInfo.Mode().IsRegular() || partialInfo.Size() != existing.Size || hashErr != nil || closeErr != nil || !strings.EqualFold(checksum, existing.SHA256) {
				http.Error(w, "staged archive could not be recovered safely", http.StatusConflict)
				return
			}
			if err := os.Rename(partialPath, existing.Path); err != nil {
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
		if existing.Inspection != nil {
			info := *existing.Inspection
			info.UploadID = id
			info.pathObjects = existing.PathObjects
			result := info.response(id, a.Config)
			result.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
			response = result
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true, "inspection": response})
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
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		http.Error(w, "could not lock upload state", 503)
		return
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	info, err := file.Stat()
	if err != nil || partial.CommitVersion != 1 || partial.CommittedBytes != partial.Size || info.Size() != partial.Size {
		http.Error(w, "upload is incomplete", http.StatusConflict)
		return
	}
	archivePath := cpmoveUploadPath(a.Config.ImportRoot, id)
	inspection, inspectErr := InspectCPMove(file, &multipart.FileHeader{Filename: partial.Filename, Size: partial.Size})
	if inspectErr != nil {
		_ = os.Remove(partPath)
		_ = os.Remove(cpmovePartialMetadataPath(a.Config.ImportRoot, id))
		a.Metrics.ObserveUploadRejected(uploadRejectInvalid)
		http.Error(w, "backup archive could not be inspected", http.StatusUnprocessableEntity)
		return
	}
	if err := a.checkCPMoveCapacity(inspection.ExpandedBytes, inspection.DatabaseBytes, false, inspection.pathObjects); err != nil {
		a.writeUploadError(w, r, err)
		return
	}
	if required, _, err := cpmoveRequiredFreeBytes(a.Config, partial.Size, inspection.ExpandedBytes, inspection.pathObjects); err == nil {
		inspection.RequiredFreeBytes = int64(required)
	}
	checksum, err := fileSHA256(partPath)
	if err != nil {
		http.Error(w, "could not verify staged archive", 500)
		return
	}
	infoAfter, statErr := file.Stat()
	if statErr != nil {
		http.Error(w, "could not record staged archive", 500)
		return
	}
	upload := cpmoveUpload{ID: id, Path: archivePath, Filename: partial.Filename, Size: partial.Size, ExpandedBytes: inspection.ExpandedBytes, DatabaseBytes: inspection.DatabaseBytes, PathObjects: inspection.pathObjects, SHA256: checksum, SourceFingerprint: partial.SourceFingerprint, Inspection: &inspection, FileModTimeUnixNano: infoAfter.ModTime().UnixNano(), Owner: owner, CreatedAt: partial.CreatedAt, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), DomainMappings: inspection.DomainMappings, DomainInventoryStatus: inspection.DomainInventoryStatus, DomainInventoryDetails: inspection.DomainInventoryDetails, DNSZones: inspection.DNSZones, DNSZoneOmitted: inspection.DNSZoneOmitted}
	payload, err := json.Marshal(upload)
	if err == nil {
		err = writeAtomic(cpmoveUploadMetadataPath(a.Config.ImportRoot, id), payload, 0600)
	}
	if err != nil {
		http.Error(w, "could not persist staged archive", 500)
		return
	}
	// Publish metadata before renaming the bytes. If the process stops between
	// these operations, the existing partial record remains resumable and a
	// retry can finish the atomic rename rather than losing a complete upload.
	if err := os.Rename(partPath, archivePath); err != nil {
		_ = os.Remove(cpmoveUploadMetadataPath(a.Config.ImportRoot, id))
		http.Error(w, "could not finalize staged archive", 500)
		return
	}
	_ = os.Remove(cpmovePartialMetadataPath(a.Config.ImportRoot, id))
	a.Metrics.ObserveUploadStaged(partial.Size)
	inspection.UploadID = id
	response := inspection.response(id, a.Config)
	response.Compatibility = cpmoveCompatibilityChecks(a.Config, inspection)
	writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true, "inspection": response})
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
