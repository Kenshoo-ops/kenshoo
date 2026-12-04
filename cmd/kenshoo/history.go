package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/verify"
)

// Kind and schema of `kenshoo history --format json`. It is a list of run reports, not a report.
const (
	historyKind          = "history"
	historySchemaVersion = 1
)

// Limits of `kenshoo history`: how many reports one call may read, and how big a report may be.
// A report is a couple of kilobytes; one far above the cap is not a report, and the results
// bucket is not trusted enough to read an object of any size into memory.
const (
	defaultHistoryLast = 10
	maxHistoryLast     = 100
	maxReportBytes     = 1 << 20
)

// historyDocument is what `kenshoo history --format json` prints. Each report is the stored JSON
// as it was written, so a report from another version of kenshoo is passed on whole.
type historyDocument struct {
	Kind           string            `json:"kind"`
	SchemaVersion  int               `json:"schema_version"`
	KenshooVersion string            `json:"kenshoo_version"`
	Reports        []json.RawMessage `json:"reports"`
}

// runHistory is `kenshoo history`: it reads the most recent reports from the results store,
// newest first. It never writes. Exit 0 when the reports were read (also when there are none yet),
// 1 when kenshoo could not read them, 2 for a usage error.
func runHistory(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) int {
	fs := flag.NewFlagSet("kenshoo history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "kenshoo.yaml", "path to the configuration file")
	last := fs.Int("last", defaultHistoryLast, fmt.Sprintf("how many of the most recent reports to show (1 to %d)", maxHistoryLast))
	format := fs.String("format", formatText, "output format: text, or json (stdout carries only the document)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if *format != formatText && *format != formatJSON {
		fmt.Fprintf(stderr, "error: --format must be %s or %s, not %q\n", formatText, formatJSON, *format)
		return exitUsage
	}
	if *last < 1 || *last > maxHistoryLast {
		fmt.Fprintf(stderr, "error: --last must be between 1 and %d, not %d\n", maxHistoryLast, *last)
		return exitUsage
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return exitError
	}
	if cfg.Results == nil {
		fmt.Fprintln(stderr, "error: no results store is configured: add a results.storage block to the configuration, and kenshoo will keep a report of every run")
		return exitUsage
	}
	id, secret, missing := resultsCredentials(d.getenv)
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "error: set %s to read the results store\n", strings.Join(missing, " and "))
		return exitUsage
	}
	st, err := d.newResults(ctx, cfg.Results.Storage, id, secret)
	if err != nil {
		fmt.Fprintf(stderr, "error: connect to the results store: %v\n", err)
		return exitError
	}

	prefix := cfg.Results.Storage.Prefix
	l, err := st.Recent(ctx, prefix, ".json", *last)
	if err != nil {
		fmt.Fprintf(stderr, "error: list reports: %v\n", err)
		return exitError
	}

	var raws []json.RawMessage
	var reports []report.Report
	skipped := 0
	for _, o := range l.Newest {
		if o.Size > maxReportBytes {
			skipped++
			continue
		}
		var buf bytes.Buffer
		if err := st.Download(ctx, o.Key, &buf); err != nil {
			fmt.Fprintf(stderr, "error: read report %s: %v\n", o.Key, err)
			return exitError
		}
		if buf.Len() > maxReportBytes {
			skipped++
			continue
		}
		var rep report.Report
		if err := json.Unmarshal(buf.Bytes(), &rep); err != nil || rep.SchemaVersion < 1 || rep.State == "" {
			skipped++
			continue
		}
		raws = append(raws, json.RawMessage(bytes.TrimSpace(buf.Bytes())))
		reports = append(reports, rep)
	}
	if skipped > 0 {
		fmt.Fprintf(stderr, "warning: skipped %d object(s) under %q that are not reports\n", skipped, prefix)
	}

	if *format == formatJSON {
		if raws == nil {
			raws = []json.RawMessage{}
		}
		b, err := json.MarshalIndent(historyDocument{Kind: historyKind, SchemaVersion: historySchemaVersion, KenshooVersion: version, Reports: raws}, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "error: could not build the document: %v\n", err)
			return exitError
		}
		if _, err := stdout.Write(append(b, '\n')); err != nil {
			fmt.Fprintf(stderr, "warning: could not write the document to stdout: %v\n", err)
		}
		return exitVerified
	}
	writeHistoryText(stdout, prefix, reports)
	return exitVerified
}

// writeHistoryText prints one line per report, newest first. The reports come from a bucket, so
// nothing in them is printed as text: a state is shown only if kenshoo knows it, everything else
// is a number, and a report cannot put control characters on someone's terminal.
func writeHistoryText(w io.Writer, prefix string, reports []report.Report) {
	if len(reports) == 0 {
		fmt.Fprintf(w, "no reports yet under prefix %q\n", prefix)
		return
	}
	fmt.Fprintf(w, "%-20s  %-14s  %-4s  %-10s  %s\n", "STARTED", "STATE", "EXIT", "BACKUP AGE", "RESTORE")
	for _, r := range reports {
		age, restore := "-", "-"
		if r.Backup != nil {
			age = shortAge(r.Backup.AgeSeconds)
		}
		for _, s := range r.Steps {
			if s.Name == report.StepRestore {
				restore = formatTook(time.Duration(s.DurationMS) * time.Millisecond)
			}
		}
		fmt.Fprintf(w, "%-20s  %-14s  %-4d  %-10s  %s\n",
			time.Time(r.StartedAt).UTC().Format("2006-01-02T15:04:05Z"), knownState(r.State), r.ExitCode, age, restore)
	}
}

// knownState returns s when it is one of kenshoo's states, and "unknown" otherwise.
func knownState(s string) string {
	switch verify.State(s) {
	case verify.Verified, verify.RestoreFailed, verify.CheckFailed, verify.NoBackup, verify.Error:
		return s
	}
	return "unknown"
}

// shortAge writes an age in seconds as one number and one unit: 45s, 12m, 26h (up to 47h), 3d.
func shortAge(seconds int64) string {
	switch {
	case seconds < 0:
		return "-"
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm", seconds/60)
	case seconds < 48*3600: // a day-old backup reads better as 26h than as 1d
		return fmt.Sprintf("%dh", seconds/3600)
	default:
		return fmt.Sprintf("%dd", seconds/86400)
	}
}
