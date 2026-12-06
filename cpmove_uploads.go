package stepanel

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type stagedCPMoveUpload struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
}

// cpmoveUploads returns only the current administrator's completed, unexpired
// uploads. The archive remains private and is revalidated before inspection or
// import; this list avoids re-uploading it after a browser refresh.
func (a *App) cpmoveUploads(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(a.Config.ImportRoot)
	if err != nil {
		http.Error(w, "staged migration uploads are unavailable", http.StatusServiceUnavailable)
		return
	}
	owner := a.Auth.UsernameForRequest(r)
	if owner == "" {
		http.Error(w, "administrator identity is unavailable", http.StatusUnauthorized)
		return
	}
	uploads := make([]stagedCPMoveUpload, 0, 8)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(name, "upload-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "upload-"), ".json")
		upload, err := readCPMoveUpload(a.Config.ImportRoot, id)
		if err != nil || upload.Owner != owner {
			continue
		}
		info, err := os.Lstat(cpmoveUploadPath(a.Config.ImportRoot, id))
		if err != nil || !info.Mode().IsRegular() || info.Size() != upload.Size {
			continue
		}
		uploads = append(uploads, stagedCPMoveUpload{
			ID: upload.ID, Filename: filepath.Base(upload.Filename), Size: upload.Size,
			CreatedAt: upload.CreatedAt.UTC().Format(time.RFC3339),
			ExpiresAt: upload.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(uploads, func(i, j int) bool {
		return uploads[i].CreatedAt > uploads[j].CreatedAt
	})
	if len(uploads) > 20 {
		uploads = uploads[:20]
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploads": uploads})
}
