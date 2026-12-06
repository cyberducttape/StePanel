package stepanel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestCPMoveUploadResumesPartialTransferAcrossAppRestart(t *testing.T) {
	cfg := uploadTestConfig(t)
	archivePath := makeTarGz(t, map[string]string{"cpmove-account/homedir/public_html/index.php": "customer site"})
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}}

	start := func(app *App, resumeID string) map[string]any {
		body, _ := json.Marshal(map[string]any{"filename": "customer.tar.gz", "size": len(archive), "upload_id": resumeID})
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
	half := len(archive) / 2
	put := func(app *App, offset int, data []byte) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/cpmove/uploads/"+id, bytes.NewReader(data))
		request.Header.Set("Upload-Offset", strconv.Itoa(offset))
		sum := sha256.Sum256(data)
		request.Header.Set("Upload-Checksum", hex.EncodeToString(sum[:]))
		response := httptest.NewRecorder()
		app.cpmoveUploadChunk(response, request)
		return response
	}
	badChecksum := httptest.NewRequest(http.MethodPut, "/api/cpmove/uploads/"+id, bytes.NewReader(archive[:half]))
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
	chunk := put(app, 0, archive[:half])
	if chunk.Code != http.StatusOK {
		t.Fatalf("first chunk status=%d body=%s", chunk.Code, chunk.Body.String())
	}
	stale := put(app, 0, archive[half:])
	if stale.Code != http.StatusConflict || stale.Header().Get("Upload-Offset") != strconv.Itoa(half) {
		t.Fatalf("stale offset status=%d offset=%q body=%s", stale.Code, stale.Header().Get("Upload-Offset"), stale.Body.String())
	}

	// A newly constructed application reads only durable partial metadata and
	// file size; the process that accepted the first half is no longer needed.
	app = &App{Config: cfg, Auth: Auth{Username: "alice", DevelopmentAdmin: true}}
	resumed := start(app, id)
	if resumed["upload_id"] != id || int(resumed["uploaded_bytes"].(float64)) != half {
		t.Fatalf("resume state=%v, want id %s offset %d", resumed, id, half)
	}
	list := httptest.NewRecorder()
	app.cpmoveUploads(list, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if list.Code != http.StatusOK || !bytes.Contains(list.Body.Bytes(), []byte(`"uploaded_bytes":`+strconv.Itoa(half))) {
		t.Fatalf("partial list status=%d body=%s", list.Code, list.Body.String())
	}

	app.Auth.Username = "bob"
	other := httptest.NewRecorder()
	app.cpmoveUploads(other, httptest.NewRequest(http.MethodGet, "/api/cpmove/uploads", nil))
	if bytes.Contains(other.Body.Bytes(), []byte(id)) {
		t.Fatalf("partial upload leaked to another account: %s", other.Body.String())
	}
	app.Auth.Username = "alice"
	last := put(app, half, archive[half:])
	if last.Code != http.StatusOK {
		t.Fatalf("final chunk status=%d body=%s", last.Code, last.Body.String())
	}
	complete := httptest.NewRecorder()
	app.cpmoveUploadItem(complete, httptest.NewRequest(http.MethodPost, "/api/cpmove/uploads/"+id, nil))
	if complete.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", complete.Code, complete.Body.String())
	}
	upload, err := readCPMoveUpload(cfg.ImportRoot, id)
	if err != nil {
		t.Fatalf("resumed archive was not promoted to an inspectable upload: %v", err)
	}
	if upload.Size != int64(len(archive)) {
		t.Fatalf("final size=%d want=%d", upload.Size, len(archive))
	}
	if _, err := os.Stat(filepath.Join(cfg.ImportRoot, "upload-"+id+".partial.json")); !os.IsNotExist(err) {
		t.Fatalf("partial metadata remained after completion: %v", err)
	}
	if time.Until(upload.ExpiresAt) <= 0 {
		t.Fatal("completed upload is already expired")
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
