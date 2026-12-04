package pgdb

import (
	"context"
	"os"
	"strings"
	"testing"
)

// adminDSN skips the test unless a throwaway PostgreSQL server is available.
func adminDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KENSHOO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set KENSHOO_TEST_PG_DSN to a throwaway PostgreSQL server to run this test")
	}
	return dsn
}

func mustProvision(t *testing.T) Database {
	t.Helper()
	db, err := Provision(context.Background(), adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Drop(context.Background()) })
	return db
}

func databaseExists(t *testing.T, name string) bool {
	t.Helper()
	ctx := context.Background()
	conn, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var n string
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n != "0"
}

func TestDropStillWorksAfterTheContextEnded(t *testing.T) {
	db := mustProvision(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.Drop(ctx); err != nil {
		t.Fatalf("Drop with a cancelled context: %v", err)
	}
	if databaseExists(t, db.Name()) {
		t.Error("the database still exists: cleanup must survive an expired deadline")
	}
}

// Provision makes a database and its role; Drop removes both, and a second Drop is harmless.
func TestProvisionCreatesAndDropRemovesTheDatabaseAndTheRole(t *testing.T) {
	db := mustProvision(t)
	if db.ServerMajor() < MinServerMajor {
		t.Errorf("server major = %d", db.ServerMajor())
	}
	if !databaseExists(t, db.Name()) {
		t.Fatal("the database was not created")
	}
	if !roleExists(t, db.Name()) {
		t.Fatal("the role was not created")
	}
	if err := db.Drop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if databaseExists(t, db.Name()) {
		t.Error("the database still exists after Drop")
	}
	if roleExists(t, db.Name()) {
		t.Error("the role still exists after Drop")
	}
	if err := db.Drop(context.Background()); err != nil {
		t.Errorf("a second Drop should be harmless: %v", err)
	}
}

func roleExists(t *testing.T, name string) bool {
	t.Helper()
	ctx := context.Background()
	conn, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var n string
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname = $1", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n != "0"
}

func TestRestoreRoleIsNotPowerful(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()
	if got, err := db.QueryScalar(ctx, "SELECT current_user"); err != nil || got != db.Name() {
		t.Fatalf("current_user = (%q, %v), want the per-run role %q", got, err, db.Name())
	}
	got, err := db.QueryScalar(ctx, "SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls FROM pg_roles WHERE rolname = current_user")
	if err != nil || got != "f" {
		t.Errorf("the per-run role has extra privileges: got (%q, %v)", got, err)
	}
}

func TestRestoreRoleCannotRunProgramsOrReadFiles(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()
	conn, err := connect(ctx, db.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	for _, sql := range []string{"COPY (SELECT 1) TO PROGRAM 'true'", "SELECT pg_read_file('/etc/passwd')"} {
		_, err := conn.Exec(ctx, sql)
		if err == nil || !strings.Contains(err.Error(), "SQLSTATE 42501") {
			t.Errorf("%s: error = %v, want permission denied (SQLSTATE 42501)", sql, err)
		}
	}
}

func TestPublicCannotConnectToTheRestoreDatabase(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()
	conn, err := connect(ctx, adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	probe := "kenshoo_probe_" + strings.TrimPrefix(db.Name(), namePrefix)
	if _, err := conn.Exec(ctx, "CREATE ROLE "+probe); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), "DROP ROLE "+probe) }()
	var canConnect bool
	if err := conn.QueryRow(ctx, "SELECT has_database_privilege($1, $2, 'CONNECT')", probe, db.Name()).Scan(&canConnect); err != nil {
		t.Fatal(err)
	}
	if canConnect {
		t.Error("an unrelated role can connect to the restore database: PUBLIC access was not revoked")
	}
}

func TestQueryScalar(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()

	conn, err := connect(ctx, db.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE users (id int); INSERT INTO users VALUES (1),(2),(3)"); err != nil {
		t.Fatal(err)
	}
	closeConn(conn)

	good := map[string]string{
		"SELECT count(*) FROM users": "3",
		"SELECT true":                "t",
		"SELECT 1.50::numeric":       "1.50",
		"SELECT ''":                  "",
	}
	for sql, want := range good {
		got, err := db.QueryScalar(ctx, sql)
		if err != nil || got != want {
			t.Errorf("%s: got (%q, %v), want %q", sql, got, err, want)
		}
	}

	bad := map[string]string{
		"SELECT id FROM users WHERE false": "no rows",
		"SELECT id FROM users":             "more than one row",
		"SELECT 1, 2":                      "exactly one column",
		"SELECT NULL":                      "NULL",
		"INSERT INTO users VALUES (9)":     "SQLSTATE 25006", // read_only_sql_transaction
		"SELECT * FROM missing_table":      "SQLSTATE 42P01", // undefined_table
	}
	for sql, want := range bad {
		_, err := db.QueryScalar(ctx, sql)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want it to contain %q", sql, err, want)
		}
	}

	if got, _ := db.QueryScalar(ctx, "SELECT count(*) FROM users"); got != "3" {
		t.Errorf("a rejected write changed the data: count = %q", got)
	}

	// Each query makes the server quote the string in its error message, and each fails at a
	// different moment, so each one leaves QueryScalar through a different return.
	const leaked = "jane@example.com"
	for name, sql := range map[string]string{
		"fails when the statement is prepared": "SELECT '" + leaked + "'::int",
		"fails on the first row":               "SELECT ('" + leaked + "' || g::text)::int FROM generate_series(1, 1) g",
		"fails on the second row":              "SELECT CASE WHEN g = 1 THEN '1' ELSE '" + leaked + "' END::int FROM generate_series(1, 2) g",
	} {
		t.Run("an error never leaks data: "+name, func(t *testing.T) {
			_, err := db.QueryScalar(ctx, sql)
			if err == nil {
				t.Fatal("expected the query to fail")
			}
			if got, want := err.Error(), "SQLSTATE 22P02"; got != want {
				t.Errorf("error = %q, want exactly %q", got, want)
			}
		})
	}
}

func TestDropTerminatesLingeringConnections(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()

	conn, err := connect(ctx, db.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}

	if err := db.Drop(ctx); err != nil {
		t.Fatalf("Drop with a session still connected: %v", err)
	}
	if databaseExists(t, db.Name()) {
		t.Error("the database still exists: a lingering session must not block the cleanup")
	}
}
