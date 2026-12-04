package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// scriptedClock is a clock that only moves when a test moves it, so every duration is exact.
type scriptedClock struct{ t time.Time }

func (c *scriptedClock) Now() time.Time          { return c.t }
func (c *scriptedClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// timedHarness is a harness whose fakes take known amounts of time: fetch 1.5s, provision 300ms,
// preflight 200ms, restore 4m12s, and 40ms per query.
func timedHarness(t *testing.T) (*harness, *scriptedClock) {
	t.Helper()
	h := reportHarness(t)
	clock := &scriptedClock{t: reportT0}
	h.now = clock.Now
	h.fr.onFetch = func() { clock.Advance(1500 * time.Millisecond) }
	h.onProvision = func() { clock.Advance(300 * time.Millisecond) }
	h.db.onQuery = func() { clock.Advance(40 * time.Millisecond) }
	h.fr.restoreFn = func(context.Context) error {
		h.fr.target.Phase(restorer.PhasePreflight)
		clock.Advance(200 * time.Millisecond)
		h.fr.target.Phase(restorer.PhaseRestore)
		clock.Advance(4*time.Minute + 12*time.Second)
		return nil
	}
	return h, clock
}

func stepsOf(rep *report.Report) []report.Step { return rep.Steps }

func wantSteps(t *testing.T, got []report.Step, want ...report.Step) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("steps = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("step %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestStepsAreMeasuredAroundTheRightCalls(t *testing.T) {
	h, _ := timedHarness(t)
	code, _, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	wantSteps(t, stepsOf(h.rep),
		report.Step{Name: report.StepFetch, DurationMS: 1500},
		report.Step{Name: report.StepProvision, DurationMS: 300},
		report.Step{Name: report.StepPreflight, DurationMS: 200},
		report.Step{Name: report.StepRestore, DurationMS: 252000},
		report.Step{Name: report.StepChecks, DurationMS: 40},
	)
	if len(h.rep.Checks) != 1 || h.rep.Checks[0].DurationMS != 40 {
		t.Errorf("checks = %+v, want one check that took 40ms", h.rep.Checks)
	}
}

func TestEachCheckHasItsOwnDurationAndTheStepHoldsTheirSum(t *testing.T) {
	h, _ := timedHarness(t)
	h.cfg = strings.Replace(wiringConfig, `    expect: "> 0"`, `    expect: "> 0"
  - name: orders-not-empty
    sql: "SELECT count(*) FROM orders"
    expect: "> 0"`, 1)
	code, _, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if len(h.rep.Checks) != 2 || h.rep.Checks[0].DurationMS != 40 || h.rep.Checks[1].DurationMS != 40 {
		t.Fatalf("checks = %+v, want two checks of 40ms each", h.rep.Checks)
	}
	if last := h.rep.Steps[len(h.rep.Steps)-1]; last.Name != report.StepChecks || last.DurationMS != 80 {
		t.Errorf("last step = %+v, want checks at 80ms (the two checks together)", last)
	}
}

func TestStepsWhenARunEndsEarly(t *testing.T) {
	fetch := report.Step{Name: report.StepFetch, DurationMS: 1500}
	provision := report.Step{Name: report.StepProvision, DurationMS: 300}
	preflight := report.Step{Name: report.StepPreflight, DurationMS: 200}
	restore := report.Step{Name: report.StepRestore, DurationMS: 252000}
	checks := report.Step{Name: report.StepChecks, DurationMS: 40}

	// Each case changes what the timed fakes do, then says which steps the report must list.
	for _, tt := range []struct {
		name  string
		setup func(h *harness, clock *scriptedClock)
		code  int
		want  []report.Step
	}{
		{"usage, nothing ran", func(h *harness, _ *scriptedClock) { h.noAdminDSN = true }, 2, nil},
		{"fetch failed", func(h *harness, _ *scriptedClock) { h.fr.fetchErr = errors.New("down") }, 1, []report.Step{fetch}},
		{"no backup", func(h *harness, _ *scriptedClock) { h.fr.fetchErr = fmt.Errorf("find: %w", storage.ErrNoBackup) }, 4, []report.Step{fetch}},
		{"provision failed", func(h *harness, _ *scriptedClock) { h.provisionErr = errors.New("no") }, 1, []report.Step{fetch, provision}},
		{"wrong server major", func(h *harness, _ *scriptedClock) { h.db.major = 15 }, 1, []report.Step{fetch, provision}},
		{"not implemented", func(h *harness, _ *scriptedClock) {
			h.fr.restoreFn = nil
			h.fr.restoreErr = restorer.ErrNotImplemented
		}, 3, []report.Step{fetch, provision}},
		{"preflight refused the backup", func(h *harness, clock *scriptedClock) {
			h.fr.restoreFn = func(context.Context) error {
				h.fr.target.Phase(restorer.PhasePreflight)
				clock.Advance(200 * time.Millisecond)
				return &restorer.PreflightError{Reason: restorer.ReasonExtensionUnavailable, Detail: "d"}
			}
		}, 1, []report.Step{fetch, provision, preflight}},
		{"restore failed", func(h *harness, _ *scriptedClock) {
			timed := h.fr.restoreFn
			h.fr.restoreFn = func(c context.Context) error {
				_ = timed(c) // announces both phases and takes their time
				return fmt.Errorf("exit 1: %w", restorer.ErrRestoreFailed)
			}
		}, 5, []report.Step{fetch, provision, preflight, restore}},
		{"a check failed", func(h *harness, _ *scriptedClock) { h.db.scalar = "0" }, 6, []report.Step{fetch, provision, preflight, restore, checks}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, clock := timedHarness(t)
			tt.setup(h, clock)
			code, _, _ := h.run(context.Background(), t)
			if code != tt.code {
				t.Fatalf("exit code = %d, want %d", code, tt.code)
			}
			if h.rep.Steps == nil {
				t.Fatal("steps is nil, want a list")
			}
			wantSteps(t, h.rep.Steps, tt.want...)
		})
	}
}

// A timeout or a signal cuts a step short: it is still listed, with the time up to the stop.
func TestAStepCutOffByTheTimeoutKeepsItsTime(t *testing.T) {
	h, clock := timedHarness(t)
	h.cfg = strings.Replace(wiringConfig, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1)
	h.fr.restoreFn = func(c context.Context) error {
		h.fr.target.Phase(restorer.PhasePreflight)
		clock.Advance(200 * time.Millisecond)
		h.fr.target.Phase(restorer.PhaseRestore)
		<-c.Done()
		clock.Advance(7 * time.Second)
		return c.Err()
	}
	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second) // safety net only
	defer cancel()
	code, _, _ := h.run(parent, t)
	if code != 1 || h.rep.Reason != report.ReasonTimeout {
		t.Fatalf("code %d, reason %q; want exit 1 and timeout", code, h.rep.Reason)
	}
	wantSteps(t, h.rep.Steps,
		report.Step{Name: report.StepFetch, DurationMS: 1500},
		report.Step{Name: report.StepProvision, DurationMS: 300},
		report.Step{Name: report.StepPreflight, DurationMS: 200},
		report.Step{Name: report.StepRestore, DurationMS: 7000},
	)
}

