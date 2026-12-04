package doctor

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

var clock = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// spyStore is a real in-memory store that remembers what it was asked and counts downloads.
type spyStore struct {
	*storage.MemStore
	downloads            int
	gotPrefix, gotSuffix string
	listErr              error
}

func (s *spyStore) Recent(ctx context.Context, prefix, suffix string, n int) (storage.Listing, error) {
	s.gotPrefix, s.gotSuffix = prefix, suffix
	if s.listErr != nil {
		return storage.Listing{}, s.listErr
	}
	return s.MemStore.Recent(ctx, prefix, suffix, n)
}

func (s *spyStore) Download(context.Context, string, io.Writer) error {
	s.downloads++
	return errors.New("doctor must never download")
}

// world is a complete, healthy setup; a test breaks the one part it is about.
type world struct {
	in    Input
	p     Probes
	store *spyStore
}

func newWorld() *world {
	m := storage.NewMemStore()
	m.Put("app/old.dump", make([]byte, 10), clock.Add(-50*time.Hour))
	m.Put("app/new.dump", make([]byte, 1000), clock.Add(-3*time.Hour-12*time.Minute))
	m.Put("app/newest.dump.sha256", make([]byte, 5), clock.Add(-time.Minute)) // not a backup
	st := &spyStore{MemStore: m}
	w := &world{store: st}
	w.in = Input{
		Config: &config.Config{
			Source: config.Source{Storage: config.Storage{Prefix: "app/", Suffix: ".dump"}},
			Target: config.Target{Version: "16"},
		},
		AdminDSN:       "postgres://admin:hunter2@db.example/postgres",
		MinServerMajor: 13,
		Timeout:        time.Second,
	}
	w.p = Probes{
		Admin: func(context.Context, string) (pgdb.AdminInfo, error) {
			return pgdb.AdminInfo{ServerMajor: 16, Superuser: true, CreateDB: true, CreateRole: true}, nil
		},
		PgRestoreMajor: func(context.Context) (int, error) { return 16, nil },
		NewStore:       func(context.Context, config.Storage) (storage.Store, error) { return st, nil },
		TempDir:        func() string { return "/tmp" },
		FreeSpace:      func(string) (uint64, error) { return 1 << 30, nil },
		Now:            func() time.Time { return clock },
	}
	return w
}

func (w *world) run() []Result { return Run(context.Background(), w.in, w.p) }

func byName(t *testing.T, rs []Result, name string) Result {
	t.Helper()
	for _, r := range rs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no result named %q in %+v", name, rs)
	return Result{}
}

func wantStatus(t *testing.T, rs []Result, name string, want Status) Result {
	t.Helper()
	r := byName(t, rs, name)
	if r.Status != want {
		t.Errorf("%s = %s (%s), want %s", name, r.Status, r.Detail, want)
	}
	return r
}

func TestAHealthySetupPassesEveryCheckAndNeverDownloads(t *testing.T) {
	w := newWorld()
	rs := w.run()

	want := []string{CheckConfig, CheckAdminDB, CheckServerVersion, CheckPgRestore, CheckBucket, CheckDisk, CheckResults}
	if len(rs) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(rs), len(want), rs)
	}
	for i, name := range want {
		if rs[i].Name != name {
			t.Errorf("result %d is %q, want %q (the order is part of the output)", i, rs[i].Name, name)
		}
		if name == CheckResults {
			wantStatus(t, rs, name, Skip) // no results store in the healthy world: it is optional
			continue
		}
		wantStatus(t, rs, name, OK)
	}
	if got := ExitCode(rs); got != ExitOK {
		t.Errorf("exit code = %d, want %d", got, ExitOK)
	}
	if w.store.downloads != 0 {
		t.Errorf("doctor downloaded %d time(s); it must never download a backup", w.store.downloads)
	}
	if w.store.gotPrefix != "app/" || w.store.gotSuffix != ".dump" {
		t.Errorf("listed prefix %q suffix %q, want app/ and .dump: the suffix must reach the store", w.store.gotPrefix, w.store.gotSuffix)
	}
	// The newest *backup* is new.dump; the newer .sha256 next to it must not win.
	if got := byName(t, rs, CheckBucket).Detail; got != `2 objects under prefix "app/" ending in ".dump"; newest is "app/new.dump", 1000 B, 3h 12m old` {
		t.Errorf("bucket detail = %q", got)
	}
}

