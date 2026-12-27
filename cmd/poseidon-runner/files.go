package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// openMirror opens a run's log mirror on the session volume, which the agent writes too: a symlink
// in any component of path, or anything but a regular file at its end, is refused.
func openMirror(path string) (*os.File, error) {
	if path == "" {
		return nil, errors.New("no log path")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("log path %q is not a clean absolute path", path)
	}
	dir, err := mkdirAllNoFollow(filepath.Dir(path), 0o775)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	// O_NONBLOCK: opening a FIFO for writing would otherwise wait for a reader.
	fd, err := openNoFollow(dir, filepath.Base(path), unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_NONBLOCK, 0o664)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// mkdirAllNoFollow creates dir like os.MkdirAll, walking down from / one component at a time, and
// returns a descriptor of it.
func mkdirAllNoFollow(dir string, perm uint32) (int, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for name := range strings.SplitSeq(dir, "/") {
		if name == "" {
			continue
		}
		if err := unix.Mkdirat(fd, name, perm); err != nil && !errors.Is(err, unix.EEXIST) {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("mkdir %s in %s: %w", name, dir, err)
		}
		// O_PATH: gVisor has no openat2 and follows a symlink opened O_RDONLY|O_DIRECTORY|O_NOFOLLOW.
		next, err := openNoFollow(fd, name, unix.O_PATH|unix.O_DIRECTORY, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("open %s in %s: %w", name, dir, err)
		}
		fd = next
	}
	return fd, nil
}

// openNoFollow opens name, one path component, under dirfd and fails on a symlink there. Without
// openat2, O_NOFOLLOW gives the same guarantee for a single component.
func openNoFollow(dirfd int, name string, flags int, mode uint32) (int, error) {
	flags |= unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := openat2(dirfd, name, flags, mode)
	if errors.Is(err, unix.ENOSYS) {
		return unix.Openat(dirfd, name, flags, mode)
	}
	return fd, err
}

// writeExclusive creates path and writes data to it; a file or symlink already at path fails it.
func writeExclusive(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}
