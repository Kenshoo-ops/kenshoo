package check

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// jsonNumber is the strict JSON grammar for a number. parseNumber is looser ("+5", ".5" and "007"
// are numbers to it), and none of those can be written into a report as they are.
var jsonNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// exactNumber returns the query's text when it is a valid JSON number, otherwise "". The check
// still judged the value; only the report leaves it out.
func exactNumber(raw string) string {
	raw = strings.TrimSpace(raw)
	if jsonNumber.MatchString(raw) {
		return raw
	}
	return ""
}

type sqlCheck struct {
	name   string
	sql    string
	expect Expectation
}

// NewSQL builds a check that runs one query and compares its number with an expectation. The
// expectation is parsed here, so a typo fails when the configuration loads, not mid-run.
func NewSQL(name, sql, expect string) (Check, error) {
	e, err := ParseExpect(expect)
	if err != nil {
		return nil, fmt.Errorf("check %q: %w", name, err)
	}
	return sqlCheck{name: name, sql: sql, expect: e}, nil
}

func (c sqlCheck) Name() string { return c.name }

// Run reports Fail only when the data is provably not as expected. A query that errors, or
// returns something that is not a number, is Error: the check could not judge, and it must
// not claim the backup is bad.
func (c sqlCheck) Run(ctx context.Context, q Querier) Result {
	res := Result{Name: c.name, Expect: c.expect.String()}
	raw, err := q.QueryScalar(ctx, c.sql)
	if err != nil {
		res.Status = Error
		res.Detail = "query failed: " + err.Error()
		return res
	}
	got, err := parseNumber(raw)
	if err != nil {
		res.Status = Error
		res.Detail = err.Error()
		return res
	}
	res.Value = exactNumber(raw)
	if c.expect.Holds(got) {
		res.Status = Pass
	} else {
		res.Status = Fail
	}
	res.Detail = "expected " + c.expect.String()
	return res
}
