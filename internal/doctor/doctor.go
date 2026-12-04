// Package doctor runs the read-only setup checks behind `kenshoo doctor`. It answers one
// question: if the scheduled run started now, would the setup stop it? It lists the bucket and
// asks the database a few questions, and never downloads or restores a backup.
//
// Nothing a check learns from a remote system is quoted in its result: a driver or SDK error
// can carry hostnames, request details or worse, so a result holds a fixed sentence and the fix.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// The checks, in the order they run. These names are part of the JSON document.
const (
	CheckConfig        = "config"
	CheckAdminDB       = "admin_db"
	CheckServerVersion = "server_version"
	CheckPgRestore     = "pg_restore"
	CheckBucket        = "bucket"
	CheckDisk          = "disk"
	CheckResults       = "results"
)

// Status is the outcome of one check.
type Status string

const (
	// OK means the check passed.
	OK Status = "ok"
	// Warn means something deserves a look but would not stop a run.
	Warn Status = "warn"
	// Fail means a run would be stopped by this.
	Fail Status = "fail"
	// Skip means the check could not run: the one it needs failed, or there was nothing to
	// check yet (no backup to size). A skip never hides a failure, because the check it waits
	// for reports its own.
	Skip Status = "skip"
)

// Exit codes of `kenshoo doctor`. They are the same numbers as the main command's "kenshoo could
// not judge" and "all good", so one contract covers both.
const (
	ExitOK   = 0
	ExitFail = 1
)

// Result is one check's outcome. Fix says what to do and is empty when nothing is needed.
type Result struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

// ErrNotFound is what PgRestoreMajor returns when there is no pg_restore on PATH.
var ErrNotFound = errors.New("pg_restore not found")

// ErrUnsupported is what FreeSpace returns on a platform that cannot tell.
var ErrUnsupported = errors.New("not supported on this platform")

// Probes is everything doctor takes from the outside world, so tests can replace it. There is
// deliberately no way to fetch or restore a backup in here.
type Probes struct {
	// Admin connects with the admin DSN and reads the server version and the role's attributes.
	Admin func(ctx context.Context, adminDSN string) (pgdb.AdminInfo, error)
	// PgRestoreMajor returns the major version of the pg_restore on PATH, or ErrNotFound.
	PgRestoreMajor func(ctx context.Context) (int, error)
	// NewStore builds the store the configuration points at. It does not list anything.
	NewStore func(ctx context.Context, s config.Storage) (storage.Store, error)
	// NewResults builds the results store client with the results credentials. It does not list
	// anything and never writes: doctor only reads.
	NewResults func(ctx context.Context, s config.Storage) (storage.Store, error)
	// TempDir is the directory a download would be written to.
	TempDir func() string
	// FreeSpace returns the bytes available to this process in dir, or ErrUnsupported.
	FreeSpace func(dir string) (uint64, error)
	// Now is the clock.
	Now func() time.Time
}

// Input is what a run of the checks starts from.
type Input struct {
	// Config is the loaded configuration. It is nil when the configuration is invalid, and then
	// ConfigErr says why.
	Config    *config.Config
	ConfigErr error
	// AdminDSN is the value of the admin DSN variable ("" when it is not set).
	AdminDSN string
	// ResultsEnvMissing names the results credential variables that are not set. It only matters
	// when the configuration has a results block.
	ResultsEnvMissing []string
	// MinServerMajor is the oldest PostgreSQL major kenshoo supports as the throwaway server.
	MinServerMajor int
	// Timeout bounds each check that talks to a remote system. Zero means 30 seconds.
	Timeout time.Duration
}

const defaultTimeout = 30 * time.Second

// Run executes every check in order and returns their results. A failed check never stops the
// others; a check that needs a failed one is skipped.
func Run(ctx context.Context, in Input, p Probes) []Result {
	if in.Timeout <= 0 {
		in.Timeout = defaultTimeout
	}
	r := &runner{ctx: ctx, in: in, p: p}
	r.config()
	r.adminDB()
	r.serverVersion()
	r.pgRestore()
	r.bucket()
	r.disk()
	r.resultsStore()
	return r.results
}

type runner struct {
	ctx     context.Context
	in      Input
	p       Probes
	results []Result

	connected bool
	admin     pgdb.AdminInfo
	newest    *storage.Object // set when the bucket check found a backup
}

