package restorer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const (
	// maxListLine bounds one line of `pg_restore --list` output. A longer line is skipped
	// whole, so a hostile table name cannot grow memory.
	maxListLine = 4096
	// maxExtensions bounds how many EXTENSION entries are kept.
	maxExtensions = 256
)

var (
	// The header lines look like ";     Dumped by pg_dump version: 16.16 (Debian ...)".
	dumpedByRe = regexp.MustCompile(`^;\s+Dumped by pg_dump version: (\d+)`)
	// A TOC line looks like "2; 3079 16403 EXTENSION - vector ". Anchoring on the type means
	// "COMMENT - EXTENSION vector" and table names never match.
	extensionRe = regexp.MustCompile(`^\d+; \d+ \d+ EXTENSION - (\S+)`)
)

// archiveInfo is everything kenshoo keeps from `pg_restore --list`: nothing else is stored.
type archiveInfo struct {
	// DumpedByMajor is the major version of the pg_dump that wrote the archive, or 0 when the
	// header is missing or unreadable. 0 means "unknown": the version rule is skipped.
	DumpedByMajor int
	// Extensions are the names of the EXTENSION entries, in archive order.
	Extensions []string
}

// listParser reads `pg_restore --list` stdout as it streams in. It keeps the dump's major
// version and the extension names, and throws every other line away unread, so table names
// and anything else in the archive's table of contents are never stored.
type listParser struct {
	line     []byte
	overflow bool
	info     archiveInfo
}

func (l *listParser) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if room := maxListLine - len(l.line); len(chunk) <= room {
			l.line = append(l.line, chunk...)
		} else {
			l.line = append(l.line, chunk[:room]...)
			l.overflow = true
		}
		if i < 0 {
			break
		}
		l.endLine()
		p = p[i+1:]
	}
	return n, nil
}

func (l *listParser) endLine() {
	if !l.overflow {
		l.handle(string(l.line))
	}
	l.line = l.line[:0]
	l.overflow = false
}

func (l *listParser) handle(s string) {
	if l.info.DumpedByMajor == 0 {
		if m := dumpedByRe.FindStringSubmatch(s); m != nil {
			if major, err := strconv.Atoi(m[1]); err == nil {
				l.info.DumpedByMajor = major
			}
			return
		}
	}
	if m := extensionRe.FindStringSubmatch(s); m != nil && len(l.info.Extensions) < maxExtensions {
		l.info.Extensions = append(l.info.Extensions, m[1])
	}
}

// Info returns what was parsed. Call it once the command has finished: it also reads a last
// line that had no trailing newline.
func (l *listParser) Info() archiveInfo {
	if len(l.line) > 0 {
		l.endLine()
	}
	return l.info
}

const (
	// ReasonDumpNewerThanServer: the backup needs a newer PostgreSQL than kenshoo has here.
	ReasonDumpNewerThanServer = "dump_newer_than_server"
	// ReasonUnreadableArchive: pg_restore could not even read the archive's table of contents.
	ReasonUnreadableArchive = "unreadable_archive"
	// ReasonExtensionUnavailable: the backup needs an extension the throwaway server does not have.
	ReasonExtensionUnavailable = "extension_unavailable"
	// ReasonExtensionNeedsSuperuser: the extension needs a superuser, and the restore role is not one.
	ReasonExtensionNeedsSuperuser = "extension_needs_superuser"
)

// PreflightError is a problem found before pg_restore ran. BadBackup says whose fault it is:
// true means the backup (exit 5, like a failed restore), false means this environment
// (exit 1, kenshoo could not judge). Detail never contains pg_restore output.
type PreflightError struct {
	Reason    string
	Detail    string
	BadBackup bool
}

func (e *PreflightError) Error() string { return e.Detail }

// Is makes a bad-backup preflight error count as ErrRestoreFailed, so verify.Decide
// treats it like a failed restore without knowing about this type.
func (e *PreflightError) Is(target error) bool { return e.BadBackup && target == ErrRestoreFailed }