func TestConfig(t *testing.T) {
	w := newWorld()
	w.in.Config = nil
	w.in.ConfigErr = errors.New("invalid config k.yaml:\ntarget.version must be a major version\n\x1b[31mfake line")
	rs := w.run()

	r := wantStatus(t, rs, CheckConfig, Fail)
	if strings.ContainsAny(r.Detail, "\n\r\x1b") {
		t.Errorf("detail must be one clean line, got %q", r.Detail)
	}
	if !strings.Contains(r.Detail, "target.version must be a major version") {
		t.Errorf("detail should carry the validation message, got %q", r.Detail)
	}
	if r.Fix == "" {
		t.Error("a fail needs a fix")
	}
	// What needs the configuration is skipped; what does not still runs.
	wantStatus(t, rs, CheckServerVersion, Skip)
	wantStatus(t, rs, CheckBucket, Skip)
	wantStatus(t, rs, CheckDisk, Skip)
	wantStatus(t, rs, CheckAdminDB, OK)
	wantStatus(t, rs, CheckPgRestore, OK)
	if ExitCode(rs) != ExitFail {
		t.Error("an invalid configuration must fail the run")
	}
}

func TestAdminDB(t *testing.T) {
	tests := []struct {
		name      string
		dsn       string
		info      pgdb.AdminInfo
		err       error
		want      Status
		detailHas []string
		connected bool // is the server version check able to run afterwards
	}{
		{"superuser", "x", pgdb.AdminInfo{ServerMajor: 16, Superuser: true}, nil, OK, []string{"superuser"}, true},
		{"createdb and createrole", "x", pgdb.AdminInfo{ServerMajor: 16, CreateDB: true, CreateRole: true}, nil, OK, []string{"CREATEDB and CREATEROLE"}, true},
		{"only createdb", "x", pgdb.AdminInfo{ServerMajor: 16, CreateDB: true}, nil, Fail, []string{"lacks CREATEROLE"}, true},
		{"only createrole", "x", pgdb.AdminInfo{ServerMajor: 16, CreateRole: true}, nil, Fail, []string{"lacks CREATEDB"}, true},
		{"neither", "x", pgdb.AdminInfo{ServerMajor: 16}, nil, Fail, []string{"lacks CREATEDB and CREATEROLE"}, true},
		{"dsn not set", "", pgdb.AdminInfo{}, nil, Fail, []string{"KENSHOO_ADMIN_DSN is not set"}, false},
		{"dsn not accepted", "x", pgdb.AdminInfo{}, pgdb.ErrInvalidDSN, Fail, []string{"not a DSN kenshoo accepts"}, false},
		{"cannot connect", "x", pgdb.AdminInfo{}, errors.New("failed to connect: password authentication failed for user admin (hunter2)"), Fail, []string{"could not connect"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			w.in.AdminDSN = tc.dsn
			w.p.Admin = func(context.Context, string) (pgdb.AdminInfo, error) { return tc.info, tc.err }
			rs := w.run()

			r := wantStatus(t, rs, CheckAdminDB, tc.want)
			for _, s := range tc.detailHas {
				if !strings.Contains(r.Detail, s) {
					t.Errorf("detail %q should contain %q", r.Detail, s)
				}
			}
			if tc.want == Fail && r.Fix == "" {
				t.Error("a fail needs a fix")
			}
			for _, res := range rs {
				if strings.Contains(res.Detail+res.Fix, "hunter2") {
					t.Errorf("%s leaked text from the database error: %+v", res.Name, res)
				}
			}
			sv := byName(t, rs, CheckServerVersion).Status
			if tc.connected && sv != OK {
				t.Errorf("server_version = %s, want ok: a role that lacks a privilege is still connected", sv)
			}
			if !tc.connected && sv != Skip {
				t.Errorf("server_version = %s, want skip: there is no server to ask", sv)
			}
		})
	}
}

func TestServerVersion(t *testing.T) {
	tests := []struct {
		name         string
		server, want int
		status       Status
	}{
		{"same", 16, 16, OK},
		{"server newer", 17, 16, Fail},
		{"server older", 15, 16, Fail},
		{"below the minimum, even when it matches", 12, 12, Fail},
		{"the oldest supported", 13, 13, OK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			w.in.Config.Target.Version = strconv.Itoa(tc.want)
			w.p.Admin = func(context.Context, string) (pgdb.AdminInfo, error) {
				return pgdb.AdminInfo{ServerMajor: tc.server, Superuser: true}, nil
			}
			rs := w.run()
			r := wantStatus(t, rs, CheckServerVersion, tc.status)
			if tc.status == Fail && r.Fix == "" {
				t.Error("a fail needs a fix")
			}
		})
	}
}

