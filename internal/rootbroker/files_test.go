package rootbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cyberducttape/StePanel/internal/sitefiles"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
)

type failedStreamReader struct{}

func (failedStreamReader) Read(p []byte) (int, error) {
	copy(p, "partial")
	return len("partial"), errors.New("simulated interrupted upload")
}

func TestValidatorFilesRequestsAcceptOnlyCanonicalPaths(t *testing.T) {
	v := NewValidator("/var/www")
	valid := []*FilesRequest{
		{Action: "list", Site: "alice", TenantID: "alice"},
		{Action: "list", Site: "alice", TenantID: "alice", Path: "wp-content/themes"},
		{Action: "read", Site: "alice", TenantID: "alice", Path: "index.php"},
		{Action: "download", Site: "alice", TenantID: "alice", Path: "archive.tar", StreamResponse: true},
		{Action: "write", Site: "alice", TenantID: "alice", Path: "index.php", ExpectedRevision: sitefiles.CreateOnlyPrecondition, StreamContent: true, ContentReader: strings.NewReader("<?php")},
		{Action: "write", Site: "alice", TenantID: "alice", Path: "index.php", ExpectedRevision: sitefiles.Revision([]byte("old")), StreamContent: true, ContentReader: strings.NewReader("<?php")},
		{Action: "mkdir", Site: "alice", TenantID: "alice", Path: "assets"},
		{Action: "rename", Site: "alice", TenantID: "alice", Path: "a.txt", Destination: "assets/a.txt"},
		{Action: "delete", Site: "alice", TenantID: "alice", Path: "assets"},
	}
	for _, req := range valid {
		if err := v.ValidateRequest(&Request{RequestType: "files", Files: req}); err != nil {
			t.Errorf("valid %s request rejected: %v", req.Action, err)
		}
	}
	invalid := []*FilesRequest{
		{Action: "list", Site: "../alice"},
		{Action: "list", Site: "alice"},
		{Action: "list", Site: "alice", Path: "../bob"},
		{Action: "list", Site: "alice", Path: "/etc"},
		{Action: "read", Site: "alice", Path: "a/./b"},
		{Action: "write", Site: "alice", Path: ""},
		{Action: "delete", Site: "alice", Path: ""},
		{Action: "rename", Site: "alice", Path: "a", Destination: ""},
		{Action: "rename", Site: "alice", Path: "a", Destination: "../a"},
		{Action: "mkdir", Site: "alice", Path: "a", Destination: "b"},
		{Action: "read", Site: "alice", Path: "a", StreamContent: true, ContentReader: strings.NewReader("x")},
		{Action: "write", Site: "alice", Path: "missing-stream"},
		{Action: "write", Site: "alice", Path: "index.php", ExpectedRevision: "not-a-revision", StreamContent: true, ContentReader: strings.NewReader("x")},
		{Action: "write", Site: "alice", TenantID: "alice", Path: "index.php", StreamContent: true, ContentReader: strings.NewReader("x")},
		{Action: "read", Site: "alice", Path: "index.php", ExpectedRevision: sitefiles.Revision([]byte("old"))},
		{Action: "download", Site: "alice", Path: "archive.tar"},
		{Action: "chmod", Site: "alice", Path: "a"},
	}
	for _, req := range invalid {
		if err := v.ValidateRequest(&Request{RequestType: "files", Files: req}); err == nil {
			t.Errorf("invalid files request accepted: %s %q %q", req.Action, req.Path, req.Destination)
		}
	}
}

func TestValidatorFilesRequestRequiresTenantContext(t *testing.T) {
	req := &Request{RequestType: "files", Files: &FilesRequest{Action: "list", Site: "alice"}}
	if err := NewValidator("/var/www").ValidateRequest(req); err == nil {
		t.Fatal("file request without a tenant claim passed broker validation")
	}
}

func TestFilesMutationsRequireFencing(t *testing.T) {
	for action, fenced := range map[string]bool{"list": false, "read": false, "download": false, "write": true, "mkdir": true, "rename": true, "delete": true} {
		if got := requestRequiresFencing(&Request{RequestType: "files", Files: &FilesRequest{Action: action}}); got != fenced {
			t.Errorf("files %s requires fencing = %v, want %v", action, got, fenced)
		}
	}
}

func TestBrokerFilesDownloadStreamsOutsideJSONResponse(t *testing.T) {
	broker, _, _ := newAccountBroker(t)
	stub := filepath.Join(t.TempDir(), "stepanel-filectl")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '5\\nhello'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	broker.filectl = stub
	var response *Response
	var body bytes.Buffer
	err := broker.StreamFileDownload(context.Background(), &Request{RequestType: "files", Files: &FilesRequest{
		Action: "download", Site: "alice", TenantID: "alice", Path: "archive.tar", StreamResponse: true,
	}}, func(value *Response) error { response = value; return nil }, &body)
	if err != nil {
		t.Fatal(err)
	}
	if response == nil || !response.OK {
		t.Fatalf("metadata response = %+v", response)
	}
	var details FilesResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || details.Size != 5 {
		t.Fatalf("download metadata = %+v, %v", details, err)
	}
	if body.String() != "hello" {
		t.Fatalf("streamed bytes = %q, want hello", body.String())
	}
}

