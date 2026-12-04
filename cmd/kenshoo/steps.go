package main

import (
	"fmt"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
)

// stepTimer measures the steps of one run with the run's clock (deps.now), so a test with a fake
// clock gets exact durations. At most one step is open at a time: beginning a step closes the
// previous one at the same instant, so the steps never overlap and leave no gap.
type stepTimer struct {
	now   func() time.Time
	steps []report.Step
	open  string
	start time.Time
}

func newStepTimer(now func() time.Time) *stepTimer {
	return &stepTimer{now: now, steps: []report.Step{}}
}

// begin closes the open step, if any, and opens name.
func (s *stepTimer) begin(name string) {
	t := s.now()
	s.closeAt(t)
	s.open, s.start = name, t
}

// end closes the open step, if any. A step that was cut off still gets the time up to now.
func (s *stepTimer) end() {
	if s.open != "" {
		s.closeAt(s.now())
	}
}

// span records a step that was not opened with begin, from the given start until now.
func (s *stepTimer) span(name string, from time.Time) {
	s.steps = append(s.steps, report.Step{Name: name, DurationMS: millis(s.now().Sub(from))})
}

func (s *stepTimer) closeAt(t time.Time) {
	if s.open == "" {
		return
	}
	s.steps = append(s.steps, report.Step{Name: s.open, DurationMS: millis(t.Sub(s.start))})
	s.open = ""
}

// duration returns how long the named step took, as recorded.
func (s *stepTimer) duration(name string) (time.Duration, bool) {
	for _, st := range s.steps {
		if st.Name == name {
			return time.Duration(st.DurationMS) * time.Millisecond, true
		}
	}
	return 0, false
}

// millis is a duration in whole milliseconds, truncated, never negative: a clock that steps
// backwards must not put a negative time in a report.
func millis(d time.Duration) int64 {
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

// formatTook writes a duration for the line "restore took ...": whole seconds from one second
// up (4m12s), milliseconds below it (850ms), so a fast restore does not read as "0s".
func formatTook(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return d.Round(time.Second).String()
}
