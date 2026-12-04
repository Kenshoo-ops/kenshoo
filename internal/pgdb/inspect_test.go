package pgdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// roleDSN creates a login role with the given attributes (for example "CREATEDB") and returns a
// DSN that connects as it. The role is dropped when the test ends.
func roleDSN(t *testing.T, attrs string) string {
	t.Helper()
	ctx := context.Background()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "kenshoo_doctor_test_" + hex.EncodeToString(b)
	const password = "doctor-test-pw"

	admin, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(admin)
	if _, err := admin.Exec(ctx, "CREATE ROLE "+name+" LOGIN PASSWORD '"+password+"' "+attrs); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := connect(context.Background(), adminDSN(t))
		if err != nil {
			return
		}
		defer closeConn(c)
		_, _ = c.Exec(context.Background(), "DROP ROLE IF EXISTS "+name)
	})
	dsn, err := withRole(adminDSN(t), name, password)
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

// catalogShape lists the databases and roles on the server by name. A doctor run must leave it as
// it found it.
//
// `go test ./...` runs packages in parallel against one server, and the other packages' tests
// create and drop throwaway objects named like Provision's (namePrefix). Those come and go while
// a test here runs, so they are not part of the shape; counting them made this test fail now and
// then (17 roles before, 18 after, with nothing of ours in between). Every other object on the
// server is listed by name, so a write that Inspect should not make still shows.
func catalogShape(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	conn, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var shape string
	q := fmt.Sprintf(`SELECT coalesce(string_agg(kind || ':' || name, ', ' ORDER BY kind, name), '') FROM (
		SELECT 'db' AS kind, datname::text AS name FROM pg_database
		UNION ALL SELECT 'role', rolname::text FROM pg_roles) s
		WHERE left(name, %d) <> '%s'`, len(namePrefix), namePrefix)
	if err := conn.QueryRow(ctx, q).Scan(&shape); err != nil {
		t.Fatal(err)
	}
	return shape
}

// The shape must list what Inspect could wrongly create (a role of any ordinary name) and leave
// out Provision-style names, which other packages' tests create and drop at any moment. Without
// this, a filter written the wrong way round would make the snapshot tests blind.
func TestCatalogShapeListsOrdinaryNamesAndIgnoresProvisionNames(t *testing.T) {
	ctx := context.Background()
	const ours, theirs = "kenshoo_shape_probe", namePrefix + "shape_probe"
	admin, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(admin)
	for _, name := range []string{ours, theirs} {
		if _, err := admin.Exec(ctx, "CREATE ROLE "+name); err != nil {
			t.Fatal(err)
		}
		// A connection of its own: the one above is closed when the test function returns, which
		// is before the cleanups run.
		t.Cleanup(func() {
			c, err := connect(context.Background(), adminDSN(t))
			if err != nil {
				return
			}
			defer closeConn(c)
			_, _ = c.Exec(context.Background(), "DROP ROLE IF EXISTS "+name)
		})
	}
	shape := catalogShape(t)
	for _, want := range []string{"db:postgres", "role:" + ours} {
		if !strings.Contains(shape, want) {
			t.Errorf("the shape should list %q, got: %s", want, shape)
		}
	}
	if strings.Contains(shape, theirs) {
		t.Errorf("the shape must not list a %s object, got: %s", namePrefix, shape)
	}
}

// inspectLeavingNoTrace calls Inspect and fails the test if the server's databases or roles
// changed. Every test goes through it, so a write that only works once (creating a role that
// then exists) is still seen on the first call, whichever test runs first.
func inspectLeavingNoTrace(t *testing.T, dsn string) (AdminInfo, error) {
	t.Helper()
	before := catalogShape(t)
	info, err := Inspect(context.Background(), dsn)
	if after := catalogShape(t); after != before {
		t.Errorf("databases and roles changed during Inspect, which must be read-only:\nbefore: %s\nafter:  %s", before, after)
	}
	return info, err
}

func TestInspectReportsTheRoleAttributes(t *testing.T) {
	tests := []struct {
		name string
		dsn  func(t *testing.T) string
		want AdminInfo // ServerMajor is filled in from the server below
	}{
		{"the admin role of the test server", adminDSN, AdminInfo{Superuser: true, CreateDB: true, CreateRole: true}},
		{"a role with CREATEDB only", func(t *testing.T) string { return roleDSN(t, "CREATEDB") }, AdminInfo{CreateDB: true}},
		{"a role with CREATEROLE only", func(t *testing.T) string { return roleDSN(t, "CREATEROLE") }, AdminInfo{CreateRole: true}},
		{"a role with both", func(t *testing.T) string { return roleDSN(t, "CREATEDB CREATEROLE") }, AdminInfo{CreateDB: true, CreateRole: true}},
		{"a plain role", func(t *testing.T) string { return roleDSN(t, "") }, AdminInfo{}},
	}
	// The server's own idea of its major version, from a run that does real work.
	major := mustProvision(t).ServerMajor()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := inspectLeavingNoTrace(t, tc.dsn(t))
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			want.ServerMajor = major
			if got != want {
				t.Errorf("Inspect = %+v, want %+v", got, want)
			}
		})
	}
}

// The transaction Inspect works in must be one the server refuses to write in. The write here is
// CREATE ROLE, run as the superuser of the test server: only the read-only transaction (SQLSTATE
// 25006) stands between it and success.
func TestTheInspectTransactionRefusesAWrite(t *testing.T) {
	const probe = "kenshoo_ro_probe"
	t.Cleanup(func() {
		if c, err := connect(context.Background(), adminDSN(t)); err == nil {
			defer closeConn(c)
			_, _ = c.Exec(context.Background(), "DROP ROLE IF EXISTS "+probe)
		}
	})
	err := inReadOnlyTx(context.Background(), adminDSN(t), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), "CREATE ROLE "+probe)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("got %v, want SQLSTATE 25006 (read_only_sql_transaction)", err)
	}
}

func TestInspectRejectsADSNKenshooDoesNotAccept(t *testing.T) {
	for _, dsn := range []string{
		"",
		"not a url",
		"mysql://u:secretpw@127.0.0.1/db",
		"postgres://u:secretpw@127.0.0.1/db?host=evil.example",
		"postgres:///db",
	} {
		_, err := Inspect(context.Background(), dsn)
		if !errors.Is(err, ErrInvalidDSN) {
			t.Errorf("Inspect(%q) = %v, want ErrInvalidDSN", dsn, err)
		}
	}
}

func TestInspectFailsWhenTheServerIsUnreachable(t *testing.T) {
	_, err := Inspect(context.Background(), "postgres://u:secretpw@127.0.0.1:1/postgres?sslmode=disable")
	if err == nil || errors.Is(err, ErrInvalidDSN) {
		t.Fatalf("got %v, want a connection error that is not ErrInvalidDSN", err)
	}
}
