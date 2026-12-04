//go:build unix

package restorer

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// lockingStore makes the temp dir read-only once the download is done, so Fetch cannot remove
// the partial file afterwards.
type lockingStore struct {
	*storage.MemStore
	dir string
}

func (s lockingStore) Download(ctx context.Context, key string, dst io.Writer) error {
	err := s.MemStore.Download(ctx, key, dst)
	if chErr := os.Chmod(s.dir, 0o500); chErr != nil {
		return chErr
	}
	return err
}

// lockableTmpDir points TMPDIR at a new dir and gives write access back when the test ends.
func lockableTmpDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	return dir
}

// leftover returns the one partial download Fetch left behind in dir.
func leftover(t *testing.T, dir string) string {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(dir, "kenshoo-*.dump"))
	if len(left) != 1 {
		t.Fatalf("partial downloads in TMPDIR: %v, want exactly one", left)
	}
	return left[0]
}

// checkCleanupError asserts that err keeps its cause and also reports the failed removal and
// where the partial file is.
func checkCleanupError(t *testing.T, err error, path string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error %q does not report the failed removal", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name the leftover file %s", err, path)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("error %q is not one line", err)
	}
}

func TestPgDumpFetchReportsAFailedCleanupAfterADownloadError(t *testing.T) {
	dir := lockableTmpDir(t)
	errReset := errors.New("connection reset")
	store := storage.NewMemStore()
	store.Put("app/a.dump", []byte("data"), time.Now())
	store.DownloadErr = errReset

	_, err := pgDump{}.Fetch(context.Background(), lockingStore{store, dir}, listed(t, store, "app/"))

	checkCleanupError(t, err, leftover(t, dir))
	if !errors.Is(err, errReset) {
		t.Errorf("error %q lost the download failure", err)
	}
}

func TestPgDumpFetchReportsAFailedCleanupAfterASizeMismatch(t *testing.T) {
	dir := lockableTmpDir(t)
	store := storage.NewMemStore()
	store.Put("app/a.dump", []byte("12345"), time.Now())
	store.SetReportedSize("app/a.dump", 999)

	_, err := pgDump{}.Fetch(context.Background(), lockingStore{store, dir}, listed(t, store, "app/"))

	checkCleanupError(t, err, leftover(t, dir))
	if !strings.Contains(err.Error(), "expected 999") {
		t.Errorf("error %q lost the size mismatch", err)
	}
}

func TestPgDumpFetchDownloadErrorIsUnchangedWhenCleanupWorks(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	store := storage.NewMemStore()
	store.Put("app/a.dump", []byte("data"), time.Now())
	store.DownloadErr = errors.New("connection reset")

	_, err := pgDump{}.Fetch(context.Background(), store, listed(t, store, "app/"))

	if want := `download "app/a.dump": connection reset`; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}
