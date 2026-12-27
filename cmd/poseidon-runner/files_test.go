package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenMirrorRefusesNonRegular(t *testing.T) {
	const planted = "not the runner's"
	cases := []struct {
		name  string
		plant func(t *testing.T, logPath, outside string)
		ok    bool
	}{
		{name: "regular file", ok: true, plant: func(t *testing.T, logPath, _ string) {
			mustMkdir(t, filepath.Dir(logPath))
			mustWrite(t, logPath, "stale output")
		}},
		{name: "symlink as the file", plant: func(t *testing.T, logPath, outside string) {
			mustMkdir(t, filepath.Dir(logPath))
			mustWrite(t, filepath.Join(outside, "target"), planted)
			mustSymlink(t, filepath.Join(outside, "target"), logPath)
		}},
		{name: "symlinked parent directory", plant: func(t *testing.T, logPath, outside string) {
			runs := filepath.Dir(filepath.Dir(logPath))
			mustMkdir(t, filepath.Dir(runs))
			mustSymlink(t, outside, runs)
		}},
		{name: "fifo", plant: func(t *testing.T, logPath, _ string) {
			mustMkdir(t, filepath.Dir(logPath))
			if err := syscall.Mkfifo(logPath, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "fifo with a reader", plant: func(t *testing.T, logPath, _ string) {
			mustMkdir(t, filepath.Dir(logPath))
			if err := syscall.Mkfifo(logPath, 0o600); err != nil {
				t.Fatal(err)
			}
			fd, err := unix.Open(logPath, unix.O_RDONLY|unix.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = unix.Close(fd) })
		}},
	}
	for _, fallback := range []bool{false, true} {
		for _, tc := range cases {
			name := tc.name
			if fallback {
				name += " without openat2"
			}
			t.Run(name, func(t *testing.T) {
				if fallback {
					orig := openat2
					openat2 = func(int, string, int, uint32) (int, error) { return -1, unix.ENOSYS }
					t.Cleanup(func() { openat2 = orig })
				}
				base, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				outside := filepath.Join(base, "outside")
				mustMkdir(t, outside)
				logPath := filepath.Join(base, "data", "runs", "41", "out.log")
				tc.plant(t, logPath, outside)

				f, err := openMirror(logPath)
				if !tc.ok {
					if err == nil {
						_ = f.Close()
						t.Fatal("openMirror must refuse it")
					}
					entries, _ := os.ReadDir(outside)
					for _, e := range entries {
						if b, _ := os.ReadFile(filepath.Join(outside, e.Name())); e.IsDir() || string(b) != planted {
							t.Fatalf("the runner wrote outside the mirror path: %s", e.Name())
						}
					}
					return
				}
				if err != nil {
					t.Fatalf("openMirror: %v", err)
				}
				_, _ = f.WriteString("fresh")
				_ = f.Close()
				if b, _ := os.ReadFile(logPath); string(b) != "fresh" {
					t.Fatalf("mirror = %q, want the old content truncated", b)
				}
			})
		}
	}
}

// TestStagingRefusesAnExistingFile: anything already at a staging path refuses the run untouched.
func TestStagingRefusesAnExistingFile(t *testing.T) {
	const kubeconfig = "apiVersion: v1\nkind: Config\n"
	cases := []struct {
		name    string
		file    string
		symlink bool
		env     map[string]string
	}{
		{name: "script", file: "run-41.sh"},
		{name: "script as a symlink", file: "run-41.sh", symlink: true},
		{name: "kubeconfig", file: "kubeconfig-41.yaml", env: map[string]string{kubeconfigEnvKey: kubeconfig}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/usr/bin/env bash\nset -euo pipefail\necho executed-marker\n"
			claim := claimFor(t, script, nil)
			claim.Env = tc.env
			g := newFakeGateway(t, claim)
			r := runnerFor(t, g)
			mustMkdir(t, r.execDir)
			planted := filepath.Join(r.execDir, tc.file)
			if tc.symlink {
				target := filepath.Join(t.TempDir(), "target")
				mustWrite(t, target, "planted")
				mustSymlink(t, target, planted)
				planted = target
			} else {
				mustWrite(t, planted, "planted")
			}

			r.execute(context.Background(), claim)

			log, exit, _ := g.result()
			if exit != 127 || strings.Contains(log, "executed-marker") {
				t.Fatalf("exit %d, log %q: a pre-existing staging file must refuse the run", exit, log)
			}
			if b, _ := os.ReadFile(planted); string(b) != "planted" {
				t.Fatalf("the pre-existing file was rewritten: %q", b)
			}
		})
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
