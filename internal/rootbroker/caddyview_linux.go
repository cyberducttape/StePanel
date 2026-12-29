//go:build linux

package rootbroker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// AttachCaddySiteView moves a detached, read-only, no-symlink-follow bind
// mount of source into target's mount namespace. Keeping the source mount FD
// open across setns avoids resolving a customer home through Caddy's
// ProtectHome overlay and avoids path-based cross-namespace mount failures.
func AttachCaddySiteView(pid int, expectedStartTime uint64, source, target string) (resultErr error) {
	if err := validateCaddyViewPaths(source, target); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("Caddy view attachment requires root")
	}
	if pid <= 1 {
		return errors.New("invalid Caddy service process ID")
	}
	if expectedStartTime == 0 {
		return errors.New("invalid Caddy service process start time")
	}
	if err := verifyCaddyProcessStartTime(pid, expectedStartTime); err != nil {
		return fmt.Errorf("verify Caddy process identity: %w", err)
	}
	sourceFD, err := openDirectoryNoSymlinks(source)
	if err != nil {
		return fmt.Errorf("open verified Caddy view source: %w", err)
	}
	defer unix.Close(sourceFD)

	var sourceStat unix.Stat_t
	if err := unix.Fstat(sourceFD, &sourceStat); err != nil {
		return fmt.Errorf("inspect Caddy view source: %w", err)
	}
	if sourceStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("Caddy view source is not a directory")
	}

	treeFD, err := unix.OpenTree(sourceFD, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return fmt.Errorf("clone Caddy view source mount (kernel needs open_tree support): %w", err)
	}
	defer unix.Close(treeFD)

	var treeStat unix.Stat_t
	if err := unix.Fstat(treeFD, &treeStat); err != nil {
		return fmt.Errorf("inspect cloned Caddy view source: %w", err)
	}
	if treeStat.Dev != sourceStat.Dev || treeStat.Ino != sourceStat.Ino {
		return errors.New("cloned Caddy view source identity changed")
	}

	procDirFD, err := unix.Open("/proc/"+strconv.Itoa(pid), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open Caddy process directory: %w", err)
	}
	defer unix.Close(procDirFD)

	namespaceFD, err := unix.Openat(procDirFD, "ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open Caddy mount namespace: %w", err)
	}
	defer unix.Close(namespaceFD)
	if err := verifyCaddyProcessStartTime(pid, expectedStartTime); err != nil {
		return fmt.Errorf("Caddy process changed before namespace entry: %w", err)
	}

	originalNamespaceFD, err := unix.Open("/proc/self/ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open broker mount namespace for restoration: %w", err)
	}
	defer unix.Close(originalNamespaceFD)

	runtime.LockOSThread()
	defer func() {
		if restoreErr := unix.Setns(originalNamespaceFD, unix.CLONE_NEWNS); restoreErr != nil && resultErr == nil {
			resultErr = fmt.Errorf("restore broker mount namespace: %w", restoreErr)
		}
		runtime.UnlockOSThread()
	}()
	// Go's runtime threads share CLONE_FS state. Linux rejects joining a
	// different mount namespace while filesystem state is shared, reporting
	// EINVAL. Detach this locked OS thread's fs_struct before setns; all path
	// operations below are absolute, and the thread is restored before reuse.
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("isolate broker filesystem state before entering Caddy mount namespace: %w", err)
	}
	if err := unix.Setns(namespaceFD, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("enter Caddy mount namespace: %w", err)
	}
	if err := verifyCaddyProcessStartTime(pid, expectedStartTime); err != nil {
		return fmt.Errorf("Caddy process changed during namespace entry: %w", err)
	}

	processTarget := "root" + target
	targetFD, err := unix.Openat(procDirFD, processTarget, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open isolated Caddy view target in service namespace: %w", err)
	}
	defer unix.Close(targetFD)
	var targetStat unix.Stat_t
	if err := unix.Fstat(targetFD, &targetStat); err != nil {
		return fmt.Errorf("inspect isolated Caddy view target: %w", err)
	}
	if targetStat.Mode&unix.S_IFMT != unix.S_IFDIR || targetStat.Uid != 0 {
		return errors.New("isolated Caddy view target is not a root-owned directory")
	}

	attrs := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY | unix.MOUNT_ATTR_NOSYMFOLLOW}
	if err := unix.MountSetattr(treeFD, "", unix.AT_EMPTY_PATH, attrs); err != nil {
		return fmt.Errorf("set read-only no-symlink policy on Caddy view (kernel needs mount_setattr support): %w", err)
	}
	if err := verifyCaddyProcessStartTime(pid, expectedStartTime); err != nil {
		return fmt.Errorf("Caddy process changed before view publication: %w", err)
	}
	if err := unix.MoveMount(treeFD, "", targetFD, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return fmt.Errorf("attach Caddy view in service namespace: %w", err)
	}

	verifiedFD, err := unix.Openat(procDirFD, processTarget, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("reopen attached Caddy view: %w", err)
	}
	defer unix.Close(verifiedFD)
	var verifiedStat unix.Stat_t
	if err := unix.Fstat(verifiedFD, &verifiedStat); err != nil {
		return fmt.Errorf("verify attached Caddy view: %w", err)
	}
	if verifiedStat.Dev != sourceStat.Dev || verifiedStat.Ino != sourceStat.Ino {
		return errors.New("attached Caddy view does not match the verified source inode")
	}
	if err := verifyCaddyProcessStartTime(pid, expectedStartTime); err != nil {
		return fmt.Errorf("Caddy process changed while publishing its view: %w", err)
	}
	return nil
}

func verifyCaddyProcessStartTime(pid int, expected uint64) error {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return err
	}
	actual, err := parseCaddyProcessStartTime(string(data))
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("process %d start time changed (expected %d, found %d)", pid, expected, actual)
	}
	return nil
}

func parseCaddyProcessStartTime(stat string) (uint64, error) {
	closeParen := strings.LastIndex(stat, ") ")
	if closeParen < 0 {
		return 0, errors.New("malformed /proc process stat record")
	}
	fields := strings.Fields(stat[closeParen+2:])
	// /proc/[pid]/stat starts at field 3 after the parenthesized comm value;
	// starttime is field 22, the twentieth field in this suffix.
	if len(fields) < 20 {
		return 0, errors.New("incomplete /proc process stat record")
	}
	startTime, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || startTime == 0 {
		return 0, errors.New("invalid process start time in /proc stat record")
	}
	return startTime, nil
}

func validateCaddyViewPaths(source, target string) error {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source || source == "/" {
		return errors.New("Caddy view source must be a canonical absolute directory")
	}
	if !filepath.IsAbs(target) || filepath.Clean(target) != target ||
		!strings.HasPrefix(target, "/var/www/.stepanel-caddy-views/") {
		return errors.New("Caddy view target is outside the managed view directory")
	}
	viewName := strings.TrimPrefix(target, "/var/www/.stepanel-caddy-views/")
	if viewName == "" || strings.Contains(viewName, "/") || !validCaddyViewName(viewName) {
		return errors.New("Caddy view target has an invalid site name")
	}
	return nil
}

func openDirectoryNoSymlinks(path string) (int, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, component := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if component == "" || component == "." || component == ".." {
			unix.Close(fd)
			return -1, errors.New("source path has an unsafe component")
		}
		next, openErr := unix.Openat(fd, component, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		unix.Close(fd)
		if openErr != nil {
			return -1, openErr
		}
		fd = next
	}
	return fd, nil
}

func validCaddyViewName(name string) bool {
	if len(name) == 0 || len(name) > 32 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}
