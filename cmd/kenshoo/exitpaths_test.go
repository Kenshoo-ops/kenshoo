package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// How far a run got before it ended. Each stage is a call to one of the fakes.
const (
	reachedNothing   = iota // no fake was called
	reachedFetch            // Fetch was called
	reachedProvision        // the database was asked for
	reachedRestore          // Restore was called
)

// exitPath is one way a run can end, and everything that must hold when it does.
type exitPath struct {
	name string
	// setup changes the timed harness for this path. It returns the context of the run,
	// or nil for context.Background.
	setup   func(h *harness, clock *scriptedClock) context.Context
	code    int
	state   string
	reason  string
	reached int

	stdout, stderr       []string // text mode: what the output must contain
	notStdout, notStderr []string // text mode: what it must not contain

	checks      int    // how many checks the report lists
	checkStatus string // with one check: its status
	checkValue  string // with one check: its value

	steps     []report.Step // the steps of the report; nil when this path does not check them
	notStored bool          // the run ends before the results store is set up
	extra     func(t *testing.T, h *harness)
}

func ctxOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func exitPaths() []exitPath {
	fetch := report.Step{Name: report.StepFetch, DurationMS: 1500}
	provision := report.Step{Name: report.StepProvision, DurationMS: 300}
	preflight := report.Step{Name: report.StepPreflight, DurationMS: 200}
	restore := report.Step{Name: report.StepRestore, DurationMS: 252000}
	checks := report.Step{Name: report.StepChecks, DurationMS: 40}
	withTimeout := func(h *harness) {
		h.cfg = strings.Replace(h.cfg, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1)
	}

	return []exitPath{
		{
			name: "verified", code: 0, state: "verified", reached: reachedRestore,
			stdout: []string{"fetched backup backup.dump", "provisioned kenshoo_rec on PostgreSQL 16",
				"restored backup into kenshoo_rec", "users-not-empty: expected > 0", "verdict: verified"},
			notStdout: []string{"123456789"}, // a query result is never echoed
			checks:    1, checkStatus: "pass", checkValue: "123456789",
			steps: []report.Step{fetch, provision, preflight, restore, checks},
			extra: func(t *testing.T, h *harness) {
				want := report.Check{Name: "users-not-empty", Status: "pass", Value: "123456789", Expect: "> 0"}
				if h.rep.Checks[0] != want {
					t.Errorf("check = %+v, want %+v", h.rep.Checks[0], want)
				}
				if h.fr.target.DSN != h.db.DSN() {
					t.Errorf("restored into %q, want the provisioned database", h.fr.target.DSN)
				}
				if h.fr.target.ServerMajor != 16 {
					t.Errorf("Target.ServerMajor = %d, want 16", h.fr.target.ServerMajor)
				}
				if h.fr.target.Extensions == nil {
					t.Error("Target.Extensions is nil: the extension check would never run")
				}
			},
		},
		{
			name:  "check failed",
			setup: func(h *harness, _ *scriptedClock) context.Context { h.db.scalar = "0"; return nil },
			code:  6, state: "check_failed", reached: reachedRestore,
			stdout: []string{"verdict: check_failed"},
			checks: 1, checkStatus: "fail", checkValue: "0",
			steps: []report.Step{fetch, provision, preflight, restore, checks},
		},
		{
			// A check that could not run says nothing about the backup.
			name:  "check could not run",
			setup: func(h *harness, _ *scriptedClock) context.Context { h.db.queryErr = errors.New("boom"); return nil },
			code:  1, state: "error", reached: reachedRestore,
			stdout: []string{"query failed: boom", "verdict: error"},
			checks: 1, checkStatus: "error", checkValue: "",
		},
		{
			name: "restore failed",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				timed := h.fr.restoreFn
				h.fr.restoreFn = func(c context.Context) error {
					_ = timed(c) // announces both phases and takes their time
					return fmt.Errorf("pg_restore: %w", restorer.ErrRestoreFailed)
				}
				return nil
			},
			code: 5, state: "restore_failed", reached: reachedRestore,
			stderr:    []string{"backup could not be restored"},
			notStdout: []string{"verdict", "users-not-empty"}, // no check runs after a failed restore
			steps:     []report.Step{fetch, provision, preflight, restore},
		},
		{
			name: "restore broke for a reason that is not the backup",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.fr.restoreFn = nil
				h.fr.restoreErr = errors.New("pg_restore not found")
				return nil
			},
			code: 1, state: "error", reached: reachedRestore,
			stderr:    []string{"error: restore: pg_restore not found"},
			notStdout: []string{"verdict"},
		},
		{
			name: "not implemented",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.fr.restoreFn = nil
				h.fr.restoreErr = fmt.Errorf("pg_dump restore: %w", restorer.ErrNotImplemented)
				return nil
			},
			code: 3, state: "error", reason: report.ReasonNotImplemented, reached: reachedRestore,
			stderr: []string{"not implemented yet"},
			steps:  []report.Step{fetch, provision},
		},
		{
			// A wrong server version stops the run before the restore, and the report still
			// says which version was found.
			name:  "wrong server major",
			setup: func(h *harness, _ *scriptedClock) context.Context { h.db.major = 15; return nil },
			code:  1, state: "error", reached: reachedProvision,
			stderr: []string{"PostgreSQL 15", "target.version is 16", adminDSNEnv},
			steps:  []report.Step{fetch, provision},
		},
		{
			name: "no backup, the fetch finds none",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.fr.fetchErr = fmt.Errorf("list: %w", storage.ErrNoBackup)
				return nil
			},
			code: 4, state: "no_backup", reached: reachedFetch,
			stderr: []string{"no backup found"},
			steps:  []report.Step{fetch},
		},
		{
			name: "no backup, the bucket is empty",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.mem = storage.NewMemStore()
				h.store = h.mem
				return nil
			},
			code: 4, state: "no_backup", reached: reachedNothing,
			stderr: []string{"no backup found"},
		},
		{
			name: "the storage is broken",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.fr.fetchErr = errors.New("connection reset")
				return nil
			},
			code: 1, state: "error", reached: reachedFetch,
			stderr: []string{"fetch backup: connection reset"},
			steps:  []report.Step{fetch},
		},
		{
			name: "provision failed",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.provisionErr = errors.New("connect: refused")
				return nil
			},
			code: 1, state: "error", reached: reachedProvision,
			stderr: []string{"provision database: connect: refused"},
			steps:  []report.Step{fetch, provision},
		},
		{
			// A usage error stops the run before any work.
			name:  "no admin DSN",
			setup: func(h *harness, _ *scriptedClock) context.Context { h.noAdminDSN = true; return nil },
			code:  2, state: "error", reason: report.ReasonUsage, reached: reachedNothing,
			stderr: []string{adminDSNEnv},
			steps:  []report.Step{},
		},
		{
			name: "kenshoo cannot restore this backup here",
			setup: func(h *harness, clock *scriptedClock) context.Context {
				h.fr.restoreFn = func(context.Context) error {
					h.fr.target.Phase(restorer.PhasePreflight)
					clock.Advance(200 * time.Millisecond)
					return &restorer.PreflightError{
						Reason: restorer.ReasonExtensionUnavailable,
						Detail: `the backup needs extension "postgis", which the throwaway server does not have: use a server image that includes it`,
					}
				}
				return nil
			},
			code: 1, state: "error", reason: report.ReasonExtensionUnavailable, reached: reachedRestore,
			stderr:    []string{"cannot restore this backup here (extension_unavailable)", `extension "postgis"`},
			notStderr: []string{"hint: set"}, // the debug-output hint does not apply to a preflight problem
			notStdout: []string{"verdict"},
			steps:     []report.Step{fetch, provision, preflight},
		},
		{
			name: "unreadable archive",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				h.fr.restoreFn = nil
				h.fr.restoreErr = &restorer.PreflightError{
					Reason:    restorer.ReasonUnreadableArchive,
					Detail:    "pg_restore --list could not read the archive (exit status 1)",
					BadBackup: true,
				}
				return nil
			},
			code: 5, state: "restore_failed", reason: report.ReasonUnreadableArchive, reached: reachedRestore,
			stderr:    []string{"backup could not be restored (unreadable_archive)"},
			notStderr: []string{"hint: set"},
		},
		{
			name: "timeout",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				withTimeout(h)
				h.fr.restoreFn = func(c context.Context) error { <-c.Done(); return c.Err() }
				return nil
			},
			code: 1, state: "error", reason: report.ReasonTimeout, reached: reachedRestore,
			stderr: []string{"timed out after 50ms"},
		},
		{
			// A SIGTERM from Kubernetes arrives as a cancelled context in the middle of the restore.
			name: "interrupted",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				h.fr.restoreFn = func(c context.Context) error { cancel(); <-c.Done(); return c.Err() }
				return ctx
			},
			code: 1, state: "error", reason: report.ReasonInterrupted, reached: reachedRestore,
			stderr: []string{"error: restore:"},
		},
		{
			name: "interrupted while fetching",
			setup: func(h *harness, _ *scriptedClock) context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				h.fr.fetchErr = context.Canceled
				return ctx
			},
			code: 1, state: "error", reason: report.ReasonInterrupted, reached: reachedFetch,
		},
		{
			name:  "config cannot be loaded",
			setup: func(h *harness, _ *scriptedClock) context.Context { h.cfg = "not: [valid"; return nil },
			code:  1, state: "error", reached: reachedNothing,
			notStored: true,
		},
	}
}

