package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// dumpWithExtension dumps a database that has the extension installed by a superuser.
func dumpWithExtension(t *testing.T, ctx context.Context, adminDSN, extension string) []byte {
	t.Helper()
	src, err := pgdb.Provision(ctx, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Drop(context.Background()) })

	// The table belongs to the database's own role, so pg_dump (run as that role) can read it.
	conn, err := pgx.Connect(ctx, src.DSN())
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, "CREATE TABLE users (id int); INSERT INTO users VALUES (1)")
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The extension is installed by the server's admin: a superuser, as in a real source database.
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + src.Name()
	admin, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = admin.Exec(ctx, "CREATE EXTENSION "+extension)
	_ = admin.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "src.dump")
	if out, err := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--file="+path, src.DSN()).CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A dump that needs an extension only a superuser can create is not a bad backup: kenshoo's
// restore role cannot create it, so kenshoo cannot judge. It must exit 1 with the reason, not 5.
func TestEndToEndExtensionThatNeedsASuperuserIsAnEnvironmentProblem(t *testing.T) {
	adminDSN := requireE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	major := serverMajorOf(t, ctx, adminDSN)
	requireDumpToolMatches(t, ctx, major)
	dump := dumpWithExtension(t, ctx, adminDSN, "adminpack") // contrib, not trusted

	store := storage.NewMemStore()
	store.Put("my-app/backup.dump", dump, time.Now())
	cfg := strings.Replace(wiringConfig, `version: "16"`, fmt.Sprintf(`version: "%d"`, major), 1)
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	d := deps{
		newStore:    memFactory(store),
		newRestorer: restorer.New,
		provision:   provisionPostgres,
		getenv: func(k string) string {
			if k == adminDSNEnv {
				return adminDSN
			}
			return ""
		},
	}
	var out, errOut bytes.Buffer
	code := runWith(ctx, []string{"--config", path}, &out, &errOut, d)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out.String(), errOut.String())
	}
	contains(t, "stderr", errOut.String(), "(extension_needs_superuser)", `"adminpack"`)
}
