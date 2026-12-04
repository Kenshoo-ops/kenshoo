package doctor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
)

// Kind and SchemaVersion identify the document. It is not a verification report: a doctor run
// has no backup verdict, so it has its own shape, and `kind` lets a reader tell the two apart.
const (
	Kind          = "doctor"
	SchemaVersion = 1
)

// Document is what `kenshoo doctor --format json` prints. Readers must ignore fields they do not
// know, so a later version can add some.
type Document struct {
	Kind           string      `json:"kind"`
	SchemaVersion  int         `json:"schema_version"`
	KenshooVersion string      `json:"kenshoo_version"`
	StartedAt      report.Time `json:"started_at"`
	FinishedAt     report.Time `json:"finished_at"`
	// OK is true when no check failed.
	OK       bool     `json:"ok"`
	ExitCode int      `json:"exit_code"`
	Checks   []Result `json:"checks"`
}

// NewDocument builds the document for a finished run.
func NewDocument(version string, started, finished time.Time, results []Result) Document {
	if results == nil {
		results = []Result{}
	}
	code := ExitCode(results)
	return Document{
		Kind:           Kind,
		SchemaVersion:  SchemaVersion,
		KenshooVersion: version,
		StartedAt:      report.Time(started),
		FinishedAt:     report.Time(finished),
		OK:             code == ExitOK,
		ExitCode:       code,
		Checks:         results,
	}
}

// JSON returns the document as indented JSON with a trailing newline.
func (d Document) JSON() ([]byte, error) {
	if d.Checks == nil {
		d.Checks = []Result{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	// A fix such as "ALTER ROLE <your admin role> ..." must stay readable: by default Go writes
	// the angle brackets as < and >.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, fmt.Errorf("encode doctor document: %w", err)
	}
	return buf.Bytes(), nil
}