func (r *runner) add(name string, s Status, detail, fix string) {
	r.results = append(r.results, Result{Name: name, Status: s, Detail: detail, Fix: fix})
}

// call starts one probe under the per-check timeout.
func (r *runner) call() (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.ctx, r.in.Timeout)
}

// why says in a few words why a probe did not finish, when the reason is the clock or a signal
// and not the remote system.
func (r *runner) why(ctx context.Context) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf("timed out after %s", r.in.Timeout)
	case ctx.Err() != nil:
		return "interrupted"
	}
	return ""
}

func (r *runner) config() {
	if r.in.ConfigErr != nil || r.in.Config == nil {
		msg := "the configuration could not be loaded"
		if r.in.ConfigErr != nil {
			msg = oneLine(r.in.ConfigErr.Error())
		}
		r.add(CheckConfig, Fail, msg, "correct the settings named above; `kenshoo --validate` checks the file without running anything")
		return
	}
	r.add(CheckConfig, OK, "configuration is valid", "")
}

func (r *runner) adminDB() {
	if r.in.AdminDSN == "" {
		r.add(CheckAdminDB, Fail, "KENSHOO_ADMIN_DSN is not set",
			"set KENSHOO_ADMIN_DSN to the DSN of a throwaway PostgreSQL server, for example postgres://user:password@host:5432/postgres")
		return
	}
	ctx, cancel := r.call()
	defer cancel()
	info, err := r.p.Admin(ctx, r.in.AdminDSN)
	switch {
	case errors.Is(err, pgdb.ErrInvalidDSN):
		r.add(CheckAdminDB, Fail, "KENSHOO_ADMIN_DSN is not a DSN kenshoo accepts",
			"use a postgres:// URL with a host; the only query parameter allowed is sslmode")
		return
	case err != nil:
		detail := "could not connect to the throwaway server"
		if w := r.why(ctx); w != "" {
			detail += ": " + w
		}
		r.add(CheckAdminDB, Fail, detail,
			"check that the server is running and reachable from here, and that the user and password in KENSHOO_ADMIN_DSN are right")
		return
	}
	r.connected, r.admin = true, info

	switch {
	case info.Superuser:
		r.add(CheckAdminDB, OK, "connected; the role is a superuser", "")
	case info.CreateDB && info.CreateRole:
		r.add(CheckAdminDB, OK, "connected; the role has CREATEDB and CREATEROLE", "")
	default:
		var missing []string
		if !info.CreateDB {
			missing = append(missing, "CREATEDB")
		}
		if !info.CreateRole {
			missing = append(missing, "CREATEROLE")
		}
		r.add(CheckAdminDB, Fail,
			"connected, but the role cannot create the throwaway database and role: it lacks "+strings.Join(missing, " and "),
			"use a superuser, or grant what is missing, for example ALTER ROLE <your admin role> CREATEDB CREATEROLE")
	}
}

func (r *runner) serverVersion() {
	switch {
	case r.in.Config == nil:
		r.add(CheckServerVersion, Skip, "skipped: the configuration is not valid", "")
		return
	case !r.connected:
		r.add(CheckServerVersion, Skip, "skipped: could not connect to the throwaway server", "")
		return
	}
	got := r.admin.ServerMajor
	want, _ := strconv.Atoi(r.in.Config.Target.Version) // config validation guarantees a clean integer
	switch {
	case got < r.in.MinServerMajor:
		r.add(CheckServerVersion, Fail,
			fmt.Sprintf("the throwaway server runs PostgreSQL %d, kenshoo needs %d or newer", got, r.in.MinServerMajor),
			fmt.Sprintf("point KENSHOO_ADMIN_DSN at a PostgreSQL %d server", want))
	case got != want:
		r.add(CheckServerVersion, Fail,
			fmt.Sprintf("the throwaway server runs PostgreSQL %d but target.version is %d", got, want),
			fmt.Sprintf("point KENSHOO_ADMIN_DSN at a PostgreSQL %d server, or set target.version to %d", want, got))
	default:
		r.add(CheckServerVersion, OK, fmt.Sprintf("PostgreSQL %d, as target.version says", got), "")
	}
}

