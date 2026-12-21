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
	if err := removeAccountDirectoryContents(homeFD); err != nil {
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

func removeAccountDirectoryContents(fd int) error {
	directory := os.NewFile(uintptr(fd), "account-home")
	if directory == nil {
		unix.Close(fd)
		return errors.New("open account home directory stream")
	}
	defer directory.Close()
	parentFD := int(directory.Fd())

	for {
		names, readErr := directory.Readdirnames(accountHomeRemoveBatch)
		for _, name := range names {
			if name == "." || name == ".." || filepath.Base(name) != name || name == "" {
				return errors.New("account home contains an invalid directory entry")
			}
			var entry unix.Stat_t
			if err := unix.Fstatat(parentFD, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return fmt.Errorf("inspect account home entry %q: %w", name, err)
			}
			if entry.Mode&unix.S_IFMT == unix.S_IFDIR {
				childFD, err := openAccountDirectory(parentFD, name)
				if err != nil {
					return fmt.Errorf("open account home directory %q without crossing a mount: %w", name, err)
				}
				var opened unix.Stat_t
				if err := unix.Fstat(childFD, &opened); err != nil {
					unix.Close(childFD)
					return fmt.Errorf("inspect account home directory %q: %w", name, err)
				}
				if !sameAccountDirectory(&entry, &opened) {
					unix.Close(childFD)
					return fmt.Errorf("account home directory %q changed while it was opened", name)
				}
				if err := removeAccountDirectoryContents(childFD); err != nil {
					return err
				}
				var current unix.Stat_t
				if err := unix.Fstatat(parentFD, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
					return fmt.Errorf("recheck account home directory %q: %w", name, err)
				}
				if !sameAccountDirectory(&entry, &current) {
					return fmt.Errorf("account home directory %q changed before removal", name)
				}
				if err := unix.Unlinkat(parentFD, name, unix.AT_REMOVEDIR); err != nil {
					return fmt.Errorf("remove account home directory %q: %w", name, err)
				}
				continue
			}
			if err := unix.Unlinkat(parentFD, name, 0); err != nil {
				return fmt.Errorf("remove account home entry %q: %w", name, err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("read account home directory: %w", readErr)
		}
		if len(names) == 0 {
			return nil
		}
	}
}
