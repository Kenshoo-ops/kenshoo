package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// withSourceKeys adds lines to the source section of the harness config.
func (h *harness) withSourceKeys(t *testing.T, lines string) {
	t.Helper()
	h.cfg = strings.Replace(wiringConfig, "  type: pg_dump\n", "  type: pg_dump\n"+lines, 1)
	if h.cfg == wiringConfig {
		t.Fatal("the source section of the test config was not found")
	}
}

type checkLine struct{ name, status, value string }

func checkLines(r *report.Report) []checkLine {
	var out []checkLine
	for _, c := range r.Checks {
		out = append(out, checkLine{c.Name, c.Status, string(c.Value)})
	}
	return out
}

func wantChecks(t *testing.T, r *report.Report, want ...checkLine) {
	t.Helper()
	got := checkLines(r)
	if len(got) != len(want) {
		t.Fatalf("checks = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("checks[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestBackupChecksAreOffUnlessConfigured(t *testing.T) {
	h := newHarness(t)
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r, checkLine{"users-not-empty", "pass", "123456789"})
}

func TestBackupAgePassesAndComesFirstInTheReport(t *testing.T) {
	h := newHarness(t) // the backup is 26h old
	h.withSourceKeys(t, "  max_age: 27h\n")
	code, out, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r,
		checkLine{"backup-age", "pass", "93600"},
		checkLine{"users-not-empty", "pass", "123456789"})
	if r.Checks[0].Expect != "<= 27h0m0s" {
		t.Errorf("expect = %q, want %q", r.Checks[0].Expect, "<= 27h0m0s")
	}
	contains(t, "stdout", out, "backup-age")
}

func TestAStaleBackupFailsTheRunButStillRestoresAndRunsTheDataChecks(t *testing.T) {
	h := newHarness(t) // 26h old
	h.withSourceKeys(t, "  max_age: 25h\n")
	code, out, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 6, "check_failed", "")
	wantChecks(t, r,
		checkLine{"backup-age", "fail", "93600"},
		checkLine{"users-not-empty", "pass", "123456789"})
	if h.fr.restores != 1 {
		t.Errorf("restores = %d, want 1: a stale backup is still restored, so one report shows everything", h.fr.restores)
	}
	contains(t, "stdout", out, "verdict: check_failed")
}

// The age the report states for the backup and the value of the backup-age check are one
// reading of the clock, so they cannot disagree.
func TestTheReportedBackupAgeIsTheBackupAgeCheckValue(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  max_age: 100h\n")
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantBackup(t, r)
	if string(r.Checks[0].Value) != "93600" {
		t.Errorf("backup-age value = %s, want 93600, the report's age_seconds", r.Checks[0].Value)
	}
}

func TestBackupSizePassesAgainstThePreviousBackup(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  min_size_ratio: 0.8\n")
	h.mem.Put("my-app/older.dump", make([]byte, 5000), reportUploaded.Add(-24*time.Hour))
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r,
		checkLine{"backup-size", "pass", "4096"},
		checkLine{"users-not-empty", "pass", "123456789"})
}

func TestABackupThatShrankFailsTheRun(t *testing.T) {
	h := newHarness(t) // newest is 4096 bytes
	h.withSourceKeys(t, "  min_size_ratio: 0.8\n")
	h.mem.Put("my-app/older.dump", make([]byte, 6000), reportUploaded.Add(-24*time.Hour)) // 4096 < 0.8 x 6000
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 6, "check_failed", "")
	wantChecks(t, r,
		checkLine{"backup-size", "fail", "4096"},
		checkLine{"users-not-empty", "pass", "123456789"})
}

// Only the previous backup counts, not every older one: the size is compared with the backup
// just before the newest, whatever the bucket held before that.
func TestBackupSizeComparesWithTheSecondNewestNotTheLargest(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  min_size_ratio: 0.8\n")
	h.mem.Put("my-app/huge-and-old.dump", make([]byte, 100000), reportUploaded.Add(-72*time.Hour))
	h.mem.Put("my-app/previous.dump", make([]byte, 4000), reportUploaded.Add(-24*time.Hour))
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r,
		checkLine{"backup-size", "pass", "4096"},
		checkLine{"users-not-empty", "pass", "123456789"})
}

func TestBackupSizeIsSkippedWhenThereIsOnlyOneBackupAndTheRunStillPasses(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  min_size_ratio: 0.8\n")
	code, out, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r,
		checkLine{"backup-size", "skip", "4096"},
		checkLine{"users-not-empty", "pass", "123456789"})
	contains(t, "stdout", out, "skip  backup-size", "only one backup")
}

