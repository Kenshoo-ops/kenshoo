// Package storage defines how kenshoo reads backups from object storage.
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNoBackup means the store holds no backup under the requested prefix.
var ErrNoBackup = errors.New("no backup found")

// Object describes one stored backup file.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// Store reads backups. The S3-compatible implementation comes later.
type Store interface {
	// Latest returns the newest object under prefix whose key ends with suffix (any key if
	// suffix is empty), or ErrNoBackup. The suffix filters before the newest is chosen, so a
	// newer checksum file next to the dump cannot win.
	Latest(ctx context.Context, prefix, suffix string) (Object, error)
	// Recent summarizes the listing under prefix, with the same suffix rule as Latest: how many
	// objects match, and the n newest of them, newest first. An empty listing is not an error
	// (Count is 0), so a caller can tell "nothing there" from "could not list". It reads
	// metadata only and never downloads.
	Recent(ctx context.Context, prefix, suffix string, n int) (Listing, error)
	// Download streams the object with the given key into dst.
	Download(ctx context.Context, key string, dst io.Writer) error
}

// Writer puts one object into a store. It is not part of Store on purpose: the backup store is
// read-only by design, and a type that can only read cannot be handed to code that writes.
type Writer interface {
	// PutObject stores data under key, replacing any object that already has the key.
	PutObject(ctx context.Context, key string, data []byte) error
}

// ResultsStore is what the results location needs: it takes the reports a run writes and reads
// them back for history.
type ResultsStore interface {
	Store
	Writer
}
