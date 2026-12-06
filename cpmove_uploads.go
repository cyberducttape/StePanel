package stepanel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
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
	ID            string `json:"id"`
	Filename      string `json:"filename"`
	Size          int64  `json:"size"`
	UploadedBytes int64  `json:"uploaded_bytes"`
	Complete      bool   `json:"complete"`
	CreatedAt     string `json:"created_at"`
	ExpiresAt     string `json:"expires_at"`
}

type resumableCPMoveUpload struct {
	ID        string    `json:"id"`
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	Owner     string    `json:"owner"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func cpmovePartialPath(root, id string) string { return filepath.Join(root, "upload-"+id+".partial") }
func cpmovePartialMetadataPath(root, id string) string {
	return filepath.Join(root, "upload-"+id+".partial.json")
}

func readResumableCPMoveUpload(root, id string) (resumableCPMoveUpload, error) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		return resumableCPMoveUpload{}, errors.New("invalid upload ID")
	}
	data, err := readStateFile(cpmovePartialMetadataPath(root, id), 8192)
	if err != nil {
		return resumableCPMoveUpload{}, err
	}
	var upload resumableCPMoveUpload
	if err := json.Unmarshal(data, &upload); err != nil || upload.ID != id || upload.Owner == "" || upload.Size < 1 || upload.Size > maxCPMoveUploadBytesSupported || filepath.Base(upload.Filename) != upload.Filename || strings.ContainsAny(upload.Filename, "\r\n\x00") {
		return resumableCPMoveUpload{}, errors.New("invalid resumable upload metadata")
	}
	if time.Now().After(upload.ExpiresAt) {
		return resumableCPMoveUpload{}, errors.New("upload has expired")
	}
	return upload, nil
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
		a.listCPMoveUploads(w, owner)
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		a.startCPMoveUpload(w, r, owner)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *App) listCPMoveUploads(w http.ResponseWriter, owner string) {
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
			uploads = append(uploads, stagedCPMoveUpload{ID: id, Filename: partial.Filename, Size: partial.Size, UploadedBytes: info.Size(), CreatedAt: partial.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: partial.ExpiresAt.UTC().Format(time.RFC3339)})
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
	if len(uploads) > 20 {
		uploads = uploads[:20]
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploads": uploads})
}

func (a *App) startCPMoveUpload(w http.ResponseWriter, r *http.Request, owner string) {
	var request struct {
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
		UploadID string `json:"upload_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request); err != nil {
		http.Error(w, "invalid resumable upload request", http.StatusBadRequest)
		return
	}
	request.Filename = strings.TrimSpace(request.Filename)
	limit := cpmoveUploadLimit(a.Config)
	if request.Filename == "." || request.Filename == "" || len(request.Filename) > 255 || filepath.Base(request.Filename) != request.Filename || strings.ContainsAny(request.Filename, "\r\n\x00") || request.Size < 1 || request.Size > limit || request.Size > maxCPMoveUploadBytesSupported {
		http.Error(w, "archive name or size is invalid or exceeds the configured upload limit", http.StatusRequestEntityTooLarge)
		return
	}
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
		info, err := os.Lstat(cpmovePartialPath(a.Config.ImportRoot, request.UploadID))
		if err != nil || !info.Mode().IsRegular() || info.Size() > old.Size {
			http.Error(w, "resumable upload state is invalid", http.StatusConflict)
			return
		}
		if err := a.capacityLedger().check(a.Config, "cPanel resumable upload", resumableCPMoveUploadDemands(a.Config, old.Size, info.Size())); err != nil {
			a.writeUploadError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload_id": request.UploadID, "uploaded_bytes": info.Size(), "size": old.Size, "expires_at": old.ExpiresAt.UTC().Format(time.RFC3339)})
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
	now := time.Now().UTC()
	partialTTL := 7 * 24 * time.Hour
	if a.Config.StageRetentionHours > 0 {
		configuredTTL := time.Duration(a.Config.StageRetentionHours) * time.Hour
		if configuredTTL < partialTTL {
			partialTTL = configuredTTL
		}
	}
	partial := resumableCPMoveUpload{ID: id, Filename: request.Filename, Size: request.Size, Owner: owner, CreatedAt: now, ExpiresAt: now.Add(partialTTL)}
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
	id := uploadPathID(r)
	if strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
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
	if info.Size() != offset {
		w.Header().Set("Upload-Offset", strconv.FormatInt(info.Size(), 10))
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
		// best-effort: discard a short chunk so the durable offset remains at its last complete boundary.
		_ = file.Truncate(offset)
		http.Error(w, "upload chunk was incomplete; retry from the reported offset", http.StatusBadRequest)
		return
	}
	if !bytes.Equal(chunkHash.Sum(nil), expectedChunkSHA256) {
		_ = file.Truncate(offset)
		http.Error(w, "upload chunk checksum did not match; retry this chunk", http.StatusUnprocessableEntity)
		return
	}
	if err := file.Sync(); err != nil {
		// best-effort: the server reports a persistence failure and the client can resume from the prior offset.
		_ = file.Truncate(offset)
		http.Error(w, "could not persist upload chunk", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(offset+written, 10))
	writeJSON(w, http.StatusOK, map[string]int64{"uploaded_bytes": offset + written, "size": partial.Size})
}

// completeCPMoveUpload verifies and atomically promotes a fully received
// partial archive into the same immutable, inspected upload format used by the
// existing migration preview and restore pipeline.
func (a *App) completeCPMoveUpload(w http.ResponseWriter, r *http.Request, id, owner string) {
	partial, err := readResumableCPMoveUpload(a.Config.ImportRoot, id)
	if err != nil || partial.Owner != owner {
		http.Error(w, "resumable upload is unavailable", http.StatusNotFound)
		return
	}
	if existing, err := readCPMoveUpload(a.Config.ImportRoot, id); err == nil && existing.Owner == owner && verifyCPMoveUpload(existing) == nil {
		writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true})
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
	if err != nil || info.Size() != partial.Size {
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
	checksum, err := fileSHA256(partPath)
	if err != nil {
		http.Error(w, "could not verify staged archive", 500)
		return
	}
	upload := cpmoveUpload{ID: id, Path: archivePath, Filename: partial.Filename, Size: partial.Size, ExpandedBytes: inspection.ExpandedBytes, DatabaseBytes: inspection.DatabaseBytes, PathObjects: inspection.pathObjects, SHA256: checksum, Owner: owner, CreatedAt: partial.CreatedAt, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), DomainMappings: inspection.DomainMappings, DomainInventoryStatus: inspection.DomainInventoryStatus, DomainInventoryDetails: inspection.DomainInventoryDetails, DNSZones: inspection.DNSZones, DNSZoneOmitted: inspection.DNSZoneOmitted}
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
	writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "complete": true})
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
