//go:build !linux

package main

import "golang.org/x/sys/unix"

var openat2 = func(int, string, int, uint32) (int, error) { return -1, unix.ENOSYS }