func (r *runner) pgRestore() {
	ctx, cancel := r.call()
	defer cancel()
	got, err := r.p.PgRestoreMajor(ctx)
	switch {
	case errors.Is(err, ErrNotFound):
		r.add(CheckPgRestore, Fail, "pg_restore was not found on PATH",
			"install the PostgreSQL client tools, or run kenshoo from its container image, which ships pg_restore")
		return
	case err != nil:
		detail := "could not run pg_restore --version"
		if w := r.why(ctx); w != "" {
			detail += ": " + w
		}
		r.add(CheckPgRestore, Fail, detail, "check that the pg_restore on PATH is a working PostgreSQL client tool")
		return
	}
	switch {
	case !r.connected:
		r.add(CheckPgRestore, OK,
			fmt.Sprintf("pg_restore %d found; not compared with the server, which could not be reached", got), "")
	case got != r.admin.ServerMajor:
		r.add(CheckPgRestore, Fail,
			fmt.Sprintf("pg_restore is version %d but the throwaway server runs PostgreSQL %d", got, r.admin.ServerMajor),
			fmt.Sprintf("use the PostgreSQL %d client tools; the kenshoo container image ships matching ones", r.admin.ServerMajor))
	default:
		r.add(CheckPgRestore, OK, fmt.Sprintf("pg_restore %d matches the server", got), "")
	}
}

func (r *runner) bucket() {
	if r.in.Config == nil {
		r.add(CheckBucket, Skip, "skipped: the configuration is not valid", "")
		return
	}
	s := r.in.Config.Source.Storage
	ctx, cancel := r.call()
	defer cancel()

	const fixStorage = "check source.storage (endpoint, region, bucket, prefix), that AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set, and that they may list the prefix"
	store, err := r.p.NewStore(ctx, s)
	if err != nil {
		r.add(CheckBucket, Fail, "could not set up the storage client", fixStorage)
		return
	}
	l, err := store.Recent(ctx, s.Prefix, s.Suffix, 1)
	if err != nil {
		detail := "could not list the bucket"
		if w := r.why(ctx); w != "" {
			detail += ": " + w
		}
		r.add(CheckBucket, Fail, detail, fixStorage)
		return
	}
	where := fmt.Sprintf("under prefix %q", s.Prefix)
	if s.Suffix != "" {
		where += fmt.Sprintf(" ending in %q", s.Suffix)
	}
	if l.Count == 0 || len(l.Newest) == 0 {
		r.add(CheckBucket, Warn, "the bucket is reachable but holds no backup "+where,
			"run your backup job once, or check source.storage.prefix and suffix; kenshoo exits 4 until a backup exists")
		return
	}
	o := l.Newest[0]
	r.newest = &o
	age := r.p.Now().Sub(o.LastModified) // negative when the store's clock is ahead: humanAge shows that as "under 1m"
	noun := "objects"
	if l.Count == 1 {
		noun = "object"
	}
	r.add(CheckBucket, OK, fmt.Sprintf("%d %s %s; newest is %q, %s, %s old",
		l.Count, noun, where, o.Key, humanBytes(o.Size), humanAge(age)), "")
}

// needed is the free space a download of the given size asks for: the size plus 20 percent,
// rounded up, so never less than 1.2 times the size.
func needed(size int64) uint64 {
	if size <= 0 {
		return 0
	}
	s := uint64(size)
	return s + (s+4)/5
}

func (r *runner) disk() {
	switch {
	case r.in.Config == nil:
		r.add(CheckDisk, Skip, "skipped: the configuration is not valid", "")
		return
	case r.newest == nil && r.bucketFailed():
		r.add(CheckDisk, Skip, "skipped: the bucket could not be read", "")
		return
	case r.newest == nil:
		r.add(CheckDisk, Skip, "skipped: there is no backup to size", "")
		return
	}
	dir := r.p.TempDir()
	avail, err := r.p.FreeSpace(dir)
	need := needed(r.newest.Size)
	switch {
	case errors.Is(err, ErrUnsupported):
		r.add(CheckDisk, Warn, "free space cannot be read on this platform",
			fmt.Sprintf("make sure the temp directory has room for the newest backup (%s) plus 20%%", humanBytes(r.newest.Size)))
	case err != nil:
		r.add(CheckDisk, Fail, fmt.Sprintf("could not read the free space of %q", dir),
			"check that the temp directory exists and is readable; set TMPDIR to another directory if needed")
	case avail < need:
		r.add(CheckDisk, Fail,
			fmt.Sprintf("the temp directory %q has %s free but needs %s (the newest backup, %s, plus 20%%)",
				dir, humanBytes(int64(avail)), humanBytes(int64(need)), humanBytes(r.newest.Size)),
			"free space there, or point TMPDIR at a bigger disk")
	default:
		r.add(CheckDisk, OK,
			fmt.Sprintf("%s free in %q, needs %s; this covers the temp directory only, not the database volume the restore writes to",
				humanBytes(int64(avail)), dir, humanBytes(int64(need))), "")
	}
}

