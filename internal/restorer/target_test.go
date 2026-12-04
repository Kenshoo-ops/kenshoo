package restorer

import (
	"strings"
	"testing"
)

// parseTarget refuses any DSN that could point pg_restore somewhere else, and never quotes the
// password while saying why.
func TestParseTargetRejectsBadDSNsWithoutLeakingThePassword(t *testing.T) {
	bad := []string{
		"",
		"::bad::secret",
		"mysql://u:secret@localhost/db",
		"postgres://u:secret@localhost",
		"postgres://u:secret@/db",
		"postgres://u:secret@localhost/x=y",
		"postgres://u:secret@localhost/-flag",
		"postgres://u:secret@localhost/db name",
		"postgres://u:secret@localhost/a/b",
	}
	// Query keys that would redirect the connection.
	for _, q := range []string{
		"dbname=prod", "database=prod", "host=other", "port=1", "user=x", "password=x",
		"options=-csearch_path%3Dx", "search_path=x", "DBNAME=prod",
		"sslmode=disable&sslmode=require",
	} {
		bad = append(bad, "postgres://u:secret@localhost/kenshoo_verify_ab12?"+q)
	}
	for _, dsn := range bad {
		_, _, err := parseTarget(nil, dsn)
		if err == nil {
			t.Errorf("DSN %q: expected an error", dsn)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("DSN %q: error leaks the password: %v", dsn, err)
		}
	}
}

// pg_restore gets the target from the DSN and an allow-list of everything else: no inherited
// PG* variable can redirect it, and no secret of ours reaches it.
func TestParseTargetBuildsAnAllowListedChildEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "TMPDIR=/tmp/x", "LANG=en_US.UTF-8",
		"AWS_SECRET_ACCESS_KEY=topsecret", "AWS_ACCESS_KEY_ID=akid",
		"KENSHOO_ADMIN_DSN=postgres://admin:adminpw@db/postgres",
		"HOME=/home/x", "LANGUAGE=fr", "PATHEXT=.exe", "TMPDIRX=1",
		"PGHOST=prod.example.com", "PGSERVICE=prod", "PGPASSFILE=/etc/prod", "NOEQUALS",
	}
	env, db, err := parseTarget(base, testDSN)
	if err != nil {
		t.Fatal(err)
	}
	if db != "kenshoo_verify_ab12" {
		t.Errorf("database = %q", db)
	}
	for _, want := range []string{
		"PATH=/usr/bin", "TMPDIR=/tmp/x", "LANG=en_US.UTF-8",
		"PGHOST=localhost", "PGPORT=5432", "PGUSER=verifier", "PGPASSWORD=s3cret", "PGSSLMODE=disable",
	} {
		if !hasItem(env, want) {
			t.Errorf("env is missing %q", want)
		}
	}
	if hasItem(env, "PGHOST=prod.example.com") {
		t.Error("env kept the inherited PGHOST")
	}
	allowed := map[string]bool{
		"PATH": true, "TMPDIR": true, "LANG": true,
		"PGHOST": true, "PGPORT": true, "PGUSER": true, "PGPASSWORD": true, "PGSSLMODE": true,
	}
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if !allowed[key] {
			t.Errorf("child env carries %q, which pg_restore does not need", key)
		}
	}
}