// A restorer with no preflight never announces a phase: its whole restore is one step.
func TestARestorerWithoutPhasesIsOneRestoreStep(t *testing.T) {
	h, clock := timedHarness(t)
	h.fr.restoreFn = func(context.Context) error { clock.Advance(3 * time.Second); return nil }
	code, stdout, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	wantSteps(t, h.rep.Steps,
		report.Step{Name: report.StepFetch, DurationMS: 1500},
		report.Step{Name: report.StepProvision, DurationMS: 300},
		report.Step{Name: report.StepRestore, DurationMS: 3000},
		report.Step{Name: report.StepChecks, DurationMS: 40},
	)
	contains(t, "stdout", stdout, "restore took 3s")
}

func TestARunPrintsHowLongTheRestoreTook(t *testing.T) {
	h, _ := timedHarness(t)
	code, stdout, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	contains(t, "stdout", stdout, "restore took 4m12s")
	// The line comes right after the restore and before the checks.
	if i, j, k := strings.Index(stdout, "restored backup"), strings.Index(stdout, "restore took"), strings.Index(stdout, "pass  users-not-empty"); !(i < j && j < k) {
		t.Errorf("lines are out of order (%d, %d, %d):\n%s", i, j, k, stdout)
	}
}

func TestTheRestoreLineGoesToStderrInJSONMode(t *testing.T) {
	h, _ := timedHarness(t)
	h.args = []string{"--format", "json"}
	_, stdout, stderr := h.run(context.Background(), t)
	contains(t, "stderr", stderr, "restore took 4m12s")
	decodeOne(t, "stdout", stdout) // stdout is still the report and nothing else
}

