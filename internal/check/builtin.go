package check

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// BuiltinNoEmptyTables is the built-in check that fails when a user table has no rows.
const BuiltinNoEmptyTables = "no_empty_tables"

// BuiltinNames lists the built-in checks a configuration can ask for with `builtin:`.
func BuiltinNames() []string { return []string{BuiltinNoEmptyTables} }

// ignorePattern is what an ignore entry may be: a table name, or schema.table, written as a plain
// identifier. Quotes, spaces and every other character are refused when the configuration loads,
// so nothing a user wrote can reach the query as anything but a name.
var ignorePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(\.[A-Za-z_][A-Za-z0-9_$]*)?$`)

// ValidateBuiltin reports whether builtin is a known built-in check and whether ignore is
// acceptable for it. It is what a configuration is checked with when it loads, so a typo fails
// before any download.
func ValidateBuiltin(builtin string, ignore []string) error {
	if builtin != BuiltinNoEmptyTables {
		return fmt.Errorf("unknown builtin %q (available: %s)", builtin, strings.Join(BuiltinNames(), ", "))
	}
	for _, e := range ignore {
		if !ignorePattern.MatchString(e) {
			return fmt.Errorf("ignore entry %q must be a table name or schema.table, using only letters, digits, _ and $", e)
		}
	}
	return nil
}

// NewBuiltin builds a built-in check. It is an ordinary SQL check with a query kenshoo supplies
// and a fixed expectation of 0, so it runs through the same Querier and gets the same handling
// of errors and numbers as one written in the configuration.
func NewBuiltin(name, builtin string, ignore []string) (Check, error) {
	if err := ValidateBuiltin(builtin, ignore); err != nil {
		return nil, fmt.Errorf("check %q: %w", name, err)
	}
	inner, err := NewSQL(name, emptyTablesSQL(ignore), "= 0")
	if err != nil {
		return nil, err
	}
	return emptyTables{inner}, nil
}

// emptyTables is the no_empty_tables check. It differs from a plain SQL check only in what a
// failure says, and what it says is a number: table names never leave the restored database.
type emptyTables struct{ Check }

func (c emptyTables) Run(ctx context.Context, q Querier) Result {
	r := c.Check.Run(ctx, q)
	if r.Status == Fail {
		n := r.Value
		if n == "" {
			n = "some"
		}
		r.Detail = n + " table(s) have no rows; list the ones that are meant to be empty under ignore"
	}
	return r
}

// emptyTablesSQL counts the user tables that hold no row. A table counts when it is an ordinary
// table or a partitioned parent; a partition is left out, because an empty future partition is
// normal and its parent already covers its rows. Left out too: system schemas, tables an
// extension owns (PostGIS keeps an empty spatial_ref_sys), and tables with FORCE ROW LEVEL
// SECURITY, where the restoring role may see no rows in a table that has some.
//
// The ignore entries were checked against ignorePattern, so they hold no quote and are safe to
// write between quotes.
func emptyTablesSQL(ignore []string) string {
	var b strings.Builder
	b.WriteString(`SELECT count(*) FROM (
SELECT (xpath('/row/c/text()', query_to_xml(format('SELECT count(*) AS c FROM (SELECT 1 FROM %I.%I LIMIT 1) t', n.nspname, c.relname), false, true, '')))[1]::text::int AS c
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
AND NOT c.relforcerowsecurity
AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`)
	for _, e := range ignore {
		if schema, table, ok := strings.Cut(e, "."); ok {
			fmt.Fprintf(&b, "\nAND NOT (n.nspname = '%s' AND c.relname = '%s')", schema, table)
		} else {
			fmt.Fprintf(&b, "\nAND c.relname <> '%s'", e)
		}
	}
	b.WriteString("\n) s WHERE c = 0")
	return b.String()
}
