package rootbroker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestParseCaddyProcessStartTimeHandlesParenthesizedCommand(t *testing.T) {
	fields := make([]string, 20)
	fields[0] = "S"
	for i := 1; i < len(fields); i++ {
		fields[i] = "0"
	}
	fields[19] = "1234567"
	stat := fmt.Sprintf("17 (caddy ) worker) %s", strings.Join(fields, " "))
	got, err := parseCaddyProcessStartTime(stat)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1234567 {
		t.Fatalf("start time = %d, want 1234567", got)
	}
}

func TestVerifyCaddyProcessStartTimeDetectsPIDReuse(t *testing.T) {
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	startTime, err := parseCaddyProcessStartTime(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyCaddyProcessStartTime(os.Getpid(), startTime); err != nil {
		t.Fatalf("current process identity was rejected: %v", err)
	}
	if err := verifyCaddyProcessStartTime(os.Getpid(), startTime+1); err == nil {
		t.Fatal("replacement process start time was accepted")
	}
}
