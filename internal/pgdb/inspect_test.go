package pgdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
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

// catalogShape is how many databases and roles the server holds. A doctor run must leave it as
// it found it.
func catalogShape(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	conn, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var n string
	q := "SELECT (SELECT count(*) FROM pg_database) || '/' || (SELECT count(*) FROM pg_roles)"
	if err := conn.QueryRow(ctx, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// inspectLeavingNoTrace calls Inspect and fails the test if the server's databases or roles
// changed. Every test goes through it, so a write that only works once (creating a role that
// then exists) is still seen on the first call, whichever test runs first.
func inspectLeavingNoTrace(t *testing.T, dsn string) (AdminInfo, error) {
	t.Helper()
	before := catalogShape(t)
	info, err := Inspect(context.Background(), dsn)
	if after := catalogShape(t); after != before {
		t.Errorf("databases/roles went from %s to %s: Inspect must be read-only", before, after)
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
