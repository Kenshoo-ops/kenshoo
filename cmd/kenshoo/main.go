// Command kenshoo restores a database backup into a throwaway database,
// checks the restored data and reports whether the backup is usable.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/check"
	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
	"github.com/Kenshoo-ops/kenshoo/internal/verify"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// adminDSNEnv names the environment variable that holds the DSN of the throwaway PostgreSQL
// server. kenshoo creates, uses and drops one database there and never touches another.
const adminDSNEnv = "KENSHOO_ADMIN_DSN"

// debugRestoreEnv set to "1" includes pg_restore's raw output in restore errors.
const debugRestoreEnv = "KENSHOO_DEBUG_RESTORE"

// Exit codes. 5 and 6 mean the backup is bad; 1 means kenshoo itself could not judge it.
const (
	exitVerified       = 0
	exitError          = 1
	exitUsage          = 2
	exitNotImplemented = 3
	exitNoBackup       = 4
	exitRestoreFailed  = 5
	exitCheckFailed    = 6
)

// storeFactory builds the Store that a configuration points at.
// Production uses the S3-compatible store, tests use an in-memory one.
type storeFactory func(ctx context.Context, s config.Storage) (storage.Store, error)

// database is the throwaway database a run restores into and queries.
type database interface {
	check.Querier
	Name() string
	DSN() string
	ServerMajor() int
	Drop(ctx context.Context) error
}

// The preflight asks the real database about extensions: losing this method must not compile.
var _ restorer.ExtensionProber = pgdb.Database{}

// provisionFunc creates the throwaway database on the server adminDSN points at.
type provisionFunc func(ctx context.Context, adminDSN string) (database, error)

// deps is everything a run takes from the outside world, so tests can replace it.
type deps struct {
	newStore    storeFactory
	newRestorer func(name string) (restorer.Restorer, error)
	provision   provisionFunc
	getenv      func(key string) string
	// now is the clock. A run reads it for its start, its finish and the backup's age, and tests
	// replace it so a report's times are fixed.
	now func() time.Time
	// doctor holds what `kenshoo doctor` reads from the machine. Its NewStore and Now are not
	// used: the doctor takes newStore and now from this struct, like a run does.
	doctor doctor.Probes
	// newResults builds the results store, and newID names a report so two reports never share a
	// key. Both are replaced in tests.
	newResults resultsFactory
	newID      func() string
}