// TestEveryExitPath runs every way a run can end twice.
//
// In text mode, with a clock that never moves, it checks the output, the cleanup and the report.
// In JSON mode, with a clock that the fakes move and a results store, it checks that stdout is one
// report, the steps the report lists, and the report that was stored.
func TestEveryExitPath(t *testing.T) {
	for _, tt := range exitPaths() {
		t.Run(tt.name+"/text", func(t *testing.T) {
			h, clock := timedHarness(t)
			h.now = func() time.Time { return reportT0 }
			ctx, cancel := context.WithTimeout(ctxOrBackground(tt.setupOn(h, clock)), 2*time.Second) // safety net only
			defer cancel()

			code, out, errOut := h.run(ctx, t)

			if code != tt.code {
				t.Fatalf("exit code = %d, want %d (stderr: %s)", code, tt.code, errOut)
			}
			contains(t, "stdout", out, tt.stdout...)
			contains(t, "stderr", errOut, tt.stderr...)
			lacks(t, "stdout", out, tt.notStdout...)
			lacks(t, "stderr", errOut, tt.notStderr...)
			tt.wantCalls(t, h)
			tt.wantTextReport(t, h, code)
			if tt.extra != nil {
				tt.extra(t, h)
			}
		})

		t.Run(tt.name+"/json", func(t *testing.T) {
			h, clock := timedHarness(t)
			h.withResults(t)
			h.args = []string{"--format", "json"}
			ctx, cancel := context.WithTimeout(ctxOrBackground(tt.setupOn(h, clock)), 2*time.Second) // safety net only
			defer cancel()

			code, out, _ := h.run(ctx, t)

			if code != tt.code {
				t.Fatalf("exit code = %d, want %d", code, tt.code)
			}
			r := decodeOne(t, "stdout", out)
			if r.ExitCode != code || r.State != tt.state {
				t.Errorf("stdout state/exit_code = %q/%d, want %q/%d", r.State, r.ExitCode, tt.state, code)
			}
			if h.rep.Steps == nil {
				t.Error("steps is nil, want a list")
			}
			if tt.steps != nil {
				wantSteps(t, h.rep.Steps, tt.steps...)
			}
			tt.wantStored(t, h)
		})
	}
}

