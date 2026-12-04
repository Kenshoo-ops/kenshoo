// Package report defines the structured result of one kenshoo run.
//
// A Report is built once per run and later printed as JSON. It is a leaf package: it imports
// nothing from kenshoo, so every other package can depend on it without a cycle.
//
// What may appear in a report is decided here, on purpose: a name, a size, a time, a count.
// Never a row, a query, an error message or a DSN, because a report is meant to be stored and
// shared and must never carry backup data.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// SchemaVersion is written into every report. A reader trusts it to know which fields exist.
// A change that adds optional fields keeps the number; a change that removes or renames a field
// raises it.
const SchemaVersion = 1

// Reasons say WHY a run ended as it did when the state alone does not tell. The list is open:
// a reader must ignore a reason it does not know, so kenshoo can add one without breaking it.
const (
	// The first four are the preflight's reasons (internal/restorer).
	ReasonDumpNewerThanServer     = "dump_newer_than_server"
	ReasonUnreadableArchive       = "unreadable_archive"
	ReasonExtensionUnavailable    = "extension_unavailable"
	ReasonExtensionNeedsSuperuser = "extension_needs_superuser"
	// ReasonTimeout: the run hit limits.restore_timeout.
	ReasonTimeout = "timeout"
	// ReasonInterrupted: SIGINT or SIGTERM stopped the run (Ctrl-C, or Kubernetes stopping the pod).
	ReasonInterrupted = "interrupted"
	// ReasonUsage: kenshoo was started wrongly (exit 2).
	ReasonUsage = "usage"
	// ReasonNotImplemented: the backup type has no restorer yet (exit 3).
	ReasonNotImplemented = "not_implemented"
)

// Report is the result of one run. State is the verdict's name (verified, restore_failed,
// check_failed, no_backup) or "error" when kenshoo could not judge; ExitCode is the process exit
// code. Exits 2 and 3 have no verdict, so they use State "error" and say why in Reason.
//
// Parts that are not known are left out, never written as empty or zero: Backup when nothing was
// fetched, Server before the database was provisioned, Reason when there is none. Checks is
// always a list.
type Report struct {
	SchemaVersion  int     `json:"schema_version"`
	KenshooVersion string  `json:"kenshoo_version"`
	State          string  `json:"state"`
	Reason         string  `json:"reason,omitempty"`
	ExitCode       int     `json:"exit_code"`
	StartedAt      Time    `json:"started_at"`
	FinishedAt     Time    `json:"finished_at"`
	Backup         *Backup `json:"backup,omitempty"`
	Server         *Server `json:"server,omitempty"`
	Steps          []Step  `json:"steps"`
	Checks         []Check `json:"checks"`
}

// Backup describes the backup file that was fetched.
type Backup struct {
	Name         string `json:"name"`
	SizeBytes    int64  `json:"size_bytes"`
	LastModified Time   `json:"last_modified"`
	AgeSeconds   int64  `json:"age_seconds"`
}

// Server describes the throwaway PostgreSQL server the backup was restored into.
type Server struct {
	Major int `json:"major"`
}

// The steps of a run, in the order they happen. A report lists only the steps that started.
const (
	StepFetch     = "fetch"
	StepProvision = "provision"
	StepPreflight = "preflight"
	StepRestore   = "restore"
	StepChecks    = "checks"
)

// Step is how long one step of the run took, in whole milliseconds. A step that failed or was
// cut off (timeout, signal) is listed with the time up to that moment. Only restore measures
// recovery time; the others measure kenshoo's own work around it.
type Step struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
}

// Check is the outcome of one check. Value is the number the query returned, left out when the
// check got none. Expect is the expectation exactly as configured.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Value  Number `json:"value,omitempty"`
	Expect string `json:"expect"`
	// DurationMS is how long the check took, in whole milliseconds, also for a check that failed
	// or could not run.
	DurationMS int64 `json:"duration_ms"`
}

// JSON returns the report as indented JSON with a trailing newline. It fails rather than write
// a value that is not a number, so a report can never be used to smuggle text out.
func (r Report) JSON() ([]byte, error) {
	if r.Checks == nil {
		r.Checks = []Check{}
	}
	if r.Steps == nil {
		r.Steps = []Step{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	// An expectation such as "> 0" must stay readable: by default Go writes it as "\u003e 0".
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, fmt.Errorf("encode report: %w", err)
	}
	return buf.Bytes(), nil // Encode already ends the output with a newline
}

// timeLayout is fixed on purpose: UTC, exactly three fractional digits, always. RFC 3339 drops
// trailing zeros, so its output neither has a fixed width nor sorts as text.
const timeLayout = "2006-01-02T15:04:05.000Z"

// Time is a point in time that is written as UTC with millisecond precision.
type Time time.Time

// MarshalJSON writes the time as UTC with exactly three fractional digits.
func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format(timeLayout) + `"`), nil
}

// UnmarshalJSON reads a time written by MarshalJSON.
func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("a time must be a JSON string: %w", err)
	}
	v, err := time.Parse(timeLayout, s)
	if err != nil {
		return fmt.Errorf("cannot parse time %q as %s", s, timeLayout)
	}
	*t = Time(v)
	return nil
}

// jsonNumber is the JSON grammar for a number (RFC 8259), nothing looser.
var jsonNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// Number is the exact text of a number, written as a JSON number. A float64 would round a big
// count, and a string would make every reader convert it.
type Number string

// MarshalJSON writes the text unchanged, and refuses anything that is not a JSON number.
func (n Number) MarshalJSON() ([]byte, error) {
	// The text itself stays out of the error: it came from a query and could be backup data.
	if !jsonNumber.MatchString(string(n)) {
		return nil, fmt.Errorf("a check value is not a JSON number")
	}
	return []byte(n), nil
}

// UnmarshalJSON keeps the number's text exactly as written.
func (n *Number) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if !jsonNumber.Match(b) {
		return fmt.Errorf("a check value must be a JSON number")
	}
	*n = Number(b)
	return nil
}
