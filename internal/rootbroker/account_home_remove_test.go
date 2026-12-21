package rootbroker

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func accountHomeIdentity(t *testing.T, path string) (uint32, uint32, uint64, uint64) {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return stat.Uid, stat.Gid, uint64(stat.Dev), stat.Ino
}

func TestRemoveAccountHomeUsesJournalIdentityAndDoesNotFollowLinks(t *testing.T) {
	homeRoot := t.TempDir()
	home := filepath.Join(homeRoot, "account")
	if err := os.MkdirAll(filepath.Join(home, ".stepanel", "sites", "example.test"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".stepanel", "sites", "example.test", "index.php"), []byte("site"), 0o600); err != nil {
		t.Fatal(err)
	}
	uid, gid, device, inode := accountHomeIdentity(t, home)
	if err := RemoveAccountHome(homeRoot, "account", uid, gid, device, inode); err != nil {
		t.Fatalf("RemoveAccountHome: %v", err)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("home remains or has unexpected stat error: %v", err)
	}
	if contents, err := os.ReadFile(outside); err != nil || string(contents) != "outside" {
		t.Fatalf("outside symlink target changed: contents=%q err=%v", contents, err)
	}
	if err := RemoveAccountHome(homeRoot, "account", uid, gid, device, inode); err != nil {
		t.Fatalf("removing an already absent home should be idempotent: %v", err)
	}
}

func TestRemoveAccountHomeRejectsReplacedIdentityBeforeMutation(t *testing.T) {
	homeRoot := t.TempDir()
	home := filepath.Join(homeRoot, "account")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	uid, gid, device, inode := accountHomeIdentity(t, home)
	for _, test := range []struct {
		name   string
		uid    uint32
		gid    uint32
		device uint64
		inode  uint64
	}{
		{name: "uid", uid: uid + 1, gid: gid, device: device, inode: inode},
		{name: "gid", uid: uid, gid: gid + 1, device: device, inode: inode},
		{name: "device", uid: uid, gid: gid, device: device + 1, inode: inode},
		{name: "inode", uid: uid, gid: gid, device: device, inode: inode + 1},
	} {
		if err := RemoveAccountHome(homeRoot, "account", test.uid, test.gid, test.device, test.inode); err == nil {
			t.Errorf("%s mismatch was accepted", test.name)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("%s mismatch mutated the home: %v", test.name, err)
		}
	}
}

func TestRemoveAccountHomeRejectsSameFilesystemBindMount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("bind-mount test requires root")
	}
	homeRoot := t.TempDir()
	home := filepath.Join(homeRoot, "account")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(source, "keep")
	if err := os.WriteFile(sourceFile, []byte("mounted data"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "mounted")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mounts unavailable in this test environment: %v", err)
	}
	defer func() {
		if err := unix.Unmount(target, 0); err != nil {
			t.Errorf("unmount test fixture: %v", err)
		}
	}()
	uid, gid, device, inode := accountHomeIdentity(t, home)
	if err := RemoveAccountHome(homeRoot, "account", uid, gid, device, inode); err == nil {
		t.Fatal("same-filesystem bind mount was crossed")
	}
	if contents, err := os.ReadFile(sourceFile); err != nil || string(contents) != "mounted data" {
		t.Fatalf("mounted source changed: contents=%q err=%v", contents, err)
	}
}
