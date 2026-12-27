package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// platformCopySkip are container runtime mounts in a FROM scratch init container.
var platformCopySkip = map[string]bool{
	"proc": true, "sys": true, "dev": true, "etc": true, "var": true, "run": true, "tmp": true,
}

func runCopyPlatform(args []string) int {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		fmt.Fprintln(os.Stderr, "usage: poseidon-init copy-platform <dst>")
		return 2
	}
	if err := copyPlatformTree("/", args[0]); err != nil {
		fmt.Fprintf(os.Stderr, "poseidon-init copy-platform: %v\n", err)
		return 1
	}
	return 0
}

// runPause blocks until SIGTERM or SIGINT, letting scratch platform containers hold image layers without busybox.
func runPause() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	<-ctx.Done()
	return 0
}

// copyPlatformTree copies non-dotfile, non-runtime entries from srcRoot into dstRoot,
// preserving symlinks and modes.
func copyPlatformTree(srcRoot, dstRoot string) error {
	dstClean := filepath.Clean(dstRoot)
	if err := os.MkdirAll(dstClean, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(srcRoot)
	if err != nil {
		return err
	}
	buf := make([]byte, 32<<10)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || platformCopySkip[name] {
			continue
		}
		src := filepath.Join(srcRoot, name)
		if filepath.Clean(src) == dstClean {
			continue
		}
		if err := copyPlatformEntry(src, filepath.Join(dstClean, name), buf); err != nil {
			return err
		}
	}
	return nil
}

func copyPlatformEntry(src, dst string, buf []byte) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch mode := info.Mode(); {
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return os.Symlink(target, dst)
	case mode.IsDir():
		if err := os.MkdirAll(dst, mode.Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPlatformEntry(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), buf); err != nil {
				return err
			}
		}
		return nil
	case mode.IsRegular():
		return copyPlatformFile(src, dst, mode.Perm(), buf)
	default:
		return fmt.Errorf("unsupported file type at %s (%s)", src, mode)
	}
}

func copyPlatformFile(src, dst string, perm os.FileMode, buf []byte) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	// Remove any existing file or symlink first so a retry over read-only files succeeds.
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.CopyBuffer(out, in, buf); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(perm); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
