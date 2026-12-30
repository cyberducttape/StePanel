package stepanel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	httputil "github.com/cyberducttape/StePanel/internal/http"
)

func TestCPMoveUploadResumesPartialTransferAcrossAppRestart(t *testing.T) {
	cfg := uploadTestConfig(t)
	archivePath := makeTarGz(t, map[string]string{"cpmove-account/homedir/public_html/index.php": "customer site"})
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}

	start := func(app *App, resumeID string) map[string]any {
		sum := sha256.Sum256(archive)
		body, _ := json.Marshal(map[string]any{"filename": "customer.tar.gz", "size": len(archive), "upload_id": resumeID, "chunk_sha256": []string{hex.EncodeToString(sum[:])}})
		request := httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		app.cpmoveUploads(response, request)
		if response.Code != http.StatusCreated && response.Code != http.StatusOK {
			t.Fatalf("start status=%d body=%s", response.Code, response.Body.String())
		}
		var result map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := start(app, "")
	id := first["upload_id"].(string)
	otherArchive := append([]byte(nil), archive...)
	otherArchive[len(otherArchive)-1] ^= 1
	otherSum := sha256.Sum256(otherArchive)
	changedSourceBody, _ := json.Marshal(map[string]any{"filename": "customer.tar.gz", "size": len(otherArchive), "upload_id": id, "chunk_sha256": []string{hex.EncodeToString(otherSum[:])}})
	changedSource := httptest.NewRecorder()
	app.cpmoveUploads(changedSource, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads", bytes.NewReader(changedSourceBody)))
	if changedSource.Code != http.StatusConflict {
		t.Fatalf("same-name, same-size different source was accepted: status=%d body=%s", changedSource.Code, changedSource.Body.String())
	}
	put := func(app *App, offset int, data []byte) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/cpmove/uploads/"+id, bytes.NewReader(data))
		request.Header.Set("Upload-Offset", strconv.Itoa(offset))
		sum := sha256.Sum256(data)
		request.Header.Set("Upload-Checksum", hex.EncodeToString(sum[:]))
		response := httptest.NewRecorder()
		app.cpmoveUploadChunk(response, request)
		return response
	}
	badChecksum := httptest.NewRequest(http.MethodPut, "/api/cpmove/uploads/"+id, bytes.NewReader(archive))
	badChecksum.Header.Set("Upload-Offset", "0")
	badChecksum.Header.Set("Upload-Checksum", hex.EncodeToString(make([]byte, sha256.Size)))
	badChecksumResult := httptest.NewRecorder()
	app.cpmoveUploadChunk(badChecksumResult, badChecksum)
	if badChecksumResult.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad chunk checksum status=%d body=%s", badChecksumResult.Code, badChecksumResult.Body.String())
	}
	if info, err := os.Stat(cpmovePartialPath(cfg.ImportRoot, id)); err != nil || info.Size() != 0 {
		t.Fatalf("bad chunk changed resumable offset: info=%v err=%v", info, err)
	}
	chunk := put(app, 0, archive)
	if chunk.Code != http.StatusOK {
		t.Fatalf("first chunk status=%d body=%s", chunk.Code, chunk.Body.String())
	}
	stale := put(app, 0, archive)
	if stale.Code != http.StatusConflict || stale.Header().Get("Upload-Offset") != strconv.Itoa(len(archive)) {
		t.Fatalf("stale offset status=%d offset=%q body=%s", stale.Code, stale.Header().Get("Upload-Offset"), stale.Body.String())
	}
	// Simulate process termination after bytes reached the partial file but
	// before the committed offset metadata advanced.
	partialFile, err := os.OpenFile(cpmovePartialPath(cfg.ImportRoot, id), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := partialFile.Write([]byte("uncommitted crash tail")); err != nil {
		t.Fatal(err)
	}
	if err := partialFile.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := partialFile.Close(); err != nil {
		t.Fatal(err)
	}

	// A newly constructed application reads only durable partial metadata and
	// file size; the process that accepted the first half is no longer needed.
	app = &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	resumed := start(app, id)
	if resumed["upload_id"] != id || int(resumed["uploaded_bytes"].(float64)) != len(archive) {
		t.Fatalf("resume state=%v, want id %s offset %d", resumed, id, len(archive))
	}
	if info, err := os.Stat(cpmovePartialPath(cfg.ImportRoot, id)); err != nil || info.Size() != int64(len(archive)) {
		t.Fatalf("uncommitted crash tail was not truncated: info=%v err=%v", info, err)
	}
	list := httptest.NewRecorder()
	app.cpmoveUploads(list, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if list.Code != http.StatusOK || !bytes.Contains(list.Body.Bytes(), []byte(`"uploaded_bytes":`+strconv.Itoa(len(archive)))) {
		t.Fatalf("partial list status=%d body=%s", list.Code, list.Body.String())
	}

	app.Auth.Username = "bob"
	other := httptest.NewRecorder()
	app.cpmoveUploads(other, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if bytes.Contains(other.Body.Bytes(), []byte(id)) {
		t.Fatalf("partial upload leaked to another account: %s", other.Body.String())
	}
	app.Auth.Username = "alice"
	complete := httptest.NewRecorder()
	app.cpmoveUploadItem(complete, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads/"+id, nil))
	if complete.Code != http.StatusAccepted {
		t.Fatalf("complete status=%d body=%s", complete.Code, complete.Body.String())
	}
	var finalize map[string]any
	if err := json.Unmarshal(complete.Body.Bytes(), &finalize); err != nil {
		t.Fatal(err)
	}
	job, ok := app.Jobs.Get(finalize["inspection_job_id"].(string))
	if !ok {
		t.Fatal("durable cPanel inspection job was not enqueued")
	}
	if _, err := app.handleCPMoveInspectionJob(context.Background(), job); err != nil {
		t.Fatalf("durable inspection failed: %v", err)
	}
	upload, err := readCPMoveUpload(cfg.ImportRoot, id)
	if err != nil {
		t.Fatalf("resumed archive was not promoted to an inspectable upload: %v", err)
	}
	if upload.Size != int64(len(archive)) {
		t.Fatalf("final size=%d want=%d", upload.Size, len(archive))
	}
	if upload.InspectionState != "ready" || upload.Inspection == nil || upload.SHA256 == "" {
		t.Fatalf("inspection result was not durably persisted: %+v", upload)
	}
	listed := httptest.NewRecorder()
	app.cpmoveUploads(listed, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if listed.Code != http.StatusOK || !bytes.Contains(listed.Body.Bytes(), []byte(`"inspection_state":"ready"`)) || !bytes.Contains(listed.Body.Bytes(), []byte(`"inspection_job_id":"`+job.ID+`"`)) {
		t.Fatalf("inventory omitted ready inspection metadata: status=%d body=%s", listed.Code, listed.Body.String())
	}
	retryFinalize := httptest.NewRecorder()
	app.cpmoveUploadItem(retryFinalize, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads/"+id, nil))
	if retryFinalize.Code != http.StatusOK || !bytes.Contains(retryFinalize.Body.Bytes(), []byte(`"inspection"`)) {
		t.Fatalf("idempotent finalization status=%d body=%s", retryFinalize.Code, retryFinalize.Body.String())
	}
	if _, err := os.Stat(filepath.Join(cfg.ImportRoot, "upload-"+id+".partial.json")); !os.IsNotExist(err) {
		t.Fatalf("partial metadata remained after completion: %v", err)
	}
	if time.Until(upload.ExpiresAt) <= 0 {
		t.Fatal("completed upload is already expired")
	}
	legacyStart := start(app, "")
	legacyID := legacyStart["upload_id"].(string)
	legacyMetadataPath := cpmovePartialMetadataPath(cfg.ImportRoot, legacyID)
	legacyMetadata, err := os.ReadFile(legacyMetadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var legacyFields map[string]any
	if err := json.Unmarshal(legacyMetadata, &legacyFields); err != nil {
		t.Fatal(err)
	}
	delete(legacyFields, "commit_version")
	delete(legacyFields, "committed_bytes")
	legacyMetadata, _ = json.Marshal(legacyFields)
	if err := os.WriteFile(legacyMetadataPath, legacyMetadata, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpmovePartialPath(cfg.ImportRoot, legacyID), archive, 0600); err != nil {
		t.Fatal(err)
	}
	legacyResume := start(app, legacyID)
	if legacyResume["restarted_unverified"] != true || legacyResume["uploaded_bytes"] != float64(0) {
		t.Fatalf("legacy partial was treated as verified: %+v", legacyResume)
	}
	if info, err := os.Stat(cpmovePartialPath(cfg.ImportRoot, legacyID)); err != nil || info.Size() != 0 {
		t.Fatalf("legacy unverified data was not cleared: info=%v err=%v", info, err)
	}
}

func TestCPMoveUploadInventoryExposesFailedInspection(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "failed-inspection-upload"
	archive := []byte("invalid archive")
	path := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(path, archive, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	upload := cpmoveUpload{
		ID: id, Path: path, Filename: "broken.tar.gz", Size: int64(len(archive)),
		SHA256: hex.EncodeToString(sum[:]), Owner: "admin", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().Add(time.Hour).UTC(), InspectionState: "failed",
		InspectionError: "archive verification failed", InspectionJobID: "job-failed-inspection",
	}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "admin", DevelopmentAdmin: true}, Metrics: NewMetrics()}
	response := httptest.NewRecorder()
	app.cpmoveUploads(response, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("inventory status=%d body=%s", response.Code, response.Body.String())
	}
	var inventory struct {
		Uploads []stagedCPMoveUpload `json:"uploads"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &inventory); err != nil {
		t.Fatal(err)
	}
	if len(inventory.Uploads) != 1 {
		t.Fatalf("inventory uploads=%+v", inventory.Uploads)
	}
	got := inventory.Uploads[0]
	if got.InspectionState != "failed" || got.InspectionError != upload.InspectionError || got.InspectionJobID != upload.InspectionJobID {
		t.Fatalf("failed inspection state was omitted from inventory: %+v", got)
	}
}

func TestFinalizationRetryReturnsActiveInspectionWithoutWaitingForLock(t *testing.T) {
	cfg := uploadTestConfig(t)
	archive := []byte("finalized archive")
	const id = "finalized-inspection-in-progress"
	path := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(path, archive, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(archive)
	upload := cpmoveUpload{
		ID: id, Path: path, Filename: "customer.tar.gz", Size: int64(len(archive)), SHA256: hex.EncodeToString(checksum[:]),
		Owner: "alice", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(), InspectionState: "pending",
	}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	job, err := jobs.Enqueue("cpmove.inspect", "alice", "inspect-finalized-upload", payload, 3)
	if err != nil {
		t.Fatal(err)
	}
	upload.InspectionJobID = job.ID
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	lock, err := acquireCPMoveUploadLock(cfg.ImportRoot, id, false)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		app.completeCPMoveUpload(response, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads/"+id, nil), id, "alice")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = lock.Close()
		<-done
		t.Fatal("finalization retry waited for the inspection lock instead of returning the existing job")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusAccepted {
		t.Fatalf("finalization retry status=%d body=%s", response.Code, response.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["inspection_job_id"] != job.ID {
		t.Fatalf("retry returned inspection job %v, want %s", result["inspection_job_id"], job.ID)
	}
}

func TestRestoreRejectsInvalidOrMissingUploadBeforeCreatingLockFiles(t *testing.T) {
	cfg := uploadTestConfig(t)
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Metrics: NewMetrics()}
	for _, tc := range []struct {
		name string
		id   string
		want int
	}{
		{name: "malformed", id: "../../outside", want: http.StatusBadRequest},
		{name: "missing", id: "valid-but-absent-upload", want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			for name, value := range map[string]string{"confirm": "IMPORT", "upload_id": tc.id, "username": "alice"} {
				if err := form.WriteField(name, value); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/cpmove/import", &body)
			request.Header.Set("Content-Type", form.FormDataContentType())
			response := httptest.NewRecorder()
			app.importBackup(response, request)
			if response.Code != tc.want {
				t.Fatalf("restore status=%d want=%d body=%s", response.Code, tc.want, response.Body.String())
			}
		})
	}
	for _, tc := range []struct {
		id   string
		want int
	}{
		{id: "../../outside", want: http.StatusBadRequest},
		{id: "valid-but-absent-upload", want: http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		app.completeCPMoveUpload(response, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads/"+tc.id, nil), tc.id, "alice")
		if response.Code != tc.want {
			t.Fatalf("finalize missing ID %q status=%d want=%d body=%s", tc.id, response.Code, tc.want, response.Body.String())
		}
	}
	for _, name := range []string{cpmoveUploadLockCoordinationName, filepath.Base(cpmoveUploadLockPath(cfg.ImportRoot, "../../outside")), filepath.Base(cpmoveUploadLockPath(cfg.ImportRoot, "valid-but-absent-upload"))} {
		if _, err := os.Stat(filepath.Join(cfg.ImportRoot, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid/missing restore created lock artifact %q: %v", name, err)
		}
	}
}

func TestQueuedRestorePinsCPMoveArchiveAgainstDiscardAndRetention(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "pinned-restore-archive"
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	archive := []byte("validated archive")
	if err := os.WriteFile(archivePath, archive, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(archive)
	upload := cpmoveUpload{ID: id, Path: archivePath, Filename: "customer.tar.gz", Size: int64(len(archive)), SHA256: hex.EncodeToString(checksum[:]), Owner: "alice", CreatedAt: time.Now().Add(-48 * time.Hour), ExpiresAt: time.Now().Add(-time.Hour)}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveRequest{UploadID: id, Filename: upload.Filename, Size: upload.Size, User: "alice", Actor: "alice"})
	if _, err := jobs.Enqueue("cpmove.restore", "alice", "restore-pinned-archive", payload, 3); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	response := httptest.NewRecorder()
	app.discardCPMoveUpload(response, httptest.NewRequest(http.MethodDelete, "/api/cpmove/uploads/"+id, nil), "alice")
	if response.Code != http.StatusConflict {
		t.Fatalf("discard status=%d body=%s, want active-restore conflict", response.Code, response.Body.String())
	}
	if err := CleanupImportStages(cfg.ImportRoot, time.Hour, jobs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("retention removed an archive referenced by an active restore: %v", err)
	}
}

func TestQueuedInspectionPinsExpiredCPMoveArchiveAndStartsRetentionAfterVerification(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "pinned-inspection-archive"
	archive, err := os.ReadFile(makeTarGz(t, map[string]string{"cpmove-account/homedir/public_html/index.php": "site"}))
	if err != nil {
		t.Fatal(err)
	}
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(archivePath, archive, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(archive)
	stat, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	upload := cpmoveUpload{
		ID: id, Path: archivePath, Filename: "customer.tar.gz", Size: int64(len(archive)),
		SHA256: hex.EncodeToString(checksum[:]), Owner: "alice", CreatedAt: time.Now().Add(-48 * time.Hour),
		ExpiresAt: time.Now().Add(-time.Hour), FileModTimeUnixNano: stat.ModTime().UnixNano(), InspectionState: "pending",
	}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	job, err := jobs.Enqueue("cpmove.inspect", "alice", "inspect-expired-archive", payload, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := CleanupImportStages(cfg.ImportRoot, time.Hour, jobs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("retention removed archive referenced by active inspection: %v", err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	listed := httptest.NewRecorder()
	app.cpmoveUploads(listed, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if listed.Code != http.StatusOK || !bytes.Contains(listed.Body.Bytes(), []byte(id)) || !bytes.Contains(listed.Body.Bytes(), []byte(`"inspection_state":"pending"`)) {
		t.Fatalf("expired archive with active inspection disappeared from inventory: status=%d body=%s", listed.Code, listed.Body.String())
	}
	if _, err := app.handleCPMoveInspectionJob(context.Background(), job); err != nil {
		t.Fatalf("accepted inspection failed after interactive expiration: %v", err)
	}
	verified, err := readCPMoveUpload(cfg.ImportRoot, id)
	if err != nil {
		t.Fatalf("verified archive was not readable: %v", err)
	}
	if verified.InspectionState != "ready" || !verified.ExpiresAt.After(time.Now()) {
		t.Fatalf("inspection did not start the interactive retention period: state=%q expiry=%s", verified.InspectionState, verified.ExpiresAt)
	}
}

func TestQueuedInspectionPreventsManualCPMoveArchiveDiscard(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "pinned-inspection-discard"
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	archive := []byte("archive queued for durable inspection")
	if err := os.WriteFile(archivePath, archive, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(archive)
	if err := persistCPMoveUpload(cfg.ImportRoot, cpmoveUpload{ID: id, Path: archivePath, Filename: "customer.tar.gz", Size: int64(len(archive)), SHA256: hex.EncodeToString(checksum[:]), Owner: "alice", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), InspectionState: "pending"}); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	if _, err := jobs.Enqueue("cpmove.inspect", "alice", "inspect-pinned-archive", payload, 3); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	response := httptest.NewRecorder()
	app.discardCPMoveUpload(response, httptest.NewRequest(http.MethodDelete, "/api/cpmove/uploads/"+id, nil), "alice")
	if response.Code != http.StatusConflict {
		t.Fatalf("discard status=%d body=%s, want active-inspection conflict", response.Code, response.Body.String())
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("manual discard removed archive referenced by an active inspection: %v", err)
	}
}

func TestQueuedRestoreExecutesAfterUploadExpiration(t *testing.T) {
	root := t.TempDir()
	cfg := LoadConfig()
	cfg.ImportRoot = filepath.Join(root, "imports")
	cfg.WebRoot = filepath.Join(root, "www")
	cfg.RecoveryRoot = filepath.Join(root, "recovery")
	cfg.AuditLog = filepath.Join(root, "audit.jsonl")
	cfg.MailRoot = filepath.Join(root, "mail")
	cfg.MinFreeBytes = 1
	cfg.SiteCtl = ""
	for _, dir := range []string{cfg.ImportRoot, filepath.Join(cfg.WebRoot, "sites"), cfg.RecoveryRoot, cfg.MailRoot} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	source := makeTarGz(t, map[string]string{
		"cpmove-alice/homedir/public_html/index.php": "customer site",
	})
	archiveBytes, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	const id = "expired-but-queued-restore"
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(archivePath, archiveBytes, 0600); err != nil {
		t.Fatal(err)
	}
	archiveFile, header := openMultipartArchive(t, archivePath, "cpmove-alice.tar.gz")
	inspection, err := InspectCPMove(archiveFile, header)
	closeErr := archiveFile.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("inspect archive: %v (close: %v)", err, closeErr)
	}
	checksum := sha256.Sum256(archiveBytes)
	stat, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	upload := cpmoveUpload{
		ID: id, Path: archivePath, Filename: "cpmove-alice.tar.gz", Size: int64(len(archiveBytes)),
		SHA256: hex.EncodeToString(checksum[:]), Owner: "admin", CreatedAt: time.Now().Add(-48 * time.Hour),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	applyCPMoveInspection(&upload, inspection, upload.SHA256, stat.ModTime(), "inspection-job")
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(root, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "admin"}, Jobs: jobs, Metrics: NewMetrics()}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false)
	if err != nil || plan.Status != "ready" {
		t.Fatalf("destination plan = %+v, %v", plan, err)
	}
	payload, err := json.Marshal(durableCPMoveRequest{
		UploadID: id, Filename: upload.Filename, Size: upload.Size, User: "alice", Actor: "admin",
		PlanDigest: cpmovePlanDigest(plan),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Enqueue("cpmove.restore", "alice", "restore-expired-upload", payload, 3); err != nil {
		t.Fatal(err)
	}
	// The operator accepted the restore while the archive was live; it expires
	// while the queued job waits behind other work.
	upload.ExpiresAt = time.Now().Add(-time.Hour)
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	if _, err := readCPMoveUpload(cfg.ImportRoot, id); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired archive remained available to interactive access: %v", err)
	}
	job, claimed, err := jobs.ClaimNext("test-worker", "cpmove.restore")
	if err != nil || !claimed || job.State != "running" {
		t.Fatalf("claim queued restore = (%+v, %t), %v", job, claimed, err)
	}
	output, err := app.handleCPMoveJob(context.Background(), job)
	if err != nil {
		t.Fatalf("accepted restore failed after upload expiration: %v", err)
	}
	var restored ImportResult
	if err := json.Unmarshal(output, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.FilesRestored || restored.User != "alice" {
		t.Fatalf("queued restore did not execute successfully: %+v", restored)
	}
}

func TestRetentionRechecksRestoreReferencesAfterLockingArchive(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "stale-retention-reference-snapshot"
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	archive := []byte("validated archive")
	if err := os.WriteFile(archivePath, archive, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(archive)
	upload := cpmoveUpload{
		ID: id, Path: archivePath, Filename: "customer.tar.gz", Size: int64(len(archive)),
		SHA256: hex.EncodeToString(checksum[:]), Owner: "alice", CreatedAt: time.Now().Add(-48 * time.Hour),
		ExpiresAt: time.Now().Add(-time.Hour),
	}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	j, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveRequest{UploadID: id, Filename: upload.Filename, Size: upload.Size, User: "alice", Actor: "alice"})
	if _, err := j.Enqueue("cpmove.restore", "alice", "retention-recheck-restore", payload, 3); err != nil {
		t.Fatal(err)
	}
	// Simulate a restore arriving after CleanupImportStages took an empty
	// reference snapshot but before it acquired this archive's lock.
	handled, err := cleanupCPMoveUploadArtifact(cfg.ImportRoot, filepath.Base(archivePath), time.Now(), time.Now().Add(-time.Minute), map[string]struct{}{}, j)
	if err != nil || !handled {
		t.Fatalf("cleanup result = (%t, %v)", handled, err)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("retention removed archive referenced by a restore accepted after its initial snapshot: %v", err)
	}
	if _, err := os.Stat(cpmoveUploadMetadataPath(cfg.ImportRoot, id)); err != nil {
		t.Fatalf("retention removed metadata referenced by the restore: %v", err)
	}
}

func TestInspectionRejectsArchiveChangedAfterFinalization(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "tampered-finalized-archive"
	source := []byte("original archive data")
	sourceHash := sha256.Sum256(source)
	chunks := []string{hex.EncodeToString(sourceHash[:])}
	path := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(path, []byte("tampered archive data"), 0600); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	job, err := jobs.Enqueue("cpmove.inspect", "alice", "inspection-tampered-finalized", payload, 3)
	if err != nil {
		t.Fatal(err)
	}
	upload := cpmoveUpload{ID: id, Path: path, Filename: "archive.tar.gz", Size: int64(len(source)), SourceFingerprint: cpmoveSourceFingerprint(int64(len(source)), chunks), SourceChunkSHA256: chunks, Owner: "alice", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), InspectionState: "pending"}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Jobs: jobs}
	if _, err := app.handleCPMoveInspectionJob(context.Background(), job); err == nil || !isNonRetryableJobError(err) {
		t.Fatalf("modified finalized archive error = %v, want permanent integrity failure", err)
	}
	stored, err := readCPMoveUpload(cfg.ImportRoot, id)
	if err != nil || stored.InspectionState != "failed" || stored.SHA256 != "" {
		t.Fatalf("corrupted bytes became the accepted checksum baseline: metadata=%+v err=%v", stored, err)
	}
}

func TestInvalidArchiveInspectionIsPermanentJobFailure(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "invalid-archive-content"
	content := []byte("not an archive")
	checksum := sha256.Sum256(content)
	chunks := []string{hex.EncodeToString(checksum[:])}
	path := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	job, err := jobs.Enqueue("cpmove.inspect", "alice", "inspection-invalid-archive", payload, 3)
	if err != nil {
		t.Fatal(err)
	}
	upload := cpmoveUpload{ID: id, Path: path, Filename: "invalid.tar.gz", Size: int64(len(content)), SourceFingerprint: cpmoveSourceFingerprint(int64(len(content)), chunks), SourceChunkSHA256: chunks, Owner: "alice", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), InspectionState: "pending"}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Jobs: jobs}
	claimed, ok, err := jobs.ClaimNext("inspection-worker", "cpmove.inspect")
	if err != nil || !ok || claimed.ID != job.ID {
		t.Fatalf("claim inspection job = (%+v, %t), %v", claimed, ok, err)
	}
	if _, err := app.handleCPMoveInspectionJob(context.Background(), claimed); err == nil || !isNonRetryableJobError(err) {
		t.Fatalf("invalid archive error = %v, want permanent job failure", err)
	} else if failErr := jobs.failClaim(claimed.ID, claimed.LeaseToken, err.Error(), false); failErr != nil {
		t.Fatalf("persist permanent inspection failure: %v", failErr)
	}
	stored, err := readCPMoveUpload(cfg.ImportRoot, id)
	if err != nil || stored.InspectionState != "failed" || stored.InspectionError == "" {
		t.Fatalf("invalid archive failure was not persisted: metadata=%+v err=%v", stored, err)
	}
	failed, ok := jobs.Get(job.ID)
	if !ok || failed.State != "dead-letter" || failed.Error == "" {
		t.Fatalf("invalid archive did not appear as a failed operation: job=%+v found=%t", failed, ok)
	}
}

func TestInspectionRequestReturnsExistingJobWithoutWaitingForWorkerLock(t *testing.T) {
	cfg := uploadTestConfig(t)
	const id = "inspection-already-queued"
	archivePath := cpmoveUploadPath(cfg.ImportRoot, id)
	if err := os.WriteFile(archivePath, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	jobs, err := OpenDurableJobs(filepath.Join(cfg.ImportRoot, "jobs.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(durableCPMoveInspectionRequest{UploadID: id, Owner: "alice"})
	job, err := jobs.Enqueue("cpmove.inspect", "alice", "inspection-already-queued", payload, 3)
	if err != nil {
		t.Fatal(err)
	}
	upload := cpmoveUpload{ID: id, Path: archivePath, Filename: "customer.tar.gz", Size: int64(len("archive")), Owner: "alice", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), InspectionState: "pending", InspectionJobID: job.ID}
	if err := persistCPMoveUpload(cfg.ImportRoot, upload); err != nil {
		t.Fatal(err)
	}
	workerLock, err := acquireCPMoveUploadLock(cfg.ImportRoot, id, false)
	if err != nil {
		t.Fatal(err)
	}
	defer workerLock.Close()
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Jobs: jobs, Metrics: NewMetrics()}
	responseCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/cpmove/inspect", strings.NewReader(`{"upload_id":"`+id+`"}`))
		request.Header.Set("Content-Type", "application/json")
		app.inspect(response, request)
		responseCh <- response
	}()
	select {
	case response := <-responseCh:
		if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), job.ID) {
			t.Fatalf("inspection response status=%d body=%s", response.Code, response.Body.String())
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("inspection request blocked behind the worker's archive lock")
	}
}

func TestExpiredUploadLockFilesAreReclaimedOnlyWhenIdle(t *testing.T) {
	root := t.TempDir()
	const id = "reclaimable-lock"
	lockPath := cpmoveUploadLockPath(root, id)
	active, err := acquireCPMoveUploadLock(root, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := CleanupImportStages(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("cleanup removed a lock that was held: %v", err)
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CleanupImportStages(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("idle lock file was not reclaimed: %v", err)
	}
	reopened, err := acquireCPMoveUploadLock(root, id, false)
	if err != nil {
		t.Fatalf("lock could not be safely recreated after reclamation: %v", err)
	}
	_ = reopened.Close()
}

func TestCPMoveChunkIdleBodyGuardTimesOutStalledClient(t *testing.T) {
	previous := uploadIdleTimeout
	uploadIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { uploadIdleTimeout = previous })
	cfg := uploadTestConfig(t)
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}, Metrics: NewMetrics()}
	data := bytes.Repeat([]byte("x"), 1<<20)
	sum := sha256.Sum256(data)
	body, _ := json.Marshal(map[string]any{"filename": "customer.tar.gz", "size": len(data), "chunk_sha256": []string{hex.EncodeToString(sum[:])}})
	start := httptest.NewRecorder()
	app.cpmoveUploads(start, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads", bytes.NewReader(body)))
	if start.Code != http.StatusCreated {
		t.Fatalf("start status=%d body=%s", start.Code, start.Body.String())
	}
	var started map[string]any
	if err := json.Unmarshal(start.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	id := started["upload_id"].(string)
	timeouts := httputil.DefaultTimeouts()
	handler := timeouts.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app.cpmoveUploadChunk(w, r)
	}))
	server := httptest.NewServer(handler)
	defer server.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	request, err := http.NewRequest(http.MethodPut, server.URL+"/api/cpmove/uploads/"+id, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = 1 << 20
	request.Header.Set("Upload-Offset", "0")
	request.Header.Set("Upload-Checksum", strings.Repeat("0", 64))
	go func() {
		_, _ = writer.Write(bytes.Repeat([]byte("x"), 64<<10))
		time.Sleep(2 * time.Second)
		_ = writer.Close()
	}()
	startedAt := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestTimeout {
		responseBody, _ := io.ReadAll(response.Body)
		t.Fatalf("status=%d body=%s, want idle timeout 408", response.StatusCode, responseBody)
	}
	if elapsed := time.Since(startedAt); elapsed > 5*time.Second {
		t.Fatalf("idle chunk body held the request for %s", elapsed)
	}
	if info, err := os.Stat(cpmovePartialPath(cfg.ImportRoot, id)); err != nil || info.Size() != 0 {
		t.Fatalf("stalled chunk changed committed upload data: info=%v err=%v", info, err)
	}
}

func TestResumableCPMoveUploadReservesRemainingAndFinalStagingSpace(t *testing.T) {
	cfg := uploadTestConfig(t)
	demands := resumableCPMoveUploadDemands(cfg, 1000, 400)
	if len(demands) != 2 || demands[0].Path != cfg.ImportRoot || demands[0].Bytes != 1600 || demands[1].Path != filepath.Join(cfg.WebRoot, "sites") || demands[1].Bytes != 1000 {
		t.Fatalf("resumable upload demands=%+v", demands)
	}
	if got := resumableCPMoveUploadDemands(cfg, 1000, 1000)[0].Bytes; got != 1000 {
		t.Fatalf("finalize demand=%d, want expansion-only demand 1000", got)
	}
}
