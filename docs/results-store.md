# Results store and `kenshoo history`

One run says nothing about trends. With a `results.storage` block, kenshoo writes the report of every run to that store as `<prefix><start time>-<id>.json`, for example `runs/2026-12-03T10:00:00.000Z-3fa9c2d1.json`, and `kenshoo history` reads them back. The report is the same JSON as `--report`. It is optional and off until you add the block.

- **Its own location and its own credentials.** The backup credentials only need to read. The results store takes `KENSHOO_RESULTS_ACCESS_KEY_ID` and `KENSHOO_RESULTS_SECRET_ACCESS_KEY`, never the `AWS_*` variables, so the two can never be mixed up and neither key can do the other's job. A key that may only write is enough for runs.
- **Never next to the backups.** The configuration is rejected if the results location is the backup bucket and prefix, or inside it, or contains it. Use another bucket, or a prefix on its own. kenshoo compares the bucket name and the endpoint as you wrote them: it cannot know that two names reach the same bucket.
- **A report that cannot be written is a warning.** It never changes the verdict or the exit code. A missing credential is different: that is a setup mistake, so a run with `results` configured and a credential unset stops with exit 2 before doing anything, rather than verify backups every night and keep no history.
- **Every run leaves a report:** a verified one, a failed one, a run that timed out, a run that could not start because `KENSHOO_ADMIN_DSN` was missing. A verifier that stopped working should show up in the history. The write has its own 20 second limit, so a hung results store cannot hang a run.
- **Nothing overwrites a report.** The random id in the name is there so that two runs that start in the same millisecond keep both.
- **Reports are not cleaned up.** Add a lifecycle rule to the bucket if you want old ones to expire.

```sh
kenshoo history --config kenshoo.yaml              # the 10 most recent runs, newest first
kenshoo history --config kenshoo.yaml --last 30    # up to 100
kenshoo history --config kenshoo.yaml --format json
```

The text output has one line per run: when it started, its state, the exit code, the age of the backup it judged, and the restore time. With `--format json`, stdout is one document and nothing else:

```json
{
  "kind": "history",
  "schema_version": 1,
  "kenshoo_version": "0.2.0",
  "reports": [ { "schema_version": 1, "state": "verified", "...": "the stored report, as it was written" } ]
}
```

`history` reads, so its credentials must be allowed to list and read the results store; write-only credentials are enough for runs but not for history. It never writes and never touches the backups. Exit **0** when it read the store (also when there are no reports yet), **1** when it could not, **2** for bad usage, including a missing results block or credential. Objects under the prefix that are not reports (or are larger than 1 MiB) are skipped with a warning. Nothing from a report is printed as text apart from its state, and only if it is one of kenshoo's states, because the bucket is not trusted to put text on your terminal.
