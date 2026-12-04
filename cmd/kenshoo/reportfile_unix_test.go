//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReportFileIsPrivate(t *testing.T) {
	h := reportHarness(t)
	path := filepath.Join(t.TempDir(), "report.json")
	h.args = []string{"--report", path}
	h.run(context.Background(), t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&^0o600 != 0 {
		t.Errorf("mode = %v, want no group or other permissions (0600)", info.Mode().Perm())
	}
}

// O_CREATE's mode applies only to a new file: a replaced file must be made private too.
func TestReportFileReplacedIsMadePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil { // set explicitly: the umask may have narrowed it
		t.Fatal(err)
	}
	h := reportHarness(t)
	h.args = []string{"--report", path}
	h.run(context.Background(), t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if b, _ := os.ReadFile(path); string(b) == "old" {
		t.Error("the report was not written over the old file")
	}
}

func TestReportFileRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "precious")
	if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "report.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	h := reportHarness(t)
	h.args = []string{"--report", link}
	code, _, stderr := h.run(context.Background(), t)

	if code != 0 {
		t.Errorf("exit code = %d, want 0: a refused report must not change the verdict", code)
	}
	contains(t, "stderr", stderr, "warning: could not write the report", "symbolic link")
	if b, _ := os.ReadFile(target); string(b) != "precious" {
		t.Errorf("the link's target was overwritten: %q", b)
	}
}

func TestReportFileRefusesWhatIsNotAFile(t *testing.T) {
	t.Run("a device", func(t *testing.T) {
		h := reportHarness(t)
		h.args = []string{"--report", "/dev/null"}
		code, _, stderr := h.run(context.Background(), t)
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		contains(t, "stderr", stderr, "not a regular file")
	})

	t.Run("a named pipe without a reader does not hang", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "pipe")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skipf("cannot make a named pipe here: %v", err)
		}
		done := make(chan string, 1)
		go func() {
			h := reportHarness(t)
			h.args = []string{"--report", fifo}
			_, _, stderr := h.run(context.Background(), t)
			done <- stderr
		}()
		select {
		case stderr := <-done:
			contains(t, "stderr", stderr, "warning: could not write the report")
		case <-time.After(3 * time.Second):
			t.Fatal("the run hung opening a named pipe")
		}
	})
}