func (tt exitPath) setupOn(h *harness, clock *scriptedClock) context.Context {
	if tt.setup == nil {
		return nil
	}
	return tt.setup(h, clock)
}

// wantCalls checks which fakes were called, and that whatever the run made was cleaned up.
func (tt exitPath) wantCalls(t *testing.T, h *harness) {
	t.Helper()
	calls := func(reached bool) int {
		if reached {
			return 1
		}
		return 0
	}
	if want := calls(tt.reached >= reachedFetch); h.fr.fetches != want {
		t.Errorf("fetches = %d, want %d", h.fr.fetches, want)
	}
	if want := calls(tt.reached >= reachedProvision); h.provisions != want {
		t.Errorf("provisions = %d, want %d", h.provisions, want)
	}
	if want := calls(tt.reached >= reachedRestore); h.fr.restores != want {
		t.Errorf("restores = %d, want %d", h.fr.restores, want)
	}
	// A database that was made is dropped once, with a context that is still alive: an ended
	// one would make the drop fail on the real server.
	if want := calls(tt.reached >= reachedProvision && h.provisionErr == nil); h.db.drops != want {
		t.Errorf("drops = %d, want %d", h.db.drops, want)
	}
	if h.db.dropCtxErr != nil {
		t.Errorf("Drop received an ended context (%v)", h.db.dropCtxErr)
	}
	if h.fr.artPath != "" {
		gone(t, h.fr.artPath)
	}
}

