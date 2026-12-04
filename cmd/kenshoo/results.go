package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// The results store has its own credentials, read from variables that are not the AWS ones. The
// backup store reads AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY and may only read; the results
// store may write, and must never be reachable with the backup key or the other way round.
const (
	resultsKeyEnv    = "KENSHOO_RESULTS_ACCESS_KEY_ID"
	resultsSecretEnv = "KENSHOO_RESULTS_SECRET_ACCESS_KEY"
)

// resultsFactory builds the store reports are written to and read from.
type resultsFactory func(ctx context.Context, s config.Storage, accessKeyID, secretAccessKey string) (storage.ResultsStore, error)

func newS3Results(ctx context.Context, s config.Storage, accessKeyID, secretAccessKey string) (storage.ResultsStore, error) {
	st, err := storage.NewS3Store(ctx, storage.S3Options{
		Endpoint:        s.Endpoint,
		Region:          s.Region,
		Bucket:          s.Bucket,
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

// resultsCredentials reads the results credentials. missing names the variables that are not set.
func resultsCredentials(getenv func(string) string) (id, secret string, missing []string) {
	id, secret = getenv(resultsKeyEnv), getenv(resultsSecretEnv)
	if id == "" {
		missing = append(missing, resultsKeyEnv)
	}
	if secret == "" {
		missing = append(missing, resultsSecretEnv)
	}
	return id, secret, missing
}

// resultsWriteTimeout is a variable so a test can shorten it. It bounds the write of one report. It is separate from the run's own limit,
// which may be spent by then: a run that timed out is exactly the one worth recording.
var resultsWriteTimeout = 20 * time.Second

// reportTimeLayout is how a report writes a time, and so how its file name does: UTC, three
// fractional digits, so names sort in the order the runs started.
const reportTimeLayout = "2006-01-02T15:04:05.000Z"

// resultsKey is the object name of one run's report: the results prefix, when the run started,
// a short random id, and .json. The id is there so that two runs that start in the same
// millisecond cannot replace each other: an overwrite would silently destroy history.
func resultsKey(prefix string, started time.Time, id string) string {
	return prefix + started.UTC().Format(reportTimeLayout) + "-" + id + ".json"
}

// randomID returns 8 hex characters from the system's random source.
func randomID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("kenshoo: no system randomness: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// writeResults writes the report to the results store. It can only ever warn: the verdict and the
// exit code were decided before this runs, and losing a report must not change them.
func writeResults(ctx context.Context, st storage.Writer, prefix, id string, rep *report.Report, progress, stderr io.Writer) {
	b, err := rep.JSON()
	if err != nil {
		fmt.Fprintf(stderr, "warning: could not build the report for the results store: %v\n", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resultsWriteTimeout)
	defer cancel()
	key := resultsKey(prefix, time.Time(rep.StartedAt), id)
	if err := st.PutObject(ctx, key, b); err != nil {
		fmt.Fprintf(stderr, "warning: could not write the report to the results store: %v\n", err)
		return
	}
	fmt.Fprintf(progress, "report written to the results store as %s\n", key)
}
