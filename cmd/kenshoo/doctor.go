package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// runDoctor is `kenshoo doctor`: read-only checks of the setup. It takes the same seams as a run
// (the store factory, the clock, the environment) but never a restorer, so it has no way to
// fetch or restore a backup. Exit 0 if no check failed, 1 if one did, 2 for a usage error.
func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer, d deps) int {
	fs := flag.NewFlagSet("kenshoo doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "kenshoo.yaml", "path to the configuration file")
	format := fs.String("format", formatText, "output format: text, or json (stdout carries only the document)")
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if *format != formatText && *format != formatJSON {
		fmt.Fprintf(stderr, "error: --format must be %s or %s, not %q\n", formatText, formatJSON, *format)
		return exitUsage
	}

	started := d.now()
	in := doctor.Input{
		AdminDSN:       d.getenv(adminDSNEnv),
		MinServerMajor: pgdb.MinServerMajor,
	}
	if cfg, err := config.Load(*configPath); err != nil {
		in.ConfigErr = err
	} else {
		in.Config = cfg
	}
	if in.Config != nil && in.Config.Results != nil {
		id, secret, missing := resultsCredentials(d.getenv)
		in.ResultsEnvMissing = missing
		d.doctor.NewResults = func(ctx context.Context, s config.Storage) (storage.Store, error) {
			return d.newResults(ctx, s, id, secret)
		}
	}
	probes := d.doctor
	probes.NewStore, probes.Now = d.newStore, d.now
	results := doctor.Run(ctx, in, probes)
	code := doctor.ExitCode(results)

	if *format == formatText {
		doctor.WriteText(stdout, results)
		return code
	}
	b, err := doctor.NewDocument(version, started, d.now(), results).JSON()
	if err != nil {
		fmt.Fprintf(stderr, "error: could not build the document: %v\n", err)
		return exitError
	}
	if _, err := stdout.Write(b); err != nil {
		// The verdict is the exit code; a broken pipe must not change it.
		fmt.Fprintf(stderr, "warning: could not write the document to stdout: %v\n", err)
	}
	return code
}