// bucketFailed reports whether the bucket check ended in a fail.
func (r *runner) bucketFailed() bool {
	for _, res := range r.results {
		if res.Name == CheckBucket {
			return res.Status == Fail
		}
	}
	return false
}

// Counts returns how many results have each status that matters for the verdict.
func Counts(results []Result) (fail, warn int) {
	for _, r := range results {
		switch r.Status {
		case Fail:
			fail++
		case Warn:
			warn++
		}
	}
	return fail, warn
}

// ExitCode is ExitFail when any check failed and ExitOK otherwise. A warn does not fail a run.
func ExitCode(results []Result) int {
	if fail, _ := Counts(results); fail > 0 {
		return ExitFail
	}
	return ExitOK
}

// WriteText prints one line per check, a fix line under every warn and fail, and a verdict.
func WriteText(w io.Writer, results []Result) {
	for _, r := range results {
		fmt.Fprintf(w, "%-4s %-15s %s\n", r.Status, r.Name, r.Detail)
		if r.Fix != "" && (r.Status == Warn || r.Status == Fail) {
			fmt.Fprintf(w, "     fix: %s\n", r.Fix)
		}
	}
	fail, warn := Counts(results)
	switch {
	case fail > 0:
		fmt.Fprintf(w, "result: fail (%d fail, %d warn)\n", fail, warn)
	case warn > 0:
		fmt.Fprintf(w, "result: ok (%d warn)\n", warn)
	default:
		fmt.Fprintln(w, "result: ok")
	}
}

// oneLine keeps a message on one line and free of control characters, so text from the
// configuration cannot start a fake line of output.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return '?'
		}
		return r
	}, s)), " ")
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n) / 1024
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func humanAge(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd %dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh %dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return "under 1m"
}

// resultsStore checks the optional results store. A missing credential fails: the run would stop
// with exit 2. A store that cannot be listed only warns, because a run never depends on it and
// the credentials may be write-only on purpose, which doctor cannot tell from a broken store
// without writing, and doctor never writes.
func (r *runner) resultsStore() {
	switch {
	case r.in.Config == nil:
		r.add(CheckResults, Skip, "skipped: the configuration is not valid", "")
		return
	case r.in.Config.Results == nil:
		r.add(CheckResults, Skip, "no results store is configured (optional: add results.storage to keep a report of every run)", "")
		return
	}
	if len(r.in.ResultsEnvMissing) > 0 {
		r.add(CheckResults, Fail, "results.storage is configured but "+strings.Join(r.in.ResultsEnvMissing, " and ")+" is not set: a run would stop with exit 2",
			"set the results credentials; they are not the AWS_* ones used for the backups")
		return
	}
	s := r.in.Config.Results.Storage
	ctx, cancel := r.call()
	defer cancel()
	store, err := r.p.NewResults(ctx, s)
	if err != nil {
		r.add(CheckResults, Fail, "could not set up the results store client", "check results.storage (endpoint, region, bucket, prefix)")
		return
	}
	if _, err := store.Recent(ctx, s.Prefix, ".json", 1); err != nil {
		detail := "could not list the results store"
		if w := r.why(ctx); w != "" {
			detail += ": " + w
		}
		r.add(CheckResults, Warn, detail+"; runs still work, but their reports are only kept if the credentials may write",
			"this is expected when the credentials are write-only, but then `kenshoo history` cannot read the store; otherwise check results.storage and the credentials")
		return
	}
	r.add(CheckResults, OK, fmt.Sprintf("the results store is reachable and its credentials can list it, under prefix %q", s.Prefix), "")
}