func productionDeps() deps {
	return deps{
		newStore:    newS3Store,
		newRestorer: restorer.New,
		provision:   provisionPostgres,
		getenv:      os.Getenv,
		now:         time.Now,
		doctor:      productionDoctorProbes(),
		newResults:  newS3Results,
		newID:       randomID,
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the production entry point. A SIGINT or SIGTERM cancels the run's context, so the
// deferred cleanup (drop the database, remove the download) still happens when a person
// presses Ctrl-C or Kubernetes stops the pod.
func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWith(ctx, args, stdout, stderr, productionDeps())
}

func newS3Store(ctx context.Context, s config.Storage) (storage.Store, error) {
	st, err := storage.NewS3Store(ctx, storage.S3Options{
		Endpoint: s.Endpoint,
		Region:   s.Region,
		Bucket:   s.Bucket,
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

func provisionPostgres(ctx context.Context, adminDSN string) (database, error) {
	db, err := pgdb.Provision(ctx, adminDSN)
	if err != nil {
		return nil, err
	}
	return db, nil
}

// exitCode maps a verdict to the process exit code. An unknown state is an error, never a pass.
func exitCode(s verify.State) int {
	switch s {
	case verify.Verified:
		return exitVerified
	case verify.NoBackup:
		return exitNoBackup
	case verify.RestoreFailed:
		return exitRestoreFailed
	case verify.CheckFailed:
		return exitCheckFailed
	default:
		return exitError
	}
}

// runWith runs kenshoo and returns the process exit code. The report of the run is built by
// runReport; a later change prints it.
func runWith(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) int {
	// The subcommands. They must come first: a flag-style run never reads a word after its flags.
	if len(args) > 0 {
		switch args[0] {
		case "doctor":
			return runDoctor(ctx, args[1:], stdout, stderr, d)
		case "history":
			return runHistory(ctx, args[1:], stdout, stderr, d)
		}
	}
	code, _ := runReport(ctx, args, stdout, stderr, d)
	return code
}

// runReport runs kenshoo and returns the exit code with the run's report. The report is nil when
// no run took place: a flag error, --version and --validate answer a question about kenshoo,
// not about a backup. Every other run has a report, even one that ends early. Exits 2 and 3
// have no verdict, so they are state "error" and the reason says which.
func runReport(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) (int, *report.Report) {
	fs := flag.NewFlagSet("kenshoo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "kenshoo.yaml", "path to the configuration file")
	showVersion := fs.Bool("version", false, "print the version and exit")
	validateOnly := fs.Bool("validate", false, "validate the configuration and exit")
	format := fs.String("format", formatText, "output format: text, or json (stdout carries only the report, progress goes to stderr)")
	reportPath := fs.String("report", "", "also write the JSON report to this file (created with mode 0600)")
	if err := fs.Parse(args); err != nil {
		return exitUsage, nil
	}
	if *format != formatText && *format != formatJSON {
		fmt.Fprintf(stderr, "error: --format must be %s or %s, not %q\n", formatText, formatJSON, *format)
		return exitUsage, nil
	}
	// A word after the flags used to be ignored, so `kenshoo --config k.yaml doctor` would have
	// started a full run. Now that `doctor` exists, a stray word is an error, never a silent run.
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q (the subcommand goes first: kenshoo doctor --config kenshoo.yaml)\n", fs.Arg(0))
		return exitUsage, nil
	}
	// In JSON mode stdout is for the report alone, so a program can pipe it straight into a parser.
	// Progress is the same text as before, just on stderr.
	progress := stdout
	if *format == formatJSON {
		progress = stderr
	}

	if *showVersion {
		fmt.Fprintln(stdout, version)
		return exitVerified, nil
	}

	rep := &report.Report{
		SchemaVersion:  report.SchemaVersion,
		KenshooVersion: version,
		StartedAt:      report.Time(d.now()),
		Steps:          []report.Step{},  // always a list, empty until a step has run
		Checks:         []report.Check{}, // always a list, empty until the checks have run
	}
	steps := newStepTimer(d.now)
	// resultsStore is where the report is written after the run; nil when no results store is configured.
	var resultsStore storage.ResultsStore
	var resultsPrefix string
	// finish is the only way out once a run has started, so no path can forget the report.
	finish := func(code int, state, reason string) (int, *report.Report) {
		rep.State, rep.Reason, rep.ExitCode = state, reason, code
		steps.end() // a step that was cut off still counts, up to now
		rep.Steps = steps.steps
		rep.FinishedAt = report.Time(d.now())
		if !emit(rep, *format, *reportPath, stdout, stderr) {
			// No report could be built, so there is no verdict to hand on: kenshoo could not judge.
			code = exitError
			rep.ExitCode = code
		}
		// Last, and only a warning: the verdict is already decided.
		if resultsStore != nil {
			writeResults(ctx, resultsStore, resultsPrefix, d.newID(), rep, progress, stderr)
		}
		return code, rep
	}
	failed := string(verify.Error)

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		if *validateOnly {
			return exitError, nil
		}
		return finish(exitError, failed, "")
	}
	if *validateOnly {
		fmt.Fprintln(stdout, "configuration is valid")
		return exitVerified, nil
	}

	// A results store that is configured but cannot be reached with its own credentials is a
	// setup mistake, like a missing admin DSN, so it stops the run before any work: a job that
	// verified backups every night and kept no history would hide the mistake for months.
	if cfg.Results != nil {
		id, secret, missing := resultsCredentials(d.getenv)
		if len(missing) > 0 {
			fmt.Fprintf(stderr, "error: results.storage is configured, so set %s (the results store has its own credentials, not the AWS ones used for the backups)\n", strings.Join(missing, " and "))
			return finish(exitUsage, failed, report.ReasonUsage)
		}
		rs, err := d.newResults(ctx, cfg.Results.Storage, id, secret)
		if err != nil {
			// The run goes on: not being able to keep a report is never a reason to judge the backup less.
			fmt.Fprintf(stderr, "warning: could not set up the results store, this run's report will not be kept: %v\n", err)
		} else {
			resultsStore, resultsPrefix = rs, cfg.Results.Storage.Prefix
		}
	}
	// Fail before any network call: a missing setting should not cost a download.
	adminDSN := d.getenv(adminDSNEnv)
	if adminDSN == "" {
		fmt.Fprintf(stderr, "error: set %s to the DSN of a throwaway PostgreSQL server\n", adminDSNEnv)
		return finish(exitUsage, failed, report.ReasonUsage)
	}
	wantMajor, _ := strconv.Atoi(cfg.Target.Version) // config.Validate guarantees a clean integer

	checks := make([]check.Check, 0, len(cfg.Checks))
	for _, c := range cfg.Checks {
		var ck check.Check
		var err error
		if c.Builtin != "" {
			ck, err = check.NewBuiltin(c.Name, c.Builtin, c.Ignore)
		} else {
			ck, err = check.NewSQL(c.Name, c.SQL, c.Expect)
		}
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return finish(exitError, failed, "")
		}
		checks = append(checks, ck)
	}

	ctx, cancel := context.WithTimeout(ctx, cfg.Limits.RestoreTimeout)
	defer cancel()

	rs, err := d.newRestorer(cfg.Source.Type)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return finish(exitError, failed, "")
	}
	store, err := d.newStore(ctx, cfg.Source.Storage)
	if err != nil {
		fmt.Fprintf(stderr, "error: connect to storage: %v\n", err)
		return finish(exitError, failed, "")
	}

	// The bucket is listed once. The newest object is what the backup-level checks judge and
	// also what is downloaded, so a backup uploaded while the run is going cannot make the run
	// judge one file and restore another.
	steps.begin(report.StepFetch)
	listing, art, fetchErr := fetchNewest(ctx, rs, store, cfg.Source.Storage)
	steps.end()
	if fetchErr != nil {
		state := verify.Decide(fetchErr, nil, nil)
		reason := ""
		switch {
		case state == verify.NoBackup:
			fmt.Fprintf(stderr, "no backup found under prefix %q\n", cfg.Source.Storage.Prefix)
		case timedOut(ctx):
			reportTimeout(stderr, cfg.Limits.RestoreTimeout)
			reason = endReason(ctx)
		default:
			fmt.Fprintf(stderr, "error: %v\n", fetchErr)
			reason = endReason(ctx) // "interrupted" when a signal ended the run
		}
		return finish(exitCode(state), string(state), reason)
	}
	defer func() {
		if err := art.Remove(); err != nil {
			fmt.Fprintf(stderr, "warning: could not remove the downloaded backup: %v\n", err)
		}
	}()
	// One clock reading serves the backup-age check and the report's backup age, so they agree.
	fetchedAt := d.now()
	rep.Backup = backupOf(art, fetchedAt)
	backupChecks := backupLevelChecks(cfg.Source, listing, fetchedAt)
	fmt.Fprintf(progress, "fetched backup %s\n", art.Name)

	steps.begin(report.StepProvision)
	db, err := d.provision(ctx, adminDSN)
	steps.end()
	if err != nil {
		if timedOut(ctx) {
			reportTimeout(stderr, cfg.Limits.RestoreTimeout)
		} else {
			fmt.Fprintf(stderr, "error: provision database: %v\n", err)
		}
		return finish(exitError, failed, endReason(ctx))
	}
	// Registered right after provisioning, so every later return drops the database, and with a
	// context that outlives the run's: a timeout must not leave a database behind.
	defer func() {
		if err := db.Drop(context.WithoutCancel(ctx)); err != nil {
			fmt.Fprintf(stderr, "warning: could not drop database %s, remove it by hand: %v\n", db.Name(), err)
		}
	}()
	rep.Server = &report.Server{Major: db.ServerMajor()}

	if got := db.ServerMajor(); got != wantMajor {
		fmt.Fprintf(stderr, "error: the throwaway server runs PostgreSQL %d but target.version is %d: point %s at a server of that version\n", got, wantMajor, adminDSNEnv)
		return finish(exitError, failed, "")
	}
	fmt.Fprintf(progress, "provisioned %s on PostgreSQL %d\n", db.Name(), db.ServerMajor())

	target := restorer.Target{DSN: db.DSN(), ServerMajor: db.ServerMajor(), Debug: d.getenv(debugRestoreEnv) == "1"}
	if p, ok := db.(restorer.ExtensionProber); ok {
		target.Extensions = p
	}
	// The restorer says when it moves from the preflight to pg_restore, so the two are timed apart.
	// A restorer that never says (it has no preflight) is timed as one restore step.
	phased := false
	target.Phase = func(name string) {
		phased = true
		steps.begin(name)
	}
	restoreStart := d.now()
	restoreErr := rs.Restore(ctx, art, target)
	if phased {
		steps.end()
	} else if !errors.Is(restoreErr, restorer.ErrNotImplemented) {
		steps.span(report.StepRestore, restoreStart)
	}
	if errors.Is(restoreErr, restorer.ErrNotImplemented) {
		fmt.Fprintf(stderr, "restoring %q backups is not implemented yet\n", cfg.Source.Type)
		return finish(exitNotImplemented, failed, report.ReasonNotImplemented)
	}
	if restoreErr != nil {
		if timedOut(ctx) {
			reportTimeout(stderr, cfg.Limits.RestoreTimeout)
			return finish(exitError, failed, report.ReasonTimeout)
		}
		state := verify.Decide(nil, restoreErr, nil)
		reason := ""
		var pe *restorer.PreflightError
		isPreflight := errors.As(restoreErr, &pe)
		switch {
		case isPreflight && pe.BadBackup:
			reason = pe.Reason
			fmt.Fprintf(stderr, "backup could not be restored (%s): %v\n", pe.Reason, restoreErr)
		case isPreflight:
			reason = pe.Reason
			fmt.Fprintf(stderr, "error: cannot restore this backup here (%s): %v\n", pe.Reason, restoreErr)
		case state == verify.RestoreFailed:
			fmt.Fprintf(stderr, "backup could not be restored: %v\n", restoreErr)
			if d.getenv(debugRestoreEnv) != "1" {
				fmt.Fprintf(stderr, "hint: set %s=1 and run again to include pg_restore's output (it can quote backup data)\n", debugRestoreEnv)
			}
		default:
			fmt.Fprintf(stderr, "error: restore: %v\n", restoreErr)
			reason = endReason(ctx) // "interrupted" when a signal stopped pg_restore
		}
		return finish(exitCode(state), string(state), reason)
	}
	fmt.Fprintf(progress, "restored backup into %s\n", db.Name())
	// Only a restore that worked says how long recovery takes; a failed one just stopped.
	if took, ok := steps.duration(report.StepRestore); ok {
		fmt.Fprintf(progress, "restore took %s\n", formatTook(took))
	}

	steps.begin(report.StepChecks)
	results := append(backupChecks, check.RunAll(ctx, db, checks, d.now)...)
	steps.end()
	rep.Checks = checksOf(results)
	for _, r := range results {
		fmt.Fprintf(progress, "%-5s %s: %s\n", r.Status, r.Name, r.Detail)
	}
	state := verify.Decide(nil, nil, results)
	reason := ""
	if state == verify.Error {
		if timedOut(ctx) {
			reportTimeout(stderr, cfg.Limits.RestoreTimeout)
		}
		reason = endReason(ctx)
	}
	fmt.Fprintf(progress, "verdict: %s\n", state)
	return finish(exitCode(state), string(state), reason)
}

// fetchNewest lists the bucket once and downloads the newest backup from that listing. It returns
// the listing too, because the backup-level checks judge the objects it names. Count 0 is
// storage.ErrNoBackup; a store that cannot be listed is an ordinary error.
func fetchNewest(ctx context.Context, rs restorer.Restorer, store storage.Store, st config.Storage) (storage.Listing, restorer.Artifact, error) {
	l, err := store.Recent(ctx, st.Prefix, st.Suffix, 2)
	if err != nil {
		return l, restorer.Artifact{}, fmt.Errorf("list backups: %w", err)
	}
	if l.Count == 0 {
		return l, restorer.Artifact{}, storage.ErrNoBackup
	}
	art, err := rs.Fetch(ctx, store, l.Newest[0])
	if err != nil {
		return l, art, fmt.Errorf("fetch backup: %w", err)
	}
	return l, art, nil
}

// backupLevelChecks runs the checks that need only the bucket listing, in a fixed order: age,
// then size. A check is on only when its setting is. They are computed here, before the restore,
// and reported with the data checks after it.
func backupLevelChecks(src config.Source, l storage.Listing, now time.Time) []check.Result {
	var out []check.Result
	if src.MaxAge > 0 {
		out = append(out, check.BackupAge(l.Newest[0].LastModified, now, src.MaxAge))
	}
	if src.MinSizeRatio > 0 {
		var prev *int64
		if len(l.Newest) > 1 {
			prev = &l.Newest[1].Size
		}
		out = append(out, check.BackupSize(l.Newest[0].Size, prev, src.MinSizeRatio))
	}
	return out
}

// backupOf describes the fetched backup. Its age is measured at fetch time, so it does not grow
// while the restore runs; it never goes below zero when the store's clock is ahead of ours.
func backupOf(a restorer.Artifact, now time.Time) *report.Backup {
	age := int64(now.Sub(a.LastModified).Seconds())
	if age < 0 {
		age = 0
	}
	return &report.Backup{
		Name:         a.Name,
		SizeBytes:    a.Size,
		LastModified: report.Time(a.LastModified),
		AgeSeconds:   age,
	}
}

// checksOf copies what a report may say about each check: name, status, number, expectation.
// Detail stays out on purpose: it can carry error text from the database.
func checksOf(results []check.Result) []report.Check {
	out := make([]report.Check, 0, len(results))
	for _, r := range results {
		out = append(out, report.Check{
			Name:       r.Name,
			Status:     string(r.Status),
			Value:      report.Number(r.Value),
			Expect:     r.Expect,
			DurationMS: millis(r.Duration),
		})
	}
	return out
}

// endReason says why the run's context ended: its deadline (timeout) or a signal (interrupted).
// It is empty while the context is still alive.
func endReason(ctx context.Context) string {
	switch {
	case timedOut(ctx):
		return report.ReasonTimeout
	case errors.Is(ctx.Err(), context.Canceled):
		return report.ReasonInterrupted
	}
	return ""
}

func reportTimeout(w io.Writer, limit time.Duration) {
	fmt.Fprintf(w, "error: timed out after %s (limits.restore_timeout)\n", limit)
}

// timedOut reports whether the run's deadline ended the call, as opposed to a real failure.
func timedOut(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}