func TestAFastRestoreIsShownInMilliseconds(t *testing.T) {
	h, clock := timedHarness(t)
	h.fr.restoreFn = func(context.Context) error {
		h.fr.target.Phase(restorer.PhaseRestore)
		clock.Advance(850 * time.Millisecond)
		return nil
	}
	_, stdout, _ := h.run(context.Background(), t)
	contains(t, "stdout", stdout, "restore took 850ms")
}

// A restore that did not work says nothing about how long recovery takes.
func TestNoRestoreLineWhenTheRestoreDidNotWork(t *testing.T) {
	for name, restoreErr := range map[string]error{
		"bad backup":    fmt.Errorf("exit 1: %w", restorer.ErrRestoreFailed),
		"cannot judge":  errors.New("pg_restore not found"),
		"preflight":     &restorer.PreflightError{Reason: restorer.ReasonExtensionUnavailable, Detail: "d"},
		"not available": restorer.ErrNotImplemented,
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := timedHarness(t)
			h.fr.restoreFn = func(context.Context) error {
				h.fr.target.Phase(restorer.PhaseRestore)
				return restoreErr
			}
			_, stdout, stderr := h.run(context.Background(), t)
			if strings.Contains(stdout+stderr, "restore took") {
				t.Errorf("a restore line was printed for a failed restore:\n%s%s", stdout, stderr)
			}
		})
	}
}

// A clock that steps backwards (an NTP correction) must not put a negative time in a report.
func TestNoNegativeDurationsWhenTheClockGoesBackwards(t *testing.T) {
	h, clock := timedHarness(t)
	h.fr.onFetch = func() { clock.Advance(-time.Hour) }
	h.db.onQuery = func() { clock.Advance(-time.Minute) }
	h.run(context.Background(), t)
	for _, s := range h.rep.Steps {
		if s.DurationMS < 0 {
			t.Errorf("step %+v has a negative duration", s)
		}
	}
	for _, c := range h.rep.Checks {
		if c.DurationMS < 0 {
			t.Errorf("check %+v has a negative duration", c)
		}
	}
}

func TestTheReportHasTheSameStepNamesAsTheRestorerPhases(t *testing.T) {
	if restorer.PhasePreflight != report.StepPreflight || restorer.PhaseRestore != report.StepRestore {
		t.Errorf("restorer phases (%q, %q) differ from report steps (%q, %q)",
			restorer.PhasePreflight, restorer.PhaseRestore, report.StepPreflight, report.StepRestore)
	}
}

func TestFormatTook(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{0, "0ms"},
		{850 * time.Millisecond, "850ms"},
		{999 * time.Millisecond, "999ms"},
		{time.Second, "1s"},
		{1499 * time.Millisecond, "1s"},
		{1500 * time.Millisecond, "2s"},
		{4*time.Minute + 12*time.Second, "4m12s"},
		{time.Hour + 2*time.Minute + 3*time.Second, "1h2m3s"},
	} {
		if got := formatTook(tt.d); got != tt.want {
			t.Errorf("formatTook(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestStepTimerStepsNeitherOverlapNorLeaveGaps(t *testing.T) {
	clock := &scriptedClock{t: reportT0}
	st := newStepTimer(clock.Now)
	st.begin("a")
	clock.Advance(100 * time.Millisecond)
	st.begin("b") // closes a at this very instant and opens b
	clock.Advance(50 * time.Millisecond)
	st.end()
	st.end() // closing twice records nothing more
	wantSteps(t, st.steps, report.Step{Name: "a", DurationMS: 100}, report.Step{Name: "b", DurationMS: 50})
}

func TestStepTimerDurationOfAMissingStep(t *testing.T) {
	st := newStepTimer(time.Now)
	if _, ok := st.duration(report.StepRestore); ok {
		t.Error("duration reported a step that never ran")
	}
}
