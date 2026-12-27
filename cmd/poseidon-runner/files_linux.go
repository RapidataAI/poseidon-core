package main

import "golang.org/x/sys/unix"

// openat2 is a var so a test can take openNoFollow's fallback.
var openat2 = func(dirfd int, name string, flags int, mode uint32) (int, error) {
	return unix.Openat2(dirfd, name, &unix.OpenHow{
		Flags:   uint64(flags),
		Mode:    uint64(mode),
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
}
