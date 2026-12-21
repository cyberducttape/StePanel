package rootbroker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cyberducttape/StePanel/internal/sitelayout"
	"golang.org/x/sys/unix"
)

const accountHomeRemoveBatch = 128

// RemoveAccountHome removes one previously journaled account home without
// traversing a symlink or mount point. homeRoot is opened as a directory and
// every descendant directory is opened with RESOLVE_NO_XDEV. If a mount is
// added after a directory was opened, descriptor-relative operations stay on
// the original tree and rmdir fails while the mount covers that entry.
//
// A missing home is an idempotent success. Every present home must match the
// deletion journal's UID, device and inode before removal begins.
func RemoveAccountHome(homeRoot, user string, uid, gid uint32, device, inode uint64) error {
	if err := sitelayout.ValidUnixUser(user); err != nil {
		return fmt.Errorf("invalid account home owner: %w", err)
	}
	if !filepath.IsAbs(homeRoot) || filepath.Clean(homeRoot) != homeRoot || homeRoot == "/" {
		return errors.New("account home root must be a clean absolute non-root path")
	}
	rootFD, err := unix.Open(homeRoot, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open account home root: %w", err)
	}
	defer unix.Close(rootFD)

	var initial unix.Stat_t
	if err := unix.Fstatat(rootFD, user, &initial, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return fmt.Errorf("inspect account home: %w", err)
	}
	if initial.Mode&unix.S_IFMT != unix.S_IFDIR || initial.Uid != uid || initial.Gid != gid ||
		uint64(initial.Dev) != device || initial.Ino != inode {
		return errors.New("account home does not match its deletion identity snapshot")
	}

	homeFD, err := openAccountDirectory(rootFD, user)
	if err != nil {
		return fmt.Errorf("open account home without crossing a mount: %w", err)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(homeFD, &opened); err != nil {
		unix.Close(homeFD)
		return fmt.Errorf("inspect opened account home: %w", err)
	}
	if !sameAccountDirectory(&initial, &opened) {
		unix.Close(homeFD)
		return errors.New("account home changed while it was opened")
	}
	if err := removeAccountDirectoryContents(homeFD, &opened); err != nil {
		return err
	}

	var current unix.Stat_t
	if err := unix.Fstatat(rootFD, user, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("recheck account home before removal: %w", err)
	}
	if !sameAccountDirectory(&initial, &current) {
		return errors.New("account home changed before final removal")
	}
	if err := unix.Unlinkat(rootFD, user, unix.AT_REMOVEDIR); err != nil {
		return fmt.Errorf("remove account home directory: %w", err)
	}
	return nil
}

func openAccountDirectory(parentFD int, name string) (int, error) {
	return unix.Openat2(parentFD, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
}

func sameAccountDirectory(left, right *unix.Stat_t) bool {
	return left.Mode&unix.S_IFMT == unix.S_IFDIR && right.Mode&unix.S_IFMT == unix.S_IFDIR &&
		left.Dev == right.Dev && left.Ino == right.Ino && left.Uid == right.Uid
}

// accountHomeFrame is one directory on the path from the account home to the
// directory being emptied: its name in its parent and the identity observed
// when it was opened.
type accountHomeFrame struct {
	name     string
	identity unix.Stat_t
}

// removeAccountDirectoryContents empties the directory open as homeFD, whose
// identity is home, and closes homeFD. It walks the tree iteratively and holds
// at most two directory descriptors at once, so a tenant cannot make their home
// undeletable by nesting directories deeper than the descriptor limit. Moving
// back up reopens ".." and requires it to be the recorded parent, so a
// directory renamed elsewhere during removal fails closed instead of
// redirecting the walk.
func removeAccountDirectoryContents(homeFD int, home *unix.Stat_t) error {
	current := homeFD
	defer func() {
		if current >= 0 {
			unix.Close(current)
		}
	}()
	var path []accountHomeFrame
	for {
		child, err := emptyAccountDirectoryUntilSubdirectory(current)
		if err != nil {
			return err
		}
		if child != nil {
			childFD, err := openAccountDirectory(current, child.name)
			if err != nil {
				return fmt.Errorf("open account home directory %q without crossing a mount: %w", child.name, err)
			}
			var opened unix.Stat_t
			if err := unix.Fstat(childFD, &opened); err != nil {
				unix.Close(childFD)
				return fmt.Errorf("inspect account home directory %q: %w", child.name, err)
			}
			if !sameAccountDirectory(&child.identity, &opened) {
				unix.Close(childFD)
				return fmt.Errorf("account home directory %q changed while it was opened", child.name)
			}
			unix.Close(current)
			current = childFD
			path = append(path, *child)
			continue
		}
		if len(path) == 0 {
			return nil
		}
		done := path[len(path)-1]
		path = path[:len(path)-1]
		expectedParent := home
		if len(path) > 0 {
			expectedParent = &path[len(path)-1].identity
		}
		parentFD, err := unix.Openat2(current, "..", &unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
		})
		if err != nil {
			return fmt.Errorf("reopen parent of account home directory %q: %w", done.name, err)
		}
		unix.Close(current)
		current = parentFD
		var parent unix.Stat_t
		if err := unix.Fstat(current, &parent); err != nil {
			return fmt.Errorf("inspect parent of account home directory %q: %w", done.name, err)
		}
		if !sameAccountDirectory(expectedParent, &parent) {
			return fmt.Errorf("account home directory %q moved during removal", done.name)
		}
		var entry unix.Stat_t
		if err := unix.Fstatat(current, done.name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("recheck account home directory %q: %w", done.name, err)
		}
		if !sameAccountDirectory(&done.identity, &entry) {
			return fmt.Errorf("account home directory %q changed before removal", done.name)
		}
		if err := unix.Unlinkat(current, done.name, unix.AT_REMOVEDIR); err != nil {
			return fmt.Errorf("remove account home directory %q: %w", done.name, err)
		}
	}
}

// emptyAccountDirectoryUntilSubdirectory unlinks the non-directory entries of
// the directory open as fd and returns the first subdirectory it meets, or nil
// once the directory is empty. fd stays open. The listing starts from the
// beginning on every call, so entries removed earlier are not seen again.
func emptyAccountDirectoryUntilSubdirectory(fd int) (*accountHomeFrame, error) {
	listFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open account home directory listing: %w", err)
	}
	directory := os.NewFile(uintptr(listFD), "account-home")
	if directory == nil {
		unix.Close(listFD)
		return nil, errors.New("open account home directory stream")
	}
	defer directory.Close()
	for {
		names, readErr := directory.Readdirnames(accountHomeRemoveBatch)
		for _, name := range names {
			if name == "." || name == ".." || filepath.Base(name) != name || name == "" {
				return nil, errors.New("account home contains an invalid directory entry")
			}
			var entry unix.Stat_t
			if err := unix.Fstatat(fd, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return nil, fmt.Errorf("inspect account home entry %q: %w", name, err)
			}
			if entry.Mode&unix.S_IFMT == unix.S_IFDIR {
				return &accountHomeFrame{name: name, identity: entry}, nil
			}
			if err := unix.Unlinkat(fd, name, 0); err != nil {
				return nil, fmt.Errorf("remove account home entry %q: %w", name, err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil, nil
		}
		if readErr != nil {
			return nil, fmt.Errorf("read account home directory: %w", readErr)
		}
		if len(names) == 0 {
			return nil, nil
		}
	}
}
