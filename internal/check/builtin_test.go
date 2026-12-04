package check

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestValidateBuiltin(t *testing.T) {
	tests := []struct {
		name    string
		builtin string
		ignore  []string
		wantErr string
	}{
		{"no_empty_tables alone", "no_empty_tables", nil, ""},
		{"bare names and schema.table", "no_empty_tables", []string{"audit_log", "app.Sessions", "_t1$", "A"}, ""},
		{"unknown builtin", "invalid_indexes", nil, "unknown builtin"},
		{"empty builtin", "", nil, "unknown builtin"},
		{"a typo is not guessed", "no_empty_table", nil, "no_empty_tables"},
		{"quote", "no_empty_tables", []string{"a'b"}, "ignore entry"},
		{"statement", "no_empty_tables", []string{"a; DROP TABLE x"}, "ignore entry"},
		{"quoted identifier", "no_empty_tables", []string{`"Odd Name"`}, "ignore entry"},
		{"space", "no_empty_tables", []string{"a b"}, "ignore entry"},
		{"three parts", "no_empty_tables", []string{"a.b.c"}, "ignore entry"},
		{"trailing dot", "no_empty_tables", []string{"a."}, "ignore entry"},
		{"leading dot", "no_empty_tables", []string{".a"}, "ignore entry"},
		{"starts with a digit", "no_empty_tables", []string{"1a"}, "ignore entry"},
		{"empty entry", "no_empty_tables", []string{""}, "ignore entry"},
		{"newline", "no_empty_tables", []string{"a\nb"}, "ignore entry"},
		{"comment", "no_empty_tables", []string{"a--b"}, "ignore entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateBuiltin(tt.builtin, tt.ignore)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func runEmptyTables(t *testing.T, ignore []string, q *scalarQuerier) Result {
	t.Helper()
	c, err := NewBuiltin("no_empty_tables", BuiltinNoEmptyTables, ignore)
	if err != nil {
		t.Fatal(err)
	}
	return c.Run(context.Background(), q)
}

func TestNoEmptyTablesPassesOnZeroAndFailsOnAny(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		err     error
		want    Status
		wantVal string
	}{
		{"none empty", "0", nil, Pass, "0"},
		{"one empty", "1", nil, Fail, "1"},
		{"many empty", "17", nil, Fail, "17"},
		{"query failed", "", errors.New("SQLSTATE 42501"), Error, ""},
		{"not a number", "t", nil, Error, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runEmptyTables(t, nil, &scalarQuerier{value: tt.value, err: tt.err})
			if r.Status != tt.want {
				t.Errorf("Status = %q, want %q (detail: %s)", r.Status, tt.want, r.Detail)
			}
			if r.Value != tt.wantVal {
				t.Errorf("Value = %q, want %q", r.Value, tt.wantVal)
			}
			if r.Name != "no_empty_tables" || r.Expect != "= 0" {
				t.Errorf("name/expect = %q/%q, want no_empty_tables/= 0", r.Name, r.Expect)
			}
		})
	}
}

func TestNoEmptyTablesFailureSaysOnlyHowManyAndHowToIgnore(t *testing.T) {
	r := runEmptyTables(t, []string{"secret_customers"}, &scalarQuerier{value: "3"})
	if !strings.Contains(r.Detail, "3 table(s) have no rows") || !strings.Contains(r.Detail, "ignore") {
		t.Errorf("Detail = %q, want the count and the ignore hint", r.Detail)
	}
	if strings.Contains(r.Detail, "secret_customers") {
		t.Errorf("Detail = %q: a table name must never be printed", r.Detail)
	}
}

func TestNoEmptyTablesQueryHonoursTheIgnoreList(t *testing.T) {
	q := &scalarQuerier{value: "0"}
	runEmptyTables(t, []string{"audit_log", "app.sessions"}, q)
	for _, want := range []string{
		"AND c.relname <> 'audit_log'",
		"AND NOT (n.nspname = 'app' AND c.relname = 'sessions')",
	} {
		if !strings.Contains(q.gotSQL, want) {
			t.Errorf("query lacks %q:\n%s", want, q.gotSQL)
		}
	}

	q = &scalarQuerier{value: "0"}
	runEmptyTables(t, nil, q)
	if strings.Contains(q.gotSQL, "relname <>") || strings.Contains(q.gotSQL, "n.nspname = '") {
		t.Errorf("no ignore list, but the query has an ignore clause:\n%s", q.gotSQL)
	}
}

func TestNewBuiltinRefusesWhatValidateRefuses(t *testing.T) {
	if _, err := NewBuiltin("x", "nope", nil); err == nil || !strings.Contains(err.Error(), `check "x"`) {
		t.Errorf("error = %v, want it to name the check", err)
	}
	if _, err := NewBuiltin("x", BuiltinNoEmptyTables, []string{"a'b"}); err == nil {
		t.Error("an ignore entry with a quote must be refused")
	}
}