func TestPgRestore(t *testing.T) {
	tests := []struct {
		name   string
		major  int
		err    error
		status Status
		has    string
	}{
		{"matches", 16, nil, OK, "matches"},
		{"older than the server", 15, nil, Fail, "version 15 but the throwaway server runs PostgreSQL 16"},
		{"newer than the server", 17, nil, Fail, "version 17 but the throwaway server runs PostgreSQL 16"},
		{"missing", 0, ErrNotFound, Fail, "not found on PATH"},
		{"broken", 0, errors.New("exec: permission denied /secret/path"), Fail, "could not run"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			w.p.PgRestoreMajor = func(context.Context) (int, error) { return tc.major, tc.err }
			r := wantStatus(t, w.run(), CheckPgRestore, tc.status)
			if !strings.Contains(r.Detail, tc.has) {
				t.Errorf("detail %q should contain %q", r.Detail, tc.has)
			}
			if strings.Contains(r.Detail+r.Fix, "/secret/path") {
				t.Error("the error text of the command must not reach the result")
			}
			if tc.status == Fail && r.Fix == "" {
				t.Error("a fail needs a fix")
			}
		})
	}
}

func TestPgRestoreIsStillCheckedWhenTheServerCannotBeReached(t *testing.T) {
	w := newWorld()
	w.p.Admin = func(context.Context, string) (pgdb.AdminInfo, error) { return pgdb.AdminInfo{}, errors.New("down") }
	rs := w.run()
	r := wantStatus(t, rs, CheckPgRestore, OK)
	if !strings.Contains(r.Detail, "not compared") {
		t.Errorf("detail %q should say it was not compared with the server", r.Detail)
	}
	w.p.PgRestoreMajor = func(context.Context) (int, error) { return 0, ErrNotFound }
	wantStatus(t, w.run(), CheckPgRestore, Fail) // a missing tool is found even with no server
}

func TestBucket(t *testing.T) {
	t.Run("empty is a warning and the disk check has nothing to size", func(t *testing.T) {
		w := newWorld()
		w.in.Config.Source.Storage.Prefix = "nothing/"
		rs := w.run()
		wantStatus(t, rs, CheckBucket, Warn)
		if r := wantStatus(t, rs, CheckDisk, Skip); !strings.Contains(r.Detail, "no backup to size") {
			t.Errorf("disk detail = %q, want it to say there is no backup to size", r.Detail)
		}
		if ExitCode(rs) != ExitOK {
			t.Error("a warning alone must not fail the run")
		}
	})
	t.Run("a listing error fails and the text is not quoted", func(t *testing.T) {
		w := newWorld()
		w.store.listErr = errors.New("AccessDenied: key AKIASECRET at s3.example")
		rs := w.run()
		r := wantStatus(t, rs, CheckBucket, Fail)
		if strings.Contains(r.Detail+r.Fix, "AKIASECRET") {
			t.Error("the storage error text must not reach the result")
		}
		if d := wantStatus(t, rs, CheckDisk, Skip); !strings.Contains(d.Detail, "bucket could not be read") {
			t.Errorf("disk detail = %q, want it to say the bucket could not be read", d.Detail)
		}
		if ExitCode(rs) != ExitFail {
			t.Error("an unreachable bucket must fail the run")
		}
	})
	t.Run("a store that cannot be built fails", func(t *testing.T) {
		w := newWorld()
		w.p.NewStore = func(context.Context, config.Storage) (storage.Store, error) { return nil, errors.New("bad endpoint") }
		rs := w.run()
		wantStatus(t, rs, CheckBucket, Fail)
		wantStatus(t, rs, CheckDisk, Skip)
	})
	t.Run("one object is singular", func(t *testing.T) {
		w := newWorld()
		w.in.Config.Source.Storage.Prefix = "app/new"
		w.in.Config.Source.Storage.Suffix = ".dump"
		r := wantStatus(t, w.run(), CheckBucket, OK)
		if !strings.HasPrefix(r.Detail, "1 object ") {
			t.Errorf("detail = %q", r.Detail)
		}
	})
	t.Run("a store clock ahead of ours never gives a negative age", func(t *testing.T) {
		w := newWorld()
		w.p.Now = func() time.Time { return clock.Add(-30 * 24 * time.Hour) }
		r := wantStatus(t, w.run(), CheckBucket, OK)
		if !strings.Contains(r.Detail, "under 1m old") {
			t.Errorf("detail = %q", r.Detail)
		}
	})
}

