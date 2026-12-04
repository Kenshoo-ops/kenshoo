package pgdb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestNewPasswordIsHexAndUnique(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{32}$`)
	a, err := newPassword()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newPassword()
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Errorf("passwords %q and %q do not match %s (hex only keeps the SQL literal safe)", a, b, re)
	}
	if a == b {
		t.Error("two generated passwords are equal")
	}
}

func TestWithRoleReplacesOnlyTheCredentials(t *testing.T) {
	got, err := withRole("postgres://admin:pw@db.example:5433/kenshoo_verify_ab?sslmode=require", "kenshoo_verify_ab", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	want := "postgres://kenshoo_verify_ab:abc123@db.example:5433/kenshoo_verify_ab?sslmode=require"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNewNameFormatAndUniqueness(t *testing.T) {
	re := regexp.MustCompile(`^kenshoo_verify_[0-9a-f]{16}$`)
	a, err := newName()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newName()
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Errorf("names %q and %q do not match %s", a, b, re)
	}
	if a == b {
		t.Error("two generated names are equal")
	}
}

func TestDropRefusesDatabasesItDidNotCreate(t *testing.T) {
	for _, d := range []*Database{{}, {name: "production"}, {name: "postgres"}} {
		err := d.Drop(context.Background())
		if err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("Drop on %q: %v, want a refusal", d.name, err)
		}
	}
}

func TestDatabaseNeverPrintsItsDSN(t *testing.T) {
	d := Database{name: "kenshoo_verify_x", adminDSN: "postgres://a:secret@h/p", dsn: "postgres://a:secret@h/kenshoo_verify_x"}
	for _, s := range []string{fmt.Sprint(d), fmt.Sprintf("%v", &d), fmt.Sprintf("%+v", d)} {
		if strings.Contains(s, "secret") {
			t.Errorf("printing a Database leaks the password: %q", s)
		}
	}
}

func TestConnectErrorsNeverLeakThePassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := connect(ctx, "postgres://u:secret@host:notaport/db"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("unparseable DSN: %v, want an error without the password", err)
	}
	_, err := Provision(ctx, "postgres://u:secret@127.0.0.1:1/db?sslmode=disable")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("unreachable server: %v, want an error without the password", err)
	}
}

func TestServerMajor(t *testing.T) {
	for num, want := range map[string]int{"160002": 16, "130000": 13, "170001": 17} {
		got, err := serverMajor(num)
		if err != nil || got != want {
			t.Errorf("serverMajor(%q) = (%d, %v), want %d", num, got, err, want)
		}
	}
	for _, num := range []string{"120009", "90624", "", "abc"} {
		if _, err := serverMajor(num); err == nil {
			t.Errorf("serverMajor(%q): expected an error", num)
		}
	}
}

// withDatabase swaps only the database name: host, port, credentials and sslmode stay.
func TestWithDatabaseKeepsEverythingButTheName(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://admin:pw@db.example:5433/postgres?sslmode=require": "postgres://admin:pw@db.example:5433/kenshoo_verify_ab?sslmode=require",
		"postgres://u:secret@localhost:5432/postgres?sslmode=disable":  "postgres://u:secret@localhost:5432/kenshoo_verify_ab?sslmode=disable",
	} {
		got, err := withDatabase(in, "kenshoo_verify_ab")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// withDatabase refuses a DSN it cannot read and any query key that could send the connection
// somewhere else, and never quotes the password while saying why.
func TestWithDatabaseRejectsBadDSNsWithoutLeakingThePassword(t *testing.T) {
	bad := []string{"", "mysql://u:secret@host/db", "postgres://u:secret@/db", "not a url secret"}
	for _, q := range []string{
		"dbname=prod", "database=prod", "host=other", "port=1", "user=x", "password=x",
		"options=-csearch_path%3Dx", "search_path=x", "DBNAME=prod",
		"sslmode=disable&sslmode=require",
	} {
		bad = append(bad, "postgres://u:secret@localhost:5432/postgres?"+q)
	}
	for _, dsn := range bad {
		_, err := withDatabase(dsn, "kenshoo_verify_ab")
		if err == nil {
			t.Errorf("DSN %q: expected an error", dsn)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("DSN %q: error leaks the password: %v", dsn, err)
		}
	}
}

// A failed step drops what was created before it; a failed drop must be reported, never hidden.
func TestProvisionStepsReportsAFailedCleanup(t *testing.T) {
	stepErr := errors.New("permission denied to create database")
	dropErr := errors.New("connection refused")
	steps := []provisionStep{{"create role", "S1"}, {"create database", "S2"}, {"revoke public access to", "S3"}}
	for _, c := range []struct {
		name      string
		failAt    string
		dropErr   error
		wantRun   []string
		wantDrops int
		wantIs    []error
		cleanup   bool
	}{
		{"the step and the cleanup fail", "S2", dropErr, []string{"S1", "S2"}, 1, []error{stepErr, dropErr}, true},
		{"the step fails, the cleanup works", "S2", nil, []string{"S1", "S2"}, 1, []error{stepErr}, false},
		{"every step works", "", nil, []string{"S1", "S2", "S3"}, 0, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ran []string
			drops := 0
			exec := func(_ context.Context, sql string) error {
				ran = append(ran, sql)
				if sql == c.failAt {
					return stepErr
				}
				return nil
			}
			drop := func(context.Context) error { drops++; return c.dropErr }

			err := provisionSteps(context.Background(), "kenshoo_verify_x", steps, exec, drop)

			if strings.Join(ran, ",") != strings.Join(c.wantRun, ",") {
				t.Errorf("ran %v, want %v", ran, c.wantRun)
			}
			if drops != c.wantDrops {
				t.Errorf("drop called %d times, want %d", drops, c.wantDrops)
			}
			if c.wantIs == nil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("err = nil, want the failed step")
			}
			for _, want := range c.wantIs {
				if !errors.Is(err, want) {
					t.Errorf("err = %v, want it to wrap %v", err, want)
				}
			}
			msg := err.Error()
			if !strings.Contains(msg, "create database kenshoo_verify_x") {
				t.Errorf("err = %q, want it to name the failed step", msg)
			}
			if strings.Contains(msg, "cleanup") != c.cleanup {
				t.Errorf("err = %q, mentions the cleanup: %v, want %v", msg, !c.cleanup, c.cleanup)
			}
			if strings.Contains(msg, "\n") {
				t.Errorf("err = %q, want one line", msg)
			}
		})
	}
}
