package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
)

const (
	formatText = "text"
	formatJSON = "json"
)

// emit writes the run's report where the flags say: to stdout with --format json, to a file with
// --report, or both. With neither it does nothing, so text mode is exactly what it was.
//
// It returns false only when the report could not be built. Then nothing is written anywhere,
// never half a document, and the caller turns the run into exit 1. A report that cannot be
// WRITTEN is different: that is a warning and the verdict stands, because losing the report
// must not hide or change what the backup check found.
func emit(rep *report.Report, format, path string, stdout, stderr io.Writer) bool {
	if format != formatJSON && path == "" {
		return true
	}
	b, err := rep.JSON()
	if err != nil {
		// The error never carries a value: report.Number keeps the text out of its message.
		fmt.Fprintf(stderr, "error: could not build the report: %v\n", err)
		return false
	}
	if format == formatJSON {
		if _, err := stdout.Write(b); err != nil {
			fmt.Fprintf(stderr, "warning: could not write the report to stdout: %v\n", err)
		}
	}
	if path != "" {
		if err := writeReportFile(path, b); err != nil {
			fmt.Fprintf(stderr, "warning: could not write the report to %s: %v\n", path, err)
		}
	}
	return true
}

// writeReportFile writes b to path. The file is created with mode 0600: a report names the
// backup and the checks, and is not for everyone on the machine. A symbolic link is refused, and
// so is anything that is not a regular file (a device, a named pipe), because writing there
// could overwrite something the person never meant. An existing regular file is replaced.
//
// The checks happen on the open file, not on the path before it, so nothing can be swapped in
// between the check and the write.
func writeReportFile(path string, b []byte) error {
	f, err := openReportFile(path)
	if err != nil {
		return err
	}
	// Not truncated at open: a file that turns out not to be a regular one must be left as it was.
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return errors.New("refusing to write: it is not a regular file")
	}
	// The open's 0600 applies only to a new file; an existing one keeps its mode unless it is set
	// here, on the open file and before anything is written.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

var errSymlink = errors.New("refusing to write: it is a symbolic link")