func TestBothBackupChecksRunAgeFirst(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  max_age: 27h\n  min_size_ratio: 0.8\n")
	h.mem.Put("my-app/older.dump", make([]byte, 4096), reportUploaded.Add(-24*time.Hour))
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r,
		checkLine{"backup-age", "pass", "93600"},
		checkLine{"backup-size", "pass", "4096"},
		checkLine{"users-not-empty", "pass", "123456789"})
}

// A run whose restore fails is a bad backup, whatever the backup-level checks said.
func TestARestoreFailureOutranksTheBackupChecks(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  max_age: 1h\n")
	h.fr.restoreErr = restorer.ErrRestoreFailed
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 5, "restore_failed", "")
	if len(r.Checks) != 0 {
		t.Errorf("checks = %+v, want none: they are reported after a restore that worked", r.Checks)
	}
}

func TestAnEmptyBucketIsNoBackupAndNothingIsDownloadedOrProvisioned(t *testing.T) {
	h := newHarness(t)
	h.mem = storage.NewMemStore()
	h.store = h.mem
	code, _, errOut := h.run(context.Background(), t)
	wantReport(t, h, code, 4, "no_backup", "")
	contains(t, "stderr", errOut, `no backup found under prefix "my-app/"`)
	if h.fr.fetches != 0 || h.provisions != 0 {
		t.Errorf("fetches = %d, provisions = %d, want 0 and 0", h.fr.fetches, h.provisions)
	}
}

// failingList is a store that cannot be listed.
type failingList struct {
	storage.Store
	err error
}

func (f failingList) Recent(context.Context, string, string, int) (storage.Listing, error) {
	return storage.Listing{}, f.err
}

func TestABucketThatCannotBeListedIsKenshooNotJudging(t *testing.T) {
	h := newHarness(t)
	h.store = failingList{Store: h.mem, err: errors.New("access denied")}
	code, _, errOut := h.run(context.Background(), t)
	wantReport(t, h, code, 1, "error", "")
	contains(t, "stderr", errOut, "error: list backups: access denied")
	if h.fr.fetches != 0 || h.provisions != 0 {
		t.Errorf("fetches = %d, provisions = %d, want 0 and 0", h.fr.fetches, h.provisions)
	}
}

// uploadsAfterListing is a store that receives an upload right after every listing, the way a
// bucket does while a backup job runs alongside kenshoo.
type uploadsAfterListing struct {
	*storage.MemStore
	after func(*storage.MemStore)
}

func (u uploadsAfterListing) Recent(ctx context.Context, prefix, suffix string, n int) (storage.Listing, error) {
	l, err := u.MemStore.Recent(ctx, prefix, suffix, n)
	u.after(u.MemStore)
	return l, err
}

// captureRestorer is the real pg_dump Fetch with a Restore that records the bytes it was given.
type captureRestorer struct {
	restorer.Restorer
	got string
	art restorer.Artifact
}

func (c *captureRestorer) Restore(_ context.Context, a restorer.Artifact, _ restorer.Target) error {
	b, err := os.ReadFile(a.Path)
	c.got, c.art = string(b), a
	return err
}

func realFetch(t *testing.T) *captureRestorer {
	t.Helper()
	rs, err := restorer.New("pg_dump")
	if err != nil {
		t.Fatal(err)
	}
	return &captureRestorer{Restorer: rs}
}

// The race the single listing exists for: a newer backup lands between the listing and the
// download. The run must restore, and report, the backup its checks judged.
func TestABackupUploadedDuringTheRunDoesNotChangeWhatIsJudgedAndRestored(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  max_age: 27h\n  min_size_ratio: 0.8\n")
	h.mem.Put(backupKey, []byte("judged backup"), reportUploaded)
	h.mem.Put("my-app/previous.dump", []byte("previous backup!"), reportUploaded.Add(-24*time.Hour))
	h.store = uploadsAfterListing{MemStore: h.mem, after: func(m *storage.MemStore) {
		m.Put("my-app/uploaded-meanwhile.dump", []byte("this one was never judged"), reportT0.Add(-time.Minute))
	}}
	rs := realFetch(t)
	h.rs = rs

	code, _, errOut := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	if rs.got != "judged backup" {
		t.Errorf("restored %q, want %q: the object the checks judged", rs.got, "judged backup")
	}
	if r.Backup.Name != "backup.dump" || r.Backup.SizeBytes != int64(len("judged backup")) {
		t.Errorf("report backup = %+v, want the judged one (backup.dump, %d bytes)", *r.Backup, len("judged backup"))
	}
	wantChecks(t, r,
		checkLine{"backup-age", "pass", "93600"},
		checkLine{"backup-size", "pass", "13"},
		checkLine{"users-not-empty", "pass", "123456789"})
	if errOut != "" && strings.Contains(errOut, "error") {
		t.Errorf("stderr = %q", errOut)
	}
}

