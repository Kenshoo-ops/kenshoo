package restorer

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// realList is the output of `pg_restore --list` on a PostgreSQL 16.16 archive, header and a
// few TOC lines, captured from a real run.
const realList = `;
; Archive created at 2026-12-02 14:15:30 UTC
;     dbname: src2
;     TOC Entries: 8
;     Compression: gzip
;     Dump Version: 1.15-0
;     Format: CUSTOM
;     Integer: 4 bytes
;     Offset: 8 bytes
;     Dumped from database version: 16.16 (Debian 16.16-1.pgdg12+1)
;     Dumped by pg_dump version: 16.16 (Debian 16.16-1.pgdg12+1)
;
;
; Selected TOC Entries:
;
2; 3079 16403 EXTENSION - vector 
3593; 0 0 COMMENT - EXTENSION vector 
216; 1259 16731 TABLE public t postgres
3586; 0 16731 TABLE DATA public t postgres
`

func parseAll(t *testing.T, s string) archiveInfo {
	t.Helper()
	var p listParser
	if _, err := p.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	return p.Info()
}

func TestListParserRealOutput(t *testing.T) {
	got := parseAll(t, realList)
	if got.DumpedByMajor != 16 {
		t.Errorf("DumpedByMajor = %d, want 16", got.DumpedByMajor)
	}
	if want := []string{"vector"}; !slices.Equal(got.Extensions, want) {
		t.Errorf("Extensions = %q, want %q (the COMMENT line must not count)", got.Extensions, want)
	}
}

func TestListParserSameResultWhenFedOneByteAtATime(t *testing.T) {
	var p listParser
	for i := 0; i < len(realList); i++ {
		p.Write([]byte{realList[i]})
	}
	got := p.Info()
	if got.DumpedByMajor != 16 || !slices.Equal(got.Extensions, []string{"vector"}) {
		t.Errorf("chunked parse = %+v", got)
	}
}

func TestListParserMajorVersions(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"16.16 (Debian 16.16-1.pgdg12+1)", 16},
		{"18beta1", 18},
		{"17.2", 17},
		{"9.6.24", 9},
		{"abc", 0},
		{"", 0},
		{"99999999999999999999", 0},
	} {
		got := parseAll(t, ";     Dumped by pg_dump version: "+tc.value+"\n")
		if got.DumpedByMajor != tc.want {
			t.Errorf("%q: DumpedByMajor = %d, want %d", tc.value, got.DumpedByMajor, tc.want)
		}
	}
	if got := parseAll(t, "2; 3079 16403 EXTENSION - vector \n"); got.DumpedByMajor != 0 {
		t.Errorf("no header: DumpedByMajor = %d, want 0 (unknown)", got.DumpedByMajor)
	}
}

func TestListParserFirstHeaderWins(t *testing.T) {
	in := ";     Dumped by pg_dump version: 16.1\n;     Dumped by pg_dump version: 99.0\n"
	if got := parseAll(t, in); got.DumpedByMajor != 16 {
		t.Errorf("DumpedByMajor = %d, want 16: a later line must not override the header", got.DumpedByMajor)
	}
}

func TestListParserReadsLastLineWithoutNewline(t *testing.T) {
	got := parseAll(t, "2; 3079 16403 EXTENSION - pgcrypto ")
	if !slices.Equal(got.Extensions, []string{"pgcrypto"}) {
		t.Errorf("Extensions = %q, want [pgcrypto]", got.Extensions)
	}
}

func TestListParserNeverKeepsOtherLines(t *testing.T) {
	in := realList +
		"217; 1259 16740 TABLE public customer_secrets_zq9 postgres\n" +
		"3587; 0 16740 TABLE DATA public customer_secrets_zq9 postgres\n"
	got := fmt.Sprintf("%+v", parseAll(t, in))
	for _, bad := range []string{"customer_secrets_zq9", "TABLE", "postgres", "src2"} {
		if strings.Contains(got, bad) {
			t.Errorf("parsed info %q contains %q, which must never be kept", got, bad)
		}
	}
}

func TestListParserSkipsOverlongLines(t *testing.T) {
	in := "5; 1 2 EXTENSION - evil" + strings.Repeat("a", 3*maxListLine) + "\n2; 3079 16403 EXTENSION - vector \n"
	got := parseAll(t, in)
	if !slices.Equal(got.Extensions, []string{"vector"}) {
		t.Errorf("Extensions = %q, want only [vector]: an overlong line must be skipped whole", got.Extensions)
	}
}

func TestListParserCapsExtensions(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxExtensions+50; i++ {
		fmt.Fprintf(&b, "%d; 1 2 EXTENSION - ext%d \n", i, i)
	}
	if got := parseAll(t, b.String()); len(got.Extensions) != maxExtensions {
		t.Errorf("kept %d extensions, want exactly %d", len(got.Extensions), maxExtensions)
	}
}
