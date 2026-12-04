package restorer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

func TestPgDumpFetchDownloadsTheListedNewestBackup(t *testing.T) {
	store := storage.NewMemStore()
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	store.Put("app/2026-10-01.dump", []byte("old data"), base)
	store.Put("app/2026-10-02.dump", []byte("new data"), base.Add(24*time.Hour))

	a, err := pgDump{}.Fetch(context.Background(), store, listed(t, store, "app/"))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	defer a.Remove()

	if a.Name != "2026-10-02.dump" {
		t.Errorf("Name = %q, want 2026-10-02.dump", a.Name)
	}
	got, err := os.ReadFile(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new data" {
		t.Errorf("file content = %q, want %q", got, "new data")
	}
}

// listed returns the newest object under prefix, the way the caller of Fetch gets it.
func listed(t *testing.T, store storage.Store, prefix string) storage.Object {
	t.Helper()
	l, err := store.Recent(context.Background(), prefix, "", 1)
	if err != nil || l.Count == 0 {
		t.Fatalf("Recent(%q) = %+v, %v: the test needs a backup in the store", prefix, l, err)
	}
	return l.Newest[0]
}

// Fetch downloads the object it is given and never goes looking for a newer one: the caller
// judged that object, so that is the one that must be restored.
func TestPgDumpFetchDownloadsExactlyTheObjectItIsGiven(t *testing.T) {
	store := storage.NewMemStore()
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	store.Put("app/2026-10-01.dump", []byte("old data"), base)
	chosen := listed(t, store, "app/")
	store.Put("app/2026-10-02.dump", []byte("newer data"), base.Add(24*time.Hour)) // uploaded after the listing

	a, err := pgDump{}.Fetch(context.Background(), store, chosen)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	defer a.Remove()

	if a.Name != "2026-10-01.dump" {
		t.Errorf("Name = %q, want 2026-10-01.dump: the object that was handed over", a.Name)
	}
	got, err := os.ReadFile(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old data" {
		t.Errorf("file content = %q, want %q", got, "old data")
	}
}

// An object deleted between the listing and the download is an error, never a different file.
func TestPgDumpFetchOfAnObjectThatIsGoneIsAnError(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	store := storage.NewMemStore()
	store.Put("app/other.dump", []byte("other"), time.Now())
	gone := storage.Object{Key: "app/deleted.dump", Size: 5, LastModified: time.Now()}

	if a, err := (pgDump{}).Fetch(context.Background(), store, gone); err == nil {
		a.Remove()
		t.Fatal("expected an error for an object that is not in the store")
	}
	left, _ := filepath.Glob(filepath.Join(tmpDir, "kenshoo-*.dump"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

func TestPgDumpFetchDownloadErrorLeavesNoTempFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	store := storage.NewMemStore()
	store.Put("app/a.dump", []byte("data"), time.Now())
	store.DownloadErr = errors.New("connection reset")

	if _, err := (pgDump{}).Fetch(context.Background(), store, listed(t, store, "app/")); err == nil {
		t.Fatal("expected a download error")
	}
	left, _ := filepath.Glob(filepath.Join(tmpDir, "kenshoo-*.dump"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

func TestPgDumpFetchKeepsSizeAndUploadTime(t *testing.T) {
	store := storage.NewMemStore()
	uploaded := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	store.Put("app/b.dump", []byte("new data"), uploaded)

	a, err := pgDump{}.Fetch(context.Background(), store, listed(t, store, "app/"))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	defer a.Remove()

	if a.Size != int64(len("new data")) {
		t.Errorf("Size = %d, want %d", a.Size, len("new data"))
	}
	if !a.LastModified.Equal(uploaded) {
		t.Errorf("LastModified = %v, want %v", a.LastModified, uploaded)
	}
}

// The store's reported size is checked against what arrived, in both directions.
func TestPgDumpFetchDetectsASizeMismatch(t *testing.T) {
	for name, reported := range map[string]int64{
		"truncated: fewer bytes than reported": 999,
		"oversized: more bytes than reported":  2,
	} {
		t.Run(name, func(t *testing.T) {
			store := storage.NewMemStore()
			store.Put("app/a.dump", []byte("12345"), time.Now())
			store.SetReportedSize("app/a.dump", reported)

			a, err := pgDump{}.Fetch(context.Background(), store, listed(t, store, "app/"))
			if err == nil {
				a.Remove()
				t.Fatal("expected an error when the size does not match")
			}
		})
	}
}

func TestArtifactRemove(t *testing.T) {
	if err := (Artifact{}).Remove(); err != nil {
		t.Errorf("Remove on an empty artifact: %v", err)
	}
	f, err := os.CreateTemp(t.TempDir(), "kenshoo-*.dump")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := (Artifact{Path: f.Name()}).Remove(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(f.Name()); !os.IsNotExist(err) {
		t.Errorf("file still exists after Remove (stat error: %v)", err)
	}
}