func TestDiskCheckDirection(t *testing.T) {
	// The newest backup is 1000 bytes, so the check needs 1200.
	tests := []struct {
		name   string
		avail  uint64
		status Status
	}{
		{"plenty", 1 << 30, OK},
		{"exactly enough", 1200, OK},
		{"one byte short", 1199, Fail},
		{"only the backup's own size", 1000, Fail},
		{"nothing", 0, Fail},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			var asked string
			w.p.FreeSpace = func(dir string) (uint64, error) { asked = dir; return tc.avail, nil }
			w.p.TempDir = func() string { return "/scratch" }
			r := wantStatus(t, w.run(), CheckDisk, tc.status)
			if asked != "/scratch" {
				t.Errorf("free space was read for %q, want the temp directory /scratch", asked)
			}
			if tc.status == Fail && r.Fix == "" {
				t.Error("a fail needs a fix")
			}
			if tc.status == OK && !strings.Contains(r.Detail, "covers the temp directory only") {
				t.Errorf("the ok line must say what it does not cover, got %q", r.Detail)
			}
		})
	}
}

func TestDiskCheckErrors(t *testing.T) {
	w := newWorld()
	w.p.FreeSpace = func(string) (uint64, error) { return 0, ErrUnsupported }
	rs := w.run()
	wantStatus(t, rs, CheckDisk, Warn)
	if ExitCode(rs) != ExitOK {
		t.Error("an unsupported platform is a warning, not a failure")
	}

	w.p.FreeSpace = func(string) (uint64, error) { return 0, errors.New("statfs /secret: no such file") }
	r := wantStatus(t, w.run(), CheckDisk, Fail)
	if strings.Contains(r.Detail+r.Fix, "no such file") {
		t.Error("the error text must not reach the result")
	}
}

func TestNeeded(t *testing.T) {
	tests := []struct {
		size int64
		want uint64
	}{
		{-5, 0}, {0, 0}, {1, 2}, {5, 6}, {1000, 1200}, {1001, 1202}, {10 << 30, 12884901888},
	}
	for _, tc := range tests {
		if got := needed(tc.size); got != tc.want {
			t.Errorf("needed(%d) = %d, want %d", tc.size, got, tc.want)
		}
	}
}

func TestACheckThatTimesOutFailsInsteadOfHanging(t *testing.T) {
	w := newWorld()
	w.in.Timeout = 20 * time.Millisecond
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	w.p.Admin = func(ctx context.Context, _ string) (pgdb.AdminInfo, error) { return pgdb.AdminInfo{}, block(ctx) }
	w.p.PgRestoreMajor = func(ctx context.Context) (int, error) { return 0, block(ctx) }
	w.store.listErr = context.DeadlineExceeded // what a listing that ran out of time returns

	done := make(chan []Result, 1)
	go func() { done <- w.run() }()
	select {
	case rs := <-done:
		for _, name := range []string{CheckAdminDB, CheckPgRestore} {
			r := wantStatus(t, rs, name, Fail)
			if !strings.Contains(r.Detail, "timed out after 20ms") {
				t.Errorf("%s detail = %q, want it to say it timed out", name, r.Detail)
			}
		}
		wantStatus(t, rs, CheckBucket, Fail)
	case <-time.After(3 * time.Second):
		t.Fatal("doctor hung on a probe that never answers")
	}
}

