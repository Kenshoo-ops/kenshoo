package restorer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"

	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

func init() {
	Register("pg_dump", func() Restorer { return pgDump{} })
}

// pgDump restores custom-format pg_dump files: Fetch downloads the one it is given, Restore runs pg_restore.
type pgDump struct{}

func (pgDump) Name() string { return "pg_dump" }

// Fetch downloads obj, the backup the caller chose, into a temporary file. The caller must
// remove the file with Artifact.Remove when it is done.
//
// Fetch never looks for a backup itself. The caller lists the bucket once, judges the newest
// object, and hands that same object over, so the file it judged is the file that gets restored
// even when a newer backup is uploaded while the run is going.
func (pgDump) Fetch(ctx context.Context, store storage.Store, obj storage.Object) (Artifact, error) {
	f, err := os.CreateTemp("", "kenshoo-*.dump")
	if err != nil {
		return Artifact{}, fmt.Errorf("create temp file: %w", err)
	}
	tmp := f.Name()

	// From here on, any failure must remove the temp file. If that fails too, a partial copy of
	// the backup stays on disk, so the error says so and where.
	discard := func(err error) (Artifact, error) {
		if rmErr := os.Remove(tmp); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return Artifact{}, fmt.Errorf("%w; could not remove the partial download: %w", err, rmErr)
		}
		return Artifact{}, err
	}
	fail := func(format string, args ...any) (Artifact, error) {
		f.Close()
		return discard(fmt.Errorf(format, args...))
	}

	if err := store.Download(ctx, obj.Key, &limitWriter{w: f, left: obj.Size}); err != nil {
		return fail("download %q: %w", obj.Key, err)
	}
	if err := f.Close(); err != nil {
		return discard(fmt.Errorf("close temp file: %w", err))
	}

	// A download that is shorter or longer than the stored size is a corrupted copy.
	info, err := os.Stat(tmp)
	if err != nil {
		return discard(fmt.Errorf("stat temp file: %w", err))
	}
	if info.Size() != obj.Size {
		return discard(fmt.Errorf("download %q: got %d bytes, expected %d", obj.Key, info.Size(), obj.Size))
	}

	return Artifact{Name: path.Base(obj.Key), Path: tmp, Size: obj.Size, LastModified: obj.LastModified}, nil
}

// Restore loads the artifact into the database t.DSN names with pg_restore. The error says whose
// fault a failure is: ErrRestoreFailed means the backup is bad, anything else means kenshoo
// could not run (pg_restore missing, deadline reached).
func (p pgDump) Restore(ctx context.Context, a Artifact, t Target) error {
	return p.restoreWith(ctx, execStream, execRunner, a, t)
}

// restoreWith is Restore with the command runners passed in, so a test can watch the phases
// without running pg_restore.
func (p pgDump) restoreWith(ctx context.Context, list listRunner, run commandRunner, a Artifact, t Target) error {
	t.phase(PhasePreflight)
	if err := p.preflight(ctx, list, a, t); err != nil {
		return err
	}
	t.phase(PhaseRestore)
	return p.restore(ctx, run, a, t)
}

// limitWriter refuses a write that would pass the size the store advertised for the object, so a
// store that sends more than it promised cannot fill the disk before the size check runs.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		return 0, fmt.Errorf("body is larger than the advertised size")
	}
	n, err := l.w.Write(p)
	l.left -= int64(n)
	return n, err
}
