// Package check defines the assertions run against the restored database.
package check

import (
	"context"
	"time"
)

// Status is the outcome of one check.
type Status string

const (
	// Pass means the check ran and the data was as expected.
	Pass Status = "pass"
	// Fail means the check ran and the data was NOT as expected.
	Fail Status = "fail"
	// Error means the check could not run (for example the query failed to execute).
	Error Status = "error"
	// Skip means the check had nothing to judge, for example backup-size when the bucket holds
	// a single backup. A skip is neither good nor bad: it never fails a run and never counts as
	// a pass.
	Skip Status = "skip"
)

// Result is what one check reports.
type Result struct {
	Name   string
	Status Status
	Detail string
	// Value is the number the query returned, as the exact text the database gave, so a big count
	// is never rounded. It is empty unless the text is a valid JSON number: a report writes it
	// unchanged, and a query may return any column, so text must never be able to get through.
	Value string
	// Expect is the expectation as configured, for example "> 0".
	Expect   string
	Duration time.Duration
}

// Querier runs a query that returns a single value. It keeps checks testable without a
// database; the Postgres implementation is internal/pgdb. A returned error is copied into
// the check's result and from there into logs, so it must be safe to log: no query result
// and no database message text.
type Querier interface {
	QueryScalar(ctx context.Context, sql string) (string, error)
}

// Check is one assertion about the restored data.
type Check interface {
	Name() string
	Run(ctx context.Context, q Querier) Result
}

// RunAll runs every check in order and returns all results, even after a failure,
// so one report shows everything that is wrong.
//
// now is the clock that times each check; production passes time.Now, tests pass a fake one.
func RunAll(ctx context.Context, q Querier, checks []Check, now func() time.Time) []Result {
	results := make([]Result, 0, len(checks))
	for _, c := range checks {
		start := now()
		r := c.Run(ctx, q)
		r.Name = c.Name()
		r.Duration = now().Sub(start)
		results = append(results, r)
	}
	return results
}

// AllPassed reports whether no result failed and at least one passed. A skip is neutral: it
// neither fails the run nor vouches for it, so a list of only skips is not a pass, and neither
// is an empty list.
func AllPassed(results []Result) bool {
	passed := false
	for _, r := range results {
		switch r.Status {
		case Pass:
			passed = true
		case Skip:
		default:
			return false
		}
	}
	return passed
}

// AnyErrored reports whether at least one check could not run.
func AnyErrored(results []Result) bool {
	for _, r := range results {
		if r.Status == Error {
			return true
		}
	}
	return false
}