// wantTextReport checks the report of a text-mode run, whose clock never moves.
func (tt exitPath) wantTextReport(t *testing.T, h *harness, code int) {
	t.Helper()
	r := wantReport(t, h, code, tt.code, tt.state, tt.reason)
	fetched := h.fr.artPath != ""
	if (r.Backup != nil) != fetched {
		t.Errorf("backup present = %v, want %v", r.Backup != nil, fetched)
	}
	if fetched {
		wantBackup(t, r)
	}
	provisioned := tt.reached >= reachedProvision && h.provisionErr == nil
	if (r.Server != nil) != provisioned {
		t.Errorf("server present = %v, want %v", r.Server != nil, provisioned)
	}
	if provisioned && r.Server.Major != h.db.major {
		t.Errorf("server major = %d, want the one that was found (%d)", r.Server.Major, h.db.major)
	}
	if r.Checks == nil || len(r.Checks) != tt.checks {
		t.Fatalf("checks = %#v, want a list of %d", r.Checks, tt.checks)
	}
	if tt.checks == 1 && (r.Checks[0].Status != tt.checkStatus || r.Checks[0].Value != report.Number(tt.checkValue)) {
		t.Errorf("check = %+v, want status %q and value %q", r.Checks[0], tt.checkStatus, tt.checkValue)
	}
}

// wantStored checks that the results store holds this run's report, failures included: a
// verifier that stopped working should show in the history too.
func (tt exitPath) wantStored(t *testing.T, h *harness) {
	t.Helper()
	if tt.notStored {
		if keys := h.res.Keys(); len(keys) != 0 {
			t.Errorf("results store holds %v, want nothing", keys)
		}
		return
	}
	var rep report.Report
	got, _ := h.res.Data(h.onlyResultKey(t))
	if err := json.Unmarshal(got, &rep); err != nil {
		t.Fatalf("the stored report does not parse: %v\n%s", err, got)
	}
	if rep.State != tt.state || rep.Reason != tt.reason || rep.ExitCode != tt.code {
		t.Errorf("stored state/reason/exit = %q/%q/%d, want %q/%q/%d", rep.State, rep.Reason, rep.ExitCode, tt.state, tt.reason, tt.code)
	}
}

func lacks(t *testing.T, what, got string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(got, u) {
			t.Errorf("%s = %q, want it not to contain %q", what, got, u)
		}
	}
}
