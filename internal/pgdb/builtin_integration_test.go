package pgdb

import (
	"context"
	"strings"
	"testing"

	"github.com/Kenshoo-ops/kenshoo/internal/check"
)

// fixture provisions a throwaway database as kenshoo does and runs statements in it as the
// one-off role, the role that owns what a restore creates.
func fixture(t *testing.T, statements ...string) Database {
	t.Helper()
	db := mustProvision(t)
	ctx := context.Background()
	conn, err := connect(ctx, db.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	for _, s := range statements {
		if _, err := conn.Exec(ctx, s); err != nil {
			t.Fatalf("fixture statement failed: %v\n%s", err, s)
		}
	}
	return db
}

func runEmptyTablesCheck(t *testing.T, db Database, ignore ...string) check.Result {
	t.Helper()
	c, err := check.NewBuiltin("no_empty_tables", check.BuiltinNoEmptyTables, ignore)
	if err != nil {
		t.Fatal(err)
	}
	return c.Run(context.Background(), db)
}

func TestNoEmptyTablesOnARealDatabase(t *testing.T) {
	tests := []struct {
		name   string
		ddl    []string
		ignore []string
		want   string // the number of empty tables
	}{
		{"no tables at all", nil, nil, "0"},
		{"a table with a row", []string{"CREATE TABLE t(x int)", "INSERT INTO t VALUES (1)"}, nil, "0"},
		{"one empty table", []string{"CREATE TABLE t(x int)"}, nil, "1"},
		{"two empty and one full", []string{"CREATE TABLE a(x int)", "CREATE TABLE b(x int)", "CREATE TABLE c(x int)", "INSERT INTO c VALUES (1)"}, nil, "2"},
		{"a row that was deleted leaves an empty table", []string{"CREATE TABLE t(x int)", "INSERT INTO t VALUES (1)", "DELETE FROM t"}, nil, "1"},
		{"a table with only a null row is not empty", []string{"CREATE TABLE t(x int)", "INSERT INTO t VALUES (NULL)"}, nil, "0"},

		{"ignore by bare name", []string{"CREATE TABLE audit_log(x int)"}, []string{"audit_log"}, "0"},
		{"ignoring one table does not hide another", []string{"CREATE TABLE audit_log(x int)", "CREATE TABLE other(x int)"}, []string{"audit_log"}, "1"},
		{"a name that matches nothing hides nothing", []string{"CREATE TABLE t(x int)"}, []string{"nope"}, "1"},
		{"a partial name is not a match", []string{"CREATE TABLE audit_log(x int)"}, []string{"audit"}, "1"},
		{"ignore with the right schema", []string{"CREATE SCHEMA a", "CREATE TABLE a.t(x int)"}, []string{"a.t"}, "0"},
		{"ignore with the wrong schema", []string{"CREATE SCHEMA a", "CREATE TABLE a.t(x int)"}, []string{"public.t"}, "1"},
		{"a schema-qualified ignore leaves the same name elsewhere", []string{"CREATE SCHEMA a", "CREATE SCHEMA b", "CREATE TABLE a.t(x int)", "CREATE TABLE b.t(x int)"}, []string{"a.t"}, "1"},
		{"a bare ignore covers the name in every schema", []string{"CREATE SCHEMA a", "CREATE SCHEMA b", "CREATE TABLE a.t(x int)", "CREATE TABLE b.t(x int)"}, []string{"t"}, "0"},
		{"ignore is case sensitive", []string{`CREATE TABLE "Sessions"(x int)`}, []string{"sessions"}, "1"},
		{"ignore matches the exact mixed-case name", []string{`CREATE TABLE "Sessions"(x int)`}, []string{"Sessions"}, "0"},

		{"names that need quoting are still counted", []string{`CREATE TABLE "Odd Name; DROP"(x int)`, `CREATE TABLE "a.b"(x int)`}, nil, "2"},

		{"an empty partition is not an empty table",
			[]string{
				"CREATE TABLE p(d int) PARTITION BY RANGE (d)",
				"CREATE TABLE p_1 PARTITION OF p FOR VALUES FROM (0) TO (10)",
				"CREATE TABLE p_2 PARTITION OF p FOR VALUES FROM (10) TO (20)",
				"INSERT INTO p VALUES (1)"}, nil, "0"},
		{"a partitioned table with no rows counts once, not once per partition",
			[]string{
				"CREATE TABLE p(d int) PARTITION BY RANGE (d)",
				"CREATE TABLE p_1 PARTITION OF p FOR VALUES FROM (0) TO (10)",
				"CREATE TABLE p_2 PARTITION OF p FOR VALUES FROM (10) TO (20)"}, nil, "1"},

		{"views and sequences are not tables", []string{"CREATE TABLE t(x int)", "INSERT INTO t VALUES (1)", "CREATE VIEW v AS SELECT * FROM t", "CREATE SEQUENCE s", "CREATE MATERIALIZED VIEW mv AS SELECT * FROM t WITH NO DATA"}, nil, "0"},
		{"an unlogged table counts", []string{"CREATE UNLOGGED TABLE u(x int)"}, nil, "1"},
		{"a table with a serial primary key counts once", []string{"CREATE TABLE t(id serial PRIMARY KEY, x text)"}, nil, "1"},

		{"force row level security hides the rows from their own owner, so such a table is left out",
			[]string{"CREATE TABLE r(x int)", "INSERT INTO r VALUES (1)", "ALTER TABLE r ENABLE ROW LEVEL SECURITY", "ALTER TABLE r FORCE ROW LEVEL SECURITY"}, nil, "0"},
		{"row level security that is not forced does not hide anything",
			[]string{"CREATE TABLE r(x int)", "ALTER TABLE r ENABLE ROW LEVEL SECURITY"}, nil, "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := fixture(t, tt.ddl...)
			r := runEmptyTablesCheck(t, db, tt.ignore...)
			if r.Status == check.Error {
				t.Fatalf("the check could not run: %s", r.Detail)
			}
			if r.Value != tt.want {
				t.Errorf("empty tables = %q, want %q", r.Value, tt.want)
			}
			wantStatus := check.Pass
			if tt.want != "0" {
				wantStatus = check.Fail
			}
			if r.Status != wantStatus {
				t.Errorf("Status = %q, want %q", r.Status, wantStatus)
			}
		})
	}
}

