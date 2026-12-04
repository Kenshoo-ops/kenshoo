// Package restorer turns one kind of backup into a running database.
package restorer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

var (
	// ErrRestoreFailed means the backup itself could not be restored. A restorer returns it
	// (wrapped) only when the backup is the problem, so it can be told apart from a failure
	// of kenshoo itself, such as a network or permission error.
	ErrRestoreFailed = errors.New("restore failed")

	// ErrNotImplemented marks a restorer that exists but has no logic yet.
	ErrNotImplemented = errors.New("not implemented")
)

// Artifact is a backup that has been downloaded and is ready to restore.
type Artifact struct {
	Name string
	Path string
	// Size and LastModified come from the object store's listing. For S3 the time is when the
	// object was uploaded, not when the dump was taken.
	Size         int64
	LastModified time.Time
}

// Remove deletes the downloaded file. It is safe to call on an empty Artifact.
func (a Artifact) Remove() error {
	if a.Path == "" {
		return nil
	}
	return os.Remove(a.Path)
}

// Target is the empty database to restore into.
type Target struct {
	DSN string
	// ServerMajor is the PostgreSQL major version of the throwaway server. 0 means unknown.
	ServerMajor int
	// Extensions answers the preflight's questions about extensions on the throwaway server.
	// Nil skips the extension check.
	Extensions ExtensionProber
	// Debug adds pg_restore's raw output to a failed-restore error. Off by default: the
	// output can quote rows from the backup.
	Debug bool
	// Phase, when set, is called as a restore moves from one phase to the next: with
	// PhasePreflight when it starts, then with PhaseRestore once the preflight passed and
	// pg_restore is about to run. It lets the caller time the two apart. Nil is fine.
	Phase func(name string)
}

// The phases a Restore reports through Target.Phase. Their names are the report's step names.
const (
	PhasePreflight = "preflight"
	PhaseRestore   = "restore"
)

// phase reports a phase change if the caller asked to hear about it.
func (t Target) phase(name string) {
	if t.Phase != nil {
		t.Phase(name)
	}
}

// ExtensionProber asks the throwaway server about one extension.
type ExtensionProber interface {
	// ExtensionStatus reports whether the extension is already installed in the target database,
	// whether the server can install it, and whether installing it needs a superuser (it is
	// available but not marked trusted).
	ExtensionStatus(ctx context.Context, name string) (installed, available, needsSuperuser bool, err error)
}

// Restorer is implemented once per backup type: pg_dump now, WAL-G and pgBackRest later.
type Restorer interface {
	// Name is a stable identifier such as "pg_dump".
	Name() string
	// Fetch downloads obj, the backup the caller chose from a listing. It downloads exactly that
	// object and never searches the store for a newer one: what was judged is what is restored.
	Fetch(ctx context.Context, store storage.Store, obj storage.Object) (Artifact, error)
	// Restore loads the artifact into the target database.
	Restore(ctx context.Context, a Artifact, t Target) error
}

var registry = map[string]func() Restorer{}

// Register makes a restorer available under its name. Call it from an init function.
func Register(name string, factory func() Restorer) {
	if _, dup := registry[name]; dup {
		panic("restorer: duplicate registration of " + name)
	}
	registry[name] = factory
}

// New returns the restorer registered under name.
func New(name string) (Restorer, error) {
	factory, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown restorer %q", name)
	}
	return factory(), nil
}
