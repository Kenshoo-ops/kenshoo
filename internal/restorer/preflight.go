package restorer

import (
	"bytes"
	"regexp"
	"strconv"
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
