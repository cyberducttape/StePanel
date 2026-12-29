package rootbroker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateCaddyViewPaths(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		target  string
		wantErr bool
	}{
		{name: "managed site view", source: "/home/customer", target: "/var/www/.stepanel-caddy-views/site-1"},
		{name: "relative source", source: "home/customer", target: "/var/www/.stepanel-caddy-views/site-1", wantErr: true},
		{name: "noncanonical source", source: "/home/../etc", target: "/var/www/.stepanel-caddy-views/site-1", wantErr: true},
		{name: "foreign target", source: "/home/customer", target: "/var/www/sites/site-1", wantErr: true},
		{name: "nested target", source: "/home/customer", target: "/var/www/.stepanel-caddy-views/site-1/public", wantErr: true},
		{name: "invalid site name", source: "/home/customer", target: "/var/www/.stepanel-caddy-views/../site", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCaddyViewPaths(tt.source, tt.target)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateCaddyViewPaths() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestOpenDirectoryNoSymlinksRejectsSymlinkedComponent(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "actual")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if fd, err := openDirectoryNoSymlinks(link); err == nil {
		_ = os.NewFile(uintptr(fd), "unexpected").Close()
		t.Fatal("openDirectoryNoSymlinks accepted a symlink")
	}
}
