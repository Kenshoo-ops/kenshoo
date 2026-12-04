package check

import (
	"context"
	"testing"
	"time"
)

// clockCheck moves a fake clock forward by cost when it runs, like a check that takes that long.
type clockCheck struct {
	name  string
	clock *fakeClock
	cost  time.Duration
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func (c clockCheck) Name() string { return c.name }
func (c clockCheck) Run(context.Context, Querier) Result {
	c.clock.t = c.clock.t.Add(c.cost)
	return Result{Status: Pass}
}

func TestRunAllTimesEachCheckWithTheGivenClock(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	checks := []Check{
		clockCheck{"a", clock, 40 * time.Millisecond},
		clockCheck{"b", clock, 2 * time.Second},
	}
	results := RunAll(context.Background(), nil, checks, clock.now)
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0].Duration != 40*time.Millisecond || results[1].Duration != 2*time.Second {
		t.Errorf("durations = %v, %v; want 40ms and 2s, each its own check's time", results[0].Duration, results[1].Duration)
	}
}