func TestBrokerFilesRejectsCrossTenantRequestBeforeHelper(t *testing.T) {
	broker, db, _ := newAccountBroker(t)
	if _, err := db.Exec(`INSERT INTO tenant_sites(site, username, updated_at) VALUES ('bob-site', 'bob', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sitelayout.AllocateAccount(db, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := sitelayout.Place(db, sitelayout.Placement{Site: "bob-site", Account: "bob", UnixUser: "bob", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "helper-ran")
	stub := filepath.Join(t.TempDir(), "stepanel-filectl")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	broker.filectl = stub
	resp, err := broker.handleFilesRequest(context.Background(), &FilesRequest{
		Action: "read", Site: "bob-site", TenantID: "alice", Path: "index.php",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || !strings.Contains(resp.Error, "not authorized") {
		t.Fatalf("cross-tenant broker response = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("privileged file helper ran for a cross-tenant request: %v", err)
	}
}

func TestBrokerFilesRunAsTheRecordedAccountUser(t *testing.T) {
	broker, db, _ := newAccountBroker(t)
	if _, err := db.Exec(`INSERT INTO site_identities (site, username, created_at) VALUES ('legacy', 'sp-legacy', 0)`); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "filectl.args")
	stdin := filepath.Join(t.TempDir(), "filectl.stdin")
	stub := filepath.Join(t.TempDir(), "stepanel-filectl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + record + "\ncase $1 in\n" +
		"  list) printf 'f\\t5\\t640\\t1700000000\\tindex.php\\nd\\t4096\\t2750\\t1700000000\\tassets\\n' ;;\n" +
		"  read) printf 'hello' ;;\n" +
		"  write|write-large) cat > " + stdin + " ;;\n" +
		"  delete) echo 'path does not exist' >&2; exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	broker.filectl = stub
	ctx := context.Background()
	run := func(req *FilesRequest) (*Response, FilesResponse) {
		t.Helper()
		resp, err := broker.handleFilesRequest(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		var details FilesResponse
		if resp.OK && len(resp.Details) > 0 {
			if err := json.Unmarshal(resp.Details, &details); err != nil {
				t.Fatal(err)
			}
		}
		return resp, details
	}
	resp, details := run(&FilesRequest{Action: "list", Site: "alice", TenantID: "alice"})
	if !resp.OK || details.Listing == nil || len(details.Listing.Entries) != 2 || details.Listing.Entries[0].Name != "assets" {
		t.Fatalf("list = %+v, %+v", resp, details)
	}
	if resp, details = run(&FilesRequest{Action: "read", Site: "alice", TenantID: "alice", Path: "index.php"}); !resp.OK || string(details.Content) != "hello" {
		t.Fatalf("read = %+v, %q", resp, details.Content)
	}
	if resp, _ = run(&FilesRequest{Action: "write", Site: "alice", TenantID: "alice", Path: "index.php", StreamContent: true, ContentReader: strings.NewReader("<?php echo 1;")}); !resp.OK {
		t.Fatalf("write = %s", resp.Error)
	}
	if resp, _ = run(&FilesRequest{Action: "write", Site: "alice", TenantID: "alice", Path: "too-large", StreamContent: true, ContentReader: bytes.NewReader(make([]byte, sitefiles.MaxWriteBytes+1))}); resp.OK || !strings.Contains(resp.Error, "larger than") {
		t.Fatalf("oversized stream response = %+v", resp)
	}
	if resp, _ = run(&FilesRequest{Action: "write", Site: "alice", TenantID: "alice", Path: "interrupted", StreamContent: true, ContentReader: failedStreamReader{}}); resp.OK || !strings.Contains(resp.Error, "incomplete") {
		t.Fatalf("interrupted stream response = %+v", resp)
	}
	if data, err := os.ReadFile(stdin); err != nil || string(data) != "<?php echo 1;" {
		t.Fatalf("helper stdin = %q, %v", data, err)
	}
	largeContent := bytes.Repeat([]byte("L"), sitefiles.MaxWriteBytes+1)
	if resp, _ = run(&FilesRequest{Action: "write-large", Site: "alice", TenantID: "alice", Path: "large.bin", StreamContent: true, ContentReader: bytes.NewReader(largeContent)}); !resp.OK {
		t.Fatalf("large streamed write = %+v", resp)
	}
	if data, err := os.ReadFile(stdin); err != nil || !bytes.Equal(data, largeContent) {
		t.Fatalf("large helper stdin length=%d err=%v", len(data), err)
	}
	if resp, _ = run(&FilesRequest{Action: "rename", Site: "alice", TenantID: "alice", Path: "a", Destination: "b"}); !resp.OK {
		t.Fatalf("rename = %s", resp.Error)
	}
	if resp, _ = run(&FilesRequest{Action: "delete", Site: "alice", TenantID: "alice", Path: "gone"}); resp.OK || !strings.Contains(resp.Error, "path does not exist") {
		t.Fatalf("delete error = %+v", resp)
	}
	// A legacy site is not in a hosting account and never reaches the helper.
	if resp, _ = run(&FilesRequest{Action: "list", Site: "legacy"}); resp.OK {
		t.Fatal("a legacy site was listed")
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "list alice alice \nread alice alice index.php\nwrite alice alice index.php \nwrite-large alice alice large.bin \nrename alice alice a b\ndelete alice alice gone\n"
	if string(data) != want {
		t.Fatalf("helper calls =\n%s\nwant\n%s", data, want)
	}
}

func TestBrokerFilesReadReportsGrownFileAsRefusal(t *testing.T) {
	broker, _, _ := newAccountBroker(t)
	stub := filepath.Join(t.TempDir(), "stepanel-filectl")
	// The helper emits one byte past the limit when a file grew after its
	// size check; the broker must refuse it in the customer-visible form.
	script := "#!/bin/sh\nhead -c " + strconv.Itoa(sitefiles.MaxReadBytes+1) + " /dev/zero\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	broker.filectl = stub
	resp, err := broker.handleFilesRequest(context.Background(), &FilesRequest{Action: "read", Site: "alice", TenantID: "alice", Path: "growing.log"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || !strings.HasPrefix(resp.Error, "files read failed: ") || !strings.Contains(resp.Error, "larger than") {
		t.Fatalf("grown file read response = %+v", resp)
	}
}
