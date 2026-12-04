package restorer

import (
	"context"
	"errors"
	"testing"
)

// phaseLog records the phases a restore reports and what had run when each was reported.
type phaseLog struct {
	names       []string
	listsBefore []int
	runsBefore  []int
}

func watch(log *phaseLog, list *listCall, run *recorded) func(string) {
	return func(name string) {
		log.names = append(log.names, name)
		log.listsBefore = append(log.listsBefore, list.calls)
		log.runsBefore = append(log.runsBefore, run.calls)
	}
}

func TestRestoreReportsThePreflightThenTheRestore(t *testing.T) {
	var (
		log  phaseLog
		list listCall
		run  recorded
	)
	a := writeTestArchive(t, "PGDMP-rest-of-archive")
	target := Target{DSN: testDSN, ServerMajor: 16, Phase: watch(&log, &list, &run)}

	err := (pgDump{}).restoreWith(context.Background(), fakeList(&list, headerFor("16.4"), "", nil), recordingRunner(&run, "", nil), a, target)
	if err != nil {
		t.Fatal(err)
	}

	if len(log.names) != 2 || log.names[0] != PhasePreflight || log.names[1] != PhaseRestore {
		t.Fatalf("phases = %v, want [%s %s]", log.names, PhasePreflight, PhaseRestore)
	}
	// "preflight" is announced before anything ran; "restore" after the archive was listed and
	// before pg_restore started. Timing depends on exactly this order.
	if log.listsBefore[0] != 0 || log.runsBefore[0] != 0 {
		t.Errorf("preflight announced after work had begun: lists %d, runs %d", log.listsBefore[0], log.runsBefore[0])
	}
	if log.listsBefore[1] != 1 || log.runsBefore[1] != 0 {
		t.Errorf("restore announced at lists %d, runs %d; want 1 and 0", log.listsBefore[1], log.runsBefore[1])
	}
}

func TestAFailedPreflightNeverReportsTheRestorePhase(t *testing.T) {
	var (
		log  phaseLog
		list listCall
		run  recorded
	)
	a := writeTestArchive(t, "PGDMP-rest-of-archive")
	target := Target{DSN: testDSN, ServerMajor: 16, Phase: watch(&log, &list, &run)}

	// A dump made by pg_dump 17 cannot go into a 16 server: the preflight stops here.
	err := (pgDump{}).restoreWith(context.Background(), fakeList(&list, headerFor("17.2"), "", nil), recordingRunner(&run, "", nil), a, target)

	var pe *PreflightError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want a PreflightError", err)
	}
	if len(log.names) != 1 || log.names[0] != PhasePreflight {
		t.Errorf("phases = %v, want only [%s]", log.names, PhasePreflight)
	}
	if run.calls != 0 {
		t.Errorf("pg_restore ran %d times after a failed preflight", run.calls)
	}
}

func TestRestoreWorksWithoutAPhaseCallback(t *testing.T) {
	var (
		list listCall
		run  recorded
	)
	a := writeTestArchive(t, "PGDMP-rest-of-archive")
	err := (pgDump{}).restoreWith(context.Background(), fakeList(&list, headerFor("16.4"), "", nil), recordingRunner(&run, "", nil), a, Target{DSN: testDSN, ServerMajor: 16})
	if err != nil || run.calls != 1 {
		t.Errorf("err = %v, pg_restore calls = %d; want a normal restore", err, run.calls)
	}
}