func TestExitCodeIgnoresWarnAndSkipButNotFail(t *testing.T) {
	tests := []struct {
		name string
		rs   []Result
		want int
	}{
		{"all ok", []Result{{Status: OK}, {Status: OK}}, ExitOK},
		{"warn only", []Result{{Status: OK}, {Status: Warn}}, ExitOK},
		{"one fail among oks", []Result{{Status: OK}, {Status: Fail}, {Status: OK}}, ExitFail},
		{"fail and skip", []Result{{Status: Fail}, {Status: Skip}}, ExitFail},
		{"nothing", nil, ExitOK},
	}
	for _, tc := range tests {
		if got := ExitCode(tc.rs); got != tc.want {
			t.Errorf("%s: ExitCode = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestHumanUnits(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 << 20: "5.0 MiB", 3 << 30: "3.0 GiB", 2 << 40: "2.0 TiB"} {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[time.Duration]string{
		30 * time.Second: "under 1m", -time.Hour: "under 1m", 59 * time.Minute: "59m", time.Hour: "1h 0m",
		3*time.Hour + 12*time.Minute: "3h 12m", 24 * time.Hour: "1d 0h", 50*time.Hour + 30*time.Minute: "2d 2h",
	} {
		if got := humanAge(in); got != want {
			t.Errorf("humanAge(%v) = %q, want %q", in, got, want)
		}
	}
}

// resultsWorld is the healthy world with a results store configured.
func resultsWorld() (*world, *spyStore) {
	w := newWorld()
	w.in.Config.Results = &config.Results{Storage: config.Storage{Bucket: "kenshoo-results", Prefix: "runs/"}}
	rs := &spyStore{MemStore: storage.NewMemStore()}
	w.p.NewResults = func(context.Context, config.Storage) (storage.Store, error) { return rs, nil }
	return w, rs
}

func TestResults(t *testing.T) {
	t.Run("not configured is a skip that says it is optional", func(t *testing.T) {
		w := newWorld()
		r := wantStatus(t, w.run(), CheckResults, Skip)
		if !strings.Contains(r.Detail, "optional") {
			t.Errorf("detail = %q", r.Detail)
		}
	})
	t.Run("reachable and listable passes", func(t *testing.T) {
		w, rs := resultsWorld()
		r := wantStatus(t, w.run(), CheckResults, OK)
		if rs.gotPrefix != "runs/" || rs.gotSuffix != ".json" {
			t.Errorf("listed prefix %q suffix %q, want runs/ and .json", rs.gotPrefix, rs.gotSuffix)
		}
		if !strings.Contains(r.Detail, `"runs/"`) {
			t.Errorf("detail = %q", r.Detail)
		}
	})
	t.Run("a missing credential fails and names it", func(t *testing.T) {
		w, _ := resultsWorld()
		w.in.ResultsEnvMissing = []string{"KENSHOO_RESULTS_SECRET_ACCESS_KEY"}
		r := wantStatus(t, w.run(), CheckResults, Fail)
		if !strings.Contains(r.Detail, "KENSHOO_RESULTS_SECRET_ACCESS_KEY") || !strings.Contains(r.Detail, "exit 2") {
			t.Errorf("detail = %q", r.Detail)
		}
		if got := ExitCode(w.run()); got != ExitFail {
			t.Errorf("exit code = %d, want %d: a run would stop", got, ExitFail)
		}
	})
	t.Run("a store that cannot be listed is a warning, not a failure", func(t *testing.T) {
		w, rs := resultsWorld()
		rs.listErr = errors.New("AccessDenied for key AKIASECRET at s3.example")
		rs2 := w.run()
		r := wantStatus(t, rs2, CheckResults, Warn)
		if strings.Contains(r.Detail+r.Fix, "AKIASECRET") || strings.Contains(r.Detail+r.Fix, "s3.example") {
			t.Errorf("the result quotes the remote error: %+v", r)
		}
		if !strings.Contains(r.Fix, "write-only") {
			t.Errorf("fix = %q, want it to mention write-only credentials", r.Fix)
		}
		if got := ExitCode(rs2); got != ExitOK {
			t.Errorf("exit code = %d, want %d: a run does not depend on the results store", got, ExitOK)
		}
	})
	t.Run("a client that cannot be built fails", func(t *testing.T) {
		w, _ := resultsWorld()
		w.p.NewResults = func(context.Context, config.Storage) (storage.Store, error) { return nil, errors.New("bad") }
		wantStatus(t, w.run(), CheckResults, Fail)
	})
	t.Run("an invalid configuration is a skip", func(t *testing.T) {
		w := newWorld()
		w.in.Config, w.in.ConfigErr = nil, errors.New("invalid")
		wantStatus(t, w.run(), CheckResults, Skip)
	})
	t.Run("the check never writes or downloads", func(t *testing.T) {
		w, rs := resultsWorld()
		w.run()
		if rs.downloads != 0 || len(rs.Keys()) != 0 {
			t.Errorf("downloads = %d, keys = %v", rs.downloads, rs.Keys())
		}
	})
}
