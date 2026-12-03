package restorer

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type extState struct{ installed, available, needsSuperuser bool }

// fakeProber answers from a table and records which extensions were asked about, in order.
type fakeProber struct {
	states map[string]extState
	err    error
	asked  []string
}

func (f *fakeProber) ExtensionStatus(_ context.Context, name string) (bool, bool, bool, error) {
	f.asked = append(f.asked, name)
	if f.err != nil {
		return false, false, false, f.err
	}
	s := f.states[name]
	return s.installed, s.available, s.needsSuperuser, nil
}

func listWithExtensions(major string, names ...string) string {
	out := ";     Dumped by pg_dump version: " + major + "\n"
	for i, n := range names {
		out += string(rune('1'+i)) + "; 3079 16403 EXTENSION - " + n + " \n"
	}
	return out
}

func runPreflight(t *testing.T, list string, p ExtensionProber) error {
	t.Helper()
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	return (pgDump{}).preflight(context.Background(), fakeList(&rec, list, "", nil), a, Target{ServerMajor: 16, Extensions: p})
}

func TestPreflightExtensionRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  extState
		reason string // "" means the preflight passes
	}{
		{"available and trusted", extState{available: true}, ""},
		{"already installed", extState{installed: true, available: true}, ""},
		{"installed even though not trusted", extState{installed: true, available: true, needsSuperuser: true}, ""},
		{"installed but not listed as available", extState{installed: true}, ""},
		{"missing from the server", extState{}, ReasonExtensionUnavailable},
		{"needs a superuser", extState{available: true, needsSuperuser: true}, ReasonExtensionNeedsSuperuser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakeProber{states: map[string]extState{"postgis": tc.state}}
			err := runPreflight(t, listWithExtensions("16.4", "postgis"), p)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("preflight = %v, want nil", err)
				}
				return
			}
			var pe *PreflightError
			if !errors.As(err, &pe) || pe.Reason != tc.reason {
				t.Fatalf("error = %v, want reason %q", err, tc.reason)
			}
			if errors.Is(err, ErrRestoreFailed) {
				t.Error("an environment problem must not count as a bad backup (that is exit 5)")
			}
			if !strings.Contains(err.Error(), `"postgis"`) {
				t.Errorf("message should name the extension, quoted: %v", err)
			}
		})
	}
}

func TestPreflightChecksEveryExtensionInOrder(t *testing.T) {
	p := &fakeProber{states: map[string]extState{
		"pgcrypto": {available: true},
		"postgis":  {},
		"vector":   {available: true, needsSuperuser: true},
	}}
	err := runPreflight(t, listWithExtensions("16.4", "pgcrypto", "postgis", "vector"), p)
	var pe *PreflightError
	if !errors.As(err, &pe) || pe.Reason != ReasonExtensionUnavailable || !strings.Contains(err.Error(), `"postgis"`) {
		t.Fatalf("error = %v, want %q for postgis", err, ReasonExtensionUnavailable)
	}
	if got := strings.Join(p.asked, ","); got != "pgcrypto,postgis" {
		t.Errorf("asked %q, want it to stop at the first problem: pgcrypto,postgis", got)
	}
}

func TestPreflightSkipsExtensionQuestionsWhenThereIsNothingToAsk(t *testing.T) {
	p := &fakeProber{}
	if err := runPreflight(t, listWithExtensions("16.4"), p); err != nil {
		t.Fatal(err)
	}
	if len(p.asked) != 0 {
		t.Errorf("asked about %q in an archive with no extensions", p.asked)
	}
	// No prober at all: the extension check is off, and the run goes on to the restore.
	if err := runPreflight(t, listWithExtensions("16.4", "postgis"), nil); err != nil {
		t.Errorf("preflight without a prober = %v, want nil", err)
	}
}

func TestPreflightVersionRuleComesBeforeTheExtensionRule(t *testing.T) {
	p := &fakeProber{states: map[string]extState{"postgis": {}}}
	err := runPreflight(t, listWithExtensions("17.2", "postgis"), p)
	var pe *PreflightError
	if !errors.As(err, &pe) || pe.Reason != ReasonDumpNewerThanServer {
		t.Fatalf("error = %v, want %q first", err, ReasonDumpNewerThanServer)
	}
	if len(p.asked) != 0 {
		t.Errorf("asked about %q although the dump is too new", p.asked)
	}
}

func TestPreflightProbeFailureIsNotABadBackup(t *testing.T) {
	p := &fakeProber{err: errors.New("SQLSTATE 28000")}
	err := runPreflight(t, listWithExtensions("16.4", "postgis"), p)
	if err == nil {
		t.Fatal("expected an error")
	}
	var pe *PreflightError
	if errors.Is(err, ErrRestoreFailed) || errors.As(err, &pe) {
		t.Errorf("error = %v: a failed lookup is kenshoo's problem, not a verdict on the backup", err)
	}
	if !strings.Contains(err.Error(), "SQLSTATE 28000") {
		t.Errorf("error lost the cause: %v", err)
	}
}

func TestPreflightQuotesTheExtensionName(t *testing.T) {
	p := &fakeProber{states: map[string]extState{`a"b`: {}}}
	err := runPreflight(t, listWithExtensions("16.4", `a"b`), p)
	if err == nil || !strings.Contains(err.Error(), `"a\"b"`) {
		t.Errorf("error = %v, want the name quoted with %%q", err)
	}
}

// pg_restore says "unsupported version (1.99)" for a newer format. Garbage bytes after the
// PGDMP magic print a nonsense version instead, and that is a corrupt file.
func TestPreflightOnlyAPlausibleFormatVersionIsNewerThanWeKnow(t *testing.T) {
	for _, tc := range []struct {
		stderr string
		newer  bool
	}{
		{"pg_restore: error: unsupported version (1.16) in file header", true},
		{"pg_restore: error: unsupported version (1.99) in file header", true},
		{"pg_restore: error: unsupported version (-1.-1) in file header", false},
		{"pg_restore: error: unsupported version (255.255) in file header", false},
		{"pg_restore: error: could not read from input file: end of file", false},
	} {
		var rec listCall
		a := writeTestArchive(t, "PGDMP")
		err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", tc.stderr, realExitError(t, "1")), a, Target{ServerMajor: 16})
		var pe *PreflightError
		if !errors.As(err, &pe) {
			t.Fatalf("%q: error = %v, want a *PreflightError", tc.stderr, err)
		}
		if tc.newer && (pe.Reason != ReasonDumpNewerThanServer || errors.Is(err, ErrRestoreFailed)) {
			t.Errorf("%q: got reason %q, want an environment problem %q", tc.stderr, pe.Reason, ReasonDumpNewerThanServer)
		}
		if !tc.newer && (pe.Reason != ReasonUnreadableArchive || !errors.Is(err, ErrRestoreFailed)) {
			t.Errorf("%q: got reason %q, want a bad backup %q", tc.stderr, pe.Reason, ReasonUnreadableArchive)
		}
	}
}