// unsupportedVersionRe matches pg_restore's complaint about an archive format newer than it
// knows. Only a plausible format version counts (major 1): garbage bytes after the PGDMP magic
// print something like (-1.-1), and that is a corrupt file, not a newer pg_dump.
var unsupportedVersionRe = regexp.MustCompile(`unsupported version \(1\.\d{1,2}[).]`)

// listEnv is the environment for `pg_restore --list`: the same allow-list as the restore
// but no connection variables, because --list never connects. LC_ALL=C keeps pg_restore's
// messages in English, so the "unsupported version" check does not depend on the locale.
func listEnv(base []string) []string {
	env := make([]string, 0, len(childEnvKeys)+1)
	for _, kv := range base {
		if key, _, ok := strings.Cut(kv, "="); ok && childEnvKeys[key] {
			env = append(env, kv)
		}
	}
	return append(env, "LC_ALL=C")
}

// preflight asks the archive, before restoring, whether this environment can restore it.
// `pg_restore --list` reads only the table of contents, never table data.
func (pgDump) preflight(ctx context.Context, run listRunner, a Artifact, t Target) error {
	if a.Path == "" {
		return errors.New("pg_restore: artifact has no file")
	}
	if err := checkArchive(a.Path); err != nil {
		return err
	}
	var p listParser
	stderr, err := run(ctx, "pg_restore", []string{"--list", a.Path}, listEnv(os.Environ()), &p)
	if err != nil {
		return classifyList(ctx, err, stderr)
	}
	info := p.Info()
	if t.ServerMajor > 0 && info.DumpedByMajor > t.ServerMajor {
		return &PreflightError{
			Reason: ReasonDumpNewerThanServer,
			Detail: fmt.Sprintf("the backup was made by pg_dump %d but the throwaway server runs PostgreSQL %d: use a server image of version %d or newer",
				info.DumpedByMajor, t.ServerMajor, info.DumpedByMajor),
		}
	}
	if t.Extensions == nil {
		return nil
	}
	for _, name := range info.Extensions {
		installed, available, needsSuperuser, err := t.Extensions.ExtensionStatus(ctx, name)
		if err != nil {
			return fmt.Errorf("check extension %q on the throwaway server: %w", name, err)
		}
		switch {
		case installed:
			// Already in the target database (it came from template1): the restore's
			// CREATE EXTENSION IF NOT EXISTS does nothing, so there is nothing to refuse.
		case !available:
			return &PreflightError{
				Reason: ReasonExtensionUnavailable,
				Detail: fmt.Sprintf("the backup needs extension %q, which the throwaway server does not have: use a server image that includes it", name),
			}
		case needsSuperuser:
			return &PreflightError{
				Reason: ReasonExtensionNeedsSuperuser,
				Detail: fmt.Sprintf("the backup needs extension %q, which only a superuser can create and the restore role is not one: install it in the server's template1", name),
			}
		}
	}
	return nil
}

// classifyList decides whose fault a failed `pg_restore --list` was. stderr is only
// inspected, never copied into the error: it is not printed.
func classifyList(ctx context.Context, err error, stderr string) error {
	if ctx.Err() != nil {
		return fmt.Errorf("pg_restore --list: %w", ctx.Err())
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return fmt.Errorf("run pg_restore --list: %w", err)
	}
	if unsupportedVersionRe.MatchString(stderr) {
		return &PreflightError{
			Reason: ReasonDumpNewerThanServer,
			Detail: "the backup's archive format is newer than this image's pg_restore can read: use a kenshoo image with newer PostgreSQL client tools",
		}
	}
	return &PreflightError{
		Reason:    ReasonUnreadableArchive,
		Detail:    fmt.Sprintf("pg_restore --list could not read the archive (exit status %d)", exitErr.ExitCode()),
		BadBackup: true,
	}
}