// An object replaced under the same key after the listing no longer has the listed size. The
// download notices, and kenshoo says it could not judge instead of restoring unjudged bytes.
func TestAnObjectReplacedAfterTheListingIsKenshooNotJudging(t *testing.T) {
	for name, replacement := range map[string]string{"larger": "a much longer replacement object", "smaller": "x"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.mem.Put(backupKey, []byte("0123456789"), reportUploaded)
			h.store = uploadsAfterListing{MemStore: h.mem, after: func(m *storage.MemStore) {
				m.Put(backupKey, []byte(replacement), reportT0)
			}}
			rs := realFetch(t)
			h.rs = rs

			code, _, errOut := h.run(context.Background(), t)
			wantReport(t, h, code, 1, "error", "")
			contains(t, "stderr", errOut, "error: fetch backup: ")
			if rs.got != "" || h.provisions != 0 {
				t.Errorf("restored %q, provisions = %d: nothing may be restored after a fetch error", rs.got, h.provisions)
			}
		})
	}
}

func TestAnObjectDeletedAfterTheListingIsKenshooNotJudging(t *testing.T) {
	h := newHarness(t)
	listing, _ := h.mem.Recent(context.Background(), "my-app/", "", 1)
	gone := listing.Newest[0]
	h.mem = storage.NewMemStore() // the object is no longer there when the download asks for it
	h.store = fixedListing{Store: h.mem, l: storage.Listing{Count: 1, Newest: []storage.Object{gone}}}
	h.rs = realFetch(t)

	code, _, errOut := h.run(context.Background(), t)
	wantReport(t, h, code, 1, "error", "")
	contains(t, "stderr", errOut, "error: fetch backup: ")
}

// fixedListing answers every listing with l.
type fixedListing struct {
	storage.Store
	l storage.Listing
}

func (f fixedListing) Recent(context.Context, string, string, int) (storage.Listing, error) {
	return f.l, nil
}

// With a clock that moves on every reading, two readings would give two different ages. The age
// in the report and the backup-age value must still be the same number: they share one reading.
func TestTheReportedAgeAndTheCheckValueShareOneClockReading(t *testing.T) {
	h := newHarness(t)
	h.withSourceKeys(t, "  max_age: 100h\n")
	tick := 0
	h.now = func() time.Time {
		tick++
		return reportT0.Add(time.Duration(tick) * 7 * time.Second)
	}
	code, _, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	age := h.rep.Backup.AgeSeconds
	if got := string(h.rep.Checks[0].Value); got != strconv.FormatInt(age, 10) {
		t.Errorf("backup-age value = %s, report age_seconds = %d: they must be one reading", got, age)
	}
	if age == 93600 {
		t.Errorf("age_seconds = %d: the test clock did not move", age)
	}
}

// builtinConfig replaces the checks of the harness config with the given YAML list items.
func (h *harness) withChecks(t *testing.T, checks string) {
	t.Helper()
	i := strings.Index(wiringConfig, "checks:")
	if i < 0 {
		t.Fatal("the test config has no checks section")
	}
	h.cfg = wiringConfig[:i] + "checks:\n" + checks
}

func TestABuiltinCheckRunsWithItsOwnQueryAndIsReportedByName(t *testing.T) {
	h := newHarness(t)
	h.db.scalar = "0"
	h.withChecks(t, "  - builtin: no_empty_tables\n    ignore: [audit_log]\n")
	code, out, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantChecks(t, r, checkLine{"no_empty_tables", "pass", "0"})
	if r.Checks[0].Expect != "= 0" {
		t.Errorf("expect = %q, want = 0", r.Checks[0].Expect)
	}
	if len(h.db.queries) != 1 || !strings.Contains(h.db.queries[0], "c.relname <> 'audit_log'") {
		t.Errorf("queries = %q, want the built-in query with the ignore list", h.db.queries)
	}
	contains(t, "stdout", out, "no_empty_tables")
}

func TestABuiltinCheckThatFindsEmptyTablesFailsTheRunWithoutNamingThem(t *testing.T) {
	h := newHarness(t)
	h.db.scalar = "4"
	h.withChecks(t, "  - builtin: no_empty_tables\n    ignore: [audit_log]\n")
	code, out, errOut := h.run(context.Background(), t)
	r := wantReport(t, h, code, 6, "check_failed", "")
	wantChecks(t, r, checkLine{"no_empty_tables", "fail", "4"})
	contains(t, "stdout", out, "4 table(s) have no rows")
	if strings.Contains(out+errOut, "audit_log") {
		t.Errorf("the output names a table:\n%s%s", out, errOut)
	}
}