// A table an extension owns is part of the extension, not of the user's data: PostGIS keeps an
// empty spatial_ref_sys in every database that uses it. Adding a table to an extension takes a
// superuser, so the test does it as the admin and is skipped when the admin is not one.
func TestNoEmptyTablesLeavesOutATableAnExtensionOwns(t *testing.T) {
	adminInfo, err := Inspect(context.Background(), adminDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if !adminInfo.Superuser {
		t.Skip("adding a table to an extension needs a superuser admin")
	}
	db := fixture(t, "CREATE TABLE ext_owned(x int)", "CREATE TABLE user_owned(x int)")

	ctx := context.Background()
	dsn, err := withDatabase(adminDSN(t), db.Name())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	if _, err := conn.Exec(ctx, "ALTER EXTENSION plpgsql ADD TABLE ext_owned"); err != nil {
		t.Fatalf("cannot attach the table to an extension: %v", err)
	}

	r := runEmptyTablesCheck(t, db)
	if r.Value != "1" {
		t.Errorf("empty tables = %q, want 1: the extension's table is not the user's, the other is", r.Value)
	}
}

// Whatever the check reports, a table name is not in it: not in the value, the detail or an error.
func TestNoEmptyTablesNeverRevealsATableName(t *testing.T) {
	db := fixture(t, "CREATE TABLE very_secret_customers(x int)", "CREATE TABLE another_secret(x int)")
	r := runEmptyTablesCheck(t, db)
	if r.Status != check.Fail || r.Value != "2" {
		t.Fatalf("status/value = %q/%q, want fail/2", r.Status, r.Value)
	}
	all := strings.Join([]string{r.Name, string(r.Status), r.Detail, r.Value, r.Expect}, "|")
	for _, secret := range []string{"very_secret_customers", "another_secret"} {
		if strings.Contains(all, secret) {
			t.Errorf("the result reveals %q: %q", secret, all)
		}
	}
}

// The check only reads: running it leaves the database as it was.
func TestNoEmptyTablesChangesNothing(t *testing.T) {
	db := fixture(t, "CREATE TABLE t(x int)")
	before, err := db.QueryScalar(context.Background(), "SELECT count(*) FROM pg_class")
	if err != nil {
		t.Fatal(err)
	}
	runEmptyTablesCheck(t, db)
	after, _ := db.QueryScalar(context.Background(), "SELECT count(*) FROM pg_class")
	if before != after {
		t.Errorf("pg_class went from %s to %s rows: the check must not change the database", before, after)
	}
}
