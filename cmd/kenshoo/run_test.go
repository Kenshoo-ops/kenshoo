package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

const wiringConfig = `
source:
  type: pg_dump
  storage:
    type: s3
    bucket: backups
    region: af-casablanca-1
    prefix: my-app/
target:
  engine: postgres
  version: "16"
checks:
  - name: users-not-empty
    sql: "SELECT count(*) FROM users"
    expect: "> 0"
`

func writeWiringConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(wiringConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func memFactory(m *storage.MemStore) storeFactory {
	return func(context.Context, config.Storage) (storage.Store, error) { return m, nil }
}

// blockingStore finds the backup normally but never finishes a download on its own.
type blockingStore struct{ *storage.MemStore }

func (b blockingStore) Download(ctx context.Context, _ string, _ io.Writer) error {
	<-ctx.Done()
	return ctx.Err()
}

// These runs use the real restorer and a real in-memory bucket, so they reach the code paths the
// fake restorer skips: listing and downloading the backup, and checking the archive.
func TestRunWithTheRealRestorer(t *testing.T) {
	withBackup := func() *storage.MemStore {
		m := storage.NewMemStore()
		m.Put("my-app/backup.dump", []byte("fake dump"), time.Now())
		return m
	}
	for _, tt := range []struct {
		name    string
		factory func() storeFactory
		cfg     string
		code    int
		stdout  string
		stderr  string
	}{
		{
			// A file that is not a pg_dump archive is a bad backup.
			name:    "not a pg_dump archive",
			factory: func() storeFactory { return memFactory(withBackup()) },
			code:    5, stdout: "fetched backup backup.dump", stderr: "missing PGDMP header",
		},
		{
			name:    "empty bucket",
			factory: func() storeFactory { return memFactory(storage.NewMemStore()) },
			code:    4, stderr: "no backup found",
		},
		{
			name: "the store cannot be reached",
			factory: func() storeFactory {
				return func(context.Context, config.Storage) (storage.Store, error) { return nil, errors.New("boom") }
			},
			code: 1, stderr: "boom",
		},
		{
			name: "the download fails",
			factory: func() storeFactory {
				m := withBackup()
				m.DownloadErr = errors.New("connection reset")
				return memFactory(m)
			},
			code: 1, stderr: "connection reset",
		},
		{
			// The configured timeout stops a download that never ends.
			name: "the download times out",
			factory: func() storeFactory {
				return func(context.Context, config.Storage) (storage.Store, error) { return blockingStore{withBackup()}, nil }
			},
			cfg:  strings.Replace(wiringConfig, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1),
			code: 1, stderr: "timed out after 50ms",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			if cfg == "" {
				cfg = wiringConfig
			}
			path := filepath.Join(t.TempDir(), "kenshoo.yaml")
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			// The parent deadline is only a safety net so a broken timeout fails fast
			// instead of hanging the test run.
			parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			var out, errOut bytes.Buffer
			start := time.Now()
			code := runWith(parent, []string{"--config", path}, &out, &errOut, testDeps(tt.factory()))

			if code != tt.code {
				t.Fatalf("exit code = %d, want %d (stderr: %s)", code, tt.code, errOut.String())
			}
			contains(t, "stdout", out.String(), tt.stdout)
			contains(t, "stderr", errOut.String(), tt.stderr)
			if took := time.Since(start); took > time.Second {
				t.Errorf("took %s: the run should end long before the safety net", took)
			}
		})
	}
}
