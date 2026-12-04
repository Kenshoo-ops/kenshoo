# kenshoo

**Prove your backups actually restore.**

kenshoo (from the Japanese 検証, *kenshō*, "verification") restores your latest database backup into a throwaway database, runs checks against the restored data, and reports whether the backup is really usable. A backup job that finishes with "success" only proves a file was written. kenshoo proves the file works.

> **Status: early development, current release v0.1.1.** kenshoo verifies a real backup end to end: it fetches the newest `pg_dump -Fc` (custom format) dump from S3-compatible storage, restores it into a throwaway database, runs your SQL checks and built-in checks, judges the backup itself (its age and size), and reports through logs, the exit code and a JSON report. If you opt in, it also keeps a report of every run in a results store that `kenshoo history` reads, and `kenshoo doctor` checks your setup before the first run. It ships as a signed container image and a Helm chart (CronJob). The restore is isolated: it runs as a one-off non-superuser database role, and the chart's NetworkPolicy lets the Pod reach only DNS and the object store (see [What the restore runs as](#what-the-restore-runs-as) and [Network isolation](#network-isolation)). It has been run on a local k3d cluster deployed by Argo CD: Kyverno admitted only the signed image, a good backup came out `verified` (exit 0) and a corrupt one made it exit 5. That run used a self-hosted S3 store (Garage); it has not been tried against a cloud object store yet. Prometheus metrics and alerts are not built yet. See the [roadmap](#roadmap).

## Why

Most teams take backups. Far fewer ever restore them, and the usual way to find out a backup is broken is during an incident. Backups fail silently: a truncated file, a schema change, a missing extension, a full disk, an expired key. kenshoo turns "can we recover?" into something you measure continuously.

## How it works

Each run is one short-lived job:

1. Load the configuration (what to verify, where backups live, which checks to run).
2. Find the newest backup in storage and download it.
3. Start an empty temporary PostgreSQL database.
4. Restore the backup into it.
5. Run the checks from the config: each one is a SQL query with an expected result.
6. Report the result in the logs, the exit code and a JSON report, and optionally keep that report in a results store (metrics and alerts are planned).
7. Throw everything away.

The main signal is **time since the last verified restore**: the number that tells you whether you could recover right now.

## Configuration

*The shape of the config. It may still change before v1.0. A check's query must return one number (for durations, return seconds); `expect` compares it.*

```yaml
source:
  type: pg_dump
  storage:
    type: s3
    endpoint: https://<s3-compatible-endpoint>
    region: <region>
    bucket: db-backups
    prefix: my-app/
    suffix: .dump   # optional: only keys ending like this count as backups (skips .sha256 files)
  max_age: 26h          # optional: fail if the newest backup is older than this
  min_size_ratio: 0.8   # optional: fail if the newest backup is under 80% of the one before it
target:
  engine: postgres
  version: "16"
checks:
  - name: users-not-empty
    sql: "SELECT count(*) FROM users"
    expect: "> 0"
  - name: backup-freshness
    sql: "SELECT extract(epoch FROM now() - max(created_at)) FROM transactions"
    expect: "< 26h"
  - builtin: no_empty_tables   # a check kenshoo ships, instead of sql and expect
    ignore: [audit_log]        # optional: tables that are meant to be empty
results:                        # optional: keep a report of every run (see below)
  storage:
    type: s3
    bucket: kenshoo-results     # not the backup bucket, or at least not under the backup prefix
    region: <region>
    prefix: runs/
limits:
  restore_timeout: 15m
```

### Keeping a report of every run: the results store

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
  "kenshoo_version": "v0.2.0",
  "reports": [ { "schema_version": 1, "state": "verified", "...": "the stored report, as it was written" } ]
}
```

`history` reads, so its credentials must be allowed to list and read the results store; write-only credentials are enough for runs but not for history. It never writes and never touches the backups. Exit **0** when it read the store (also when there are no reports yet), **1** when it could not, **2** for bad usage, including a missing results block or credential. Objects under the prefix that are not reports (or are larger than 1 MiB) are skipped with a warning. Nothing from a report is printed as text apart from its state, and only if it is one of kenshoo's states, because the bucket is not trusted to put text on your terminal.

### Built-in checks

A check can be `builtin: <name>` instead of `sql` and `expect`. It is named after itself unless you give it a `name`. It runs against the restored database like any other check, in the same read-only transaction, and shows in the report with its own `value`.

`no_empty_tables` fails when a user table has no rows. `value` is the number of empty tables and `expect` is `= 0`. The output says only that number: table names are never printed, in the report or anywhere else, because a table name can be sensitive.

- `ignore` lists the tables that are meant to be empty, as `table` or `schema.table`. A bare name matches that table in every schema. Entries are plain identifiers (letters, digits, `_`, `$`) and case matters: `Sessions` is not `sessions`. A table whose name needs quotes cannot be ignored by name.
- It counts ordinary tables and partitioned tables. A partition is not counted on its own, because an empty future partition is normal; its parent covers it.
- Not counted: system schemas, tables that belong to an extension (PostGIS keeps an empty `spatial_ref_sys`), views, and tables with `FORCE ROW LEVEL SECURITY`: the role that runs the checks may see no rows in such a table even when it has some, so kenshoo cannot judge it.
- A table that was restored but whose rows were lost is exactly what this catches, and so is a table the application never filled. Put the second kind under `ignore`.

There is no built-in check for invalid indexes: `pg_dump` does not write an invalid index into a backup, so after a restore from a pg_dump backup it could never fail.

### Checks on the backup itself

Two optional checks look at the backup, not at the data in it. They cost no restore time: they read the bucket listing, so they know only the upload time and the size of each object.

| Setting | Check | Fails when |
|---|---|---|
| `source.max_age` | `backup-age` | the newest backup was uploaded longer ago than this (`26h`, `90m`) |
| `source.min_size_ratio` | `backup-size` | the newest backup is smaller than this fraction of the one before it (above 0, at most 1) |

Both are off until you set them. They show up in the report like any other check, before your own checks (`backup-age` first), with `value` the age in seconds and the size in bytes. A failed one makes the run exit 6, the same as a failed data check, and the backup is still restored so that one report shows everything. If the restore itself fails, the exit code is 5 and these checks are not listed.

- Durations use `h`, `m` and `s`. There is no day unit: write `24h`, not `1d`.
- `backup-size` has nothing to compare with when the bucket holds a single backup. Its status is then `skip`: not a failure, and not a pass either.
- `backup-age` and `backup-size` are reserved names: a check of your own cannot use them.
- `backup-age` trusts the object's upload time, the one the store reports, so it measures when the backup was **uploaded**, not when the database was dumped. A clock on the store that runs ahead of kenshoo's gives an age of zero.
- `backup-size` is a heuristic. A dump that shrinks 30% because someone deleted old rows is a false alarm; one that loses a table but barely changes in size is missed. It catches the dramatic cases, which are the common ones.
- Two backups are compared only if both match your `prefix` and `suffix`. Use `suffix` to keep checksum and log files out of the comparison.

kenshoo lists the bucket **once** per run. The newest object in that listing is what these checks judge and also what gets downloaded and restored. A backup uploaded while the run is going cannot make kenshoo judge one file and restore another. If the object is replaced or deleted between the listing and the download, the download notices (it is not the listed size, or it is gone) and the run ends with exit 1: kenshoo could not judge. A replacement of exactly the same size is not detected: the listing carries no checksum to compare with.

## Run it on Kubernetes

The Helm chart in `deployments/helm` runs kenshoo as a CronJob. Each run is one Pod: the kenshoo container plus a PostgreSQL sidecar that is the throwaway server (loopback only, nothing to configure). The image is pinned by digest and signed by the build pipeline.

Minimum values (everything else has a default):

```yaml
credentialsSecret: kenshoo-s3   # existing Secret with AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY
config:
  source:
    storage:
      bucket: db-backups
      region: <region>
      prefix: my-app/
      # endpoint: http://store.example.svc:3900   # for a self-hosted S3-compatible store
  checks:
    - name: users-not-empty
      sql: "SELECT count(*) FROM users"
      expect: "> 0"
networkPolicy:
  objectStore:   # required: where the object store is, see "Network isolation"
    to:
      - ipBlock: {cidr: 203.0.113.0/24}
    ports:
      - {port: 443, protocol: TCP}
```

From a clone of this repository:

```sh
helm install kenshoo deployments/helm -f my-values.yaml
```

To keep a report of every run ([the results store](#keeping-a-report-of-every-run-the-results-store)), add three things. The chart refuses to render if any is missing, so a typo cannot turn into a failed run every night:

```yaml
resultsCredentialsSecret: kenshoo-results   # a different Secret from credentialsSecret, with KENSHOO_RESULTS_ACCESS_KEY_ID and KENSHOO_RESULTS_SECRET_ACCESS_KEY
config:
  results:
    storage:
      type: s3
      bucket: kenshoo-results
      region: <region>
      prefix: my-app/runs/
networkPolicy:
  resultsStore:   # the policy must let the run reach the results store; name it even if it is the same server as objectStore
    to:
      - ipBlock: {cidr: 198.51.100.0/24}
    ports:
      - {port: 443, protocol: TCP}
```

The results Secret is refused when it is the same Secret as `credentialsSecret`, and when it is set without `config.results`.

## Throwaway server and exit codes

kenshoo restores into a database it creates itself on a throwaway PostgreSQL server and drops it afterwards. It never touches any other database. Set `KENSHOO_ADMIN_DSN` to that server (a superuser, or a role with `CREATEDB` and `CREATEROLE`); the server's major version must equal `target.version`.

| Exit code | Meaning | `reason` in the JSON report |
|---|---|---|
| 0 | Verified: restored and every check passed | none |
| 1 | kenshoo itself failed (configuration, storage, database, timeout), or this environment cannot restore this backup (see [Backups this environment cannot restore](#backups-this-environment-cannot-restore)): it could not judge the backup | `timeout`, `interrupted`, `dump_newer_than_server`, `extension_unavailable`, `extension_needs_superuser`, or none |
| 2 | Bad usage, for example `KENSHOO_ADMIN_DSN` is not set, or a stray word after the flags | `usage` |
| 3 | Restoring this backup type is not implemented yet | `not_implemented` |
| 4 | The store holds no backup | none |
| 5 | The backup could not be restored: the backup is bad | `unreadable_archive`, or none |
| 6 | Restored, but a check failed (a data check, or `backup-age` or `backup-size`): the backup is bad | none |

Exit 1 is the one to read twice: it means "could not judge", never "the backup is bad". The `reason` tells a person or a program which kind of "could not judge" it was, without parsing log lines (see [Machine-readable output](#machine-readable-output)). A run that failed for another cause (a wrong password, an unreachable store) is exit 1 with no `reason`.

[`kenshoo doctor`](#checking-your-setup-kenshoo-doctor) uses only 0 (no check failed), 1 (a check failed) and 2 (bad usage). [`kenshoo history`](#keeping-a-report-of-every-run-the-results-store) uses 0 (read), 1 (could not read) and 2 (bad usage).

### Machine-readable output

Every run builds one report. By default it only exists inside kenshoo and the output is the same as ever. Two flags let a program read it:

- `--format json` prints the report on stdout and **nothing else**, so it can be piped straight into `jq`. The progress lines that normally go to stdout go to stderr instead.
- `--report <path>` also writes the report to a file, with or without `--format json`. The file is created with mode `0600`. A symbolic link, a device or a named pipe is refused, and an existing regular file is replaced. If the file cannot be written, kenshoo prints a warning and the exit code is unchanged: losing the report never changes what the run found.

`--version`, `--validate` and a flag error have no report and always answer in plain text. Every other run has one, even a run that ends early, so a timeout or a missing `KENSHOO_ADMIN_DSN` still produces JSON.

```json
{
  "schema_version": 1,
  "kenshoo_version": "v0.2.0",
  "state": "verified",
  "exit_code": 0,
  "started_at": "2026-12-03T10:00:00.000Z",
  "finished_at": "2026-12-03T10:00:01.500Z",
  "backup": { "name": "app-2026-12-02.dump", "size_bytes": 4096, "last_modified": "2026-12-02T08:00:00.000Z", "age_seconds": 93600 },
  "server": { "major": 16 },
  "steps": [
    { "name": "fetch", "duration_ms": 1500 },
    { "name": "provision", "duration_ms": 300 },
    { "name": "preflight", "duration_ms": 200 },
    { "name": "restore", "duration_ms": 252000 },
    { "name": "checks", "duration_ms": 40 }
  ],
  "checks": [{ "name": "users-not-empty", "status": "pass", "value": 123456789, "expect": "> 0", "duration_ms": 40 }]
}
```

- A check's `status` is `pass`, `fail`, `error` (it could not run) or `skip` (it had nothing to judge). Readers must ignore a status they do not know; more may be added.
- `state` is `verified`, `restore_failed`, `check_failed`, `no_backup`, or `error` when kenshoo could not judge. `exit_code` is the process exit code, so exits 2 and 3 (which have no verdict) are `error`.
- `reason` appears only when there is one: `dump_newer_than_server`, `unreadable_archive`, `extension_unavailable`, `extension_needs_superuser`, `timeout`, `interrupted`, `usage` or `not_implemented`. Readers must ignore a reason they do not know; more may be added.
- `backup` is left out when nothing was fetched, `server` before the database exists, and `steps` and `checks` are always lists.
- `steps` says how long each step took, in whole milliseconds, in the order they ran: `fetch`, `provision`, `preflight`, `restore`, `checks`. Only steps that started are listed, so a run that stopped early lists fewer. A step that failed, or was cut off by the timeout or a signal, is listed with the time up to that moment. Each check also has its own `duration_ms`. A check's `value` is the exact number its query returned, so a large count is never rounded; it is left out when the check got no number. `last_modified` is the object's upload time.
- Times are UTC with exactly three fractional digits. The report holds names, sizes, times and counts, never row data, SQL, error text or a DSN.
- `schema_version` changes only when a field is removed or renamed. Adding a field does not change it.

### How long a restore takes

A successful run prints one line, for example `restore took 4m12s` (milliseconds under a second). It is the `restore` step of the report: the time `pg_restore` needed to load this backup into an empty database. A restore that failed prints no such line, because it says nothing about recovery.

Read it as a **lower bound** on recovering this backup, and only for the restore step. It was measured on the machine that ran kenshoo, with an empty database and an idle server, so a production server with other hardware or load can be slower. It also leaves out everything around the restore: noticing the failure, downloading the backup (the `fetch` step shows that part for this run), provisioning a server, and pointing the application at the new database. Use it to see how restore time grows with backup size, not as a recovery-time promise.

### Checking your setup: `kenshoo doctor`

Most first-run failures are setup problems. `kenshoo doctor` finds them before a run does:

```sh
kenshoo doctor --config kenshoo.yaml            # text, one line per check
kenshoo doctor --config kenshoo.yaml --format json
```

It is read-only. It never downloads or restores a backup and never creates a database or a role. Each check prints `ok`, `warn`, `fail` or `skip`, and every `warn` and `fail` comes with a `fix:` line. A check that cannot run is `skip`: either the check it needs failed, or (for `disk`) the bucket holds no backup yet. A skip never hides a failure, because the check it waits for reports its own. One failure does not stop the others.

| Check | What it looks at |
|---|---|
| `config` | the configuration loads and is valid |
| `admin_db` | `KENSHOO_ADMIN_DSN` connects; the role is a superuser, or has `CREATEDB` and `CREATEROLE` (the message names what is missing) |
| `server_version` | the server's major version equals `target.version` and is at least 13 |
| `pg_restore` | it is on `PATH`, and its major version equals the server's |
| `bucket` | the prefix (with the suffix applied) can be listed; reports the object count and the newest object's name, size and age. No objects is a `warn`: the setup works, there is just nothing to verify yet |
| `disk` | the temp directory has at least 1.2 times the newest backup's size free |
| `results` | only when `results.storage` is configured: both results credentials are set (`fail` if not) and the store can be listed. A store that cannot be listed is a `warn`, because write-only credentials cannot list; doctor never writes. Without a results block it is a `skip` |

Exit **0** if no check failed (a `warn` does not fail a run), **1** if one did, **2** for bad usage.

With `--format json`, stdout carries only the document and nothing else. It is not the run report: a doctor run has no backup verdict, so it has its own shape, told apart by `kind`:

```json
{
  "kind": "doctor",
  "schema_version": 1,
  "kenshoo_version": "v0.2.0",
  "started_at": "2026-12-04T12:00:00.000Z",
  "finished_at": "2026-12-04T12:00:01.250Z",
  "ok": false,
  "exit_code": 1,
  "checks": [{"name": "admin_db", "status": "fail", "detail": "...", "fix": "..."}]
}
```

The check names are `config`, `admin_db`, `server_version`, `pg_restore`, `bucket`, `disk` and `results`. Readers should ignore fields and statuses they do not know. Results hold fixed sentences, never text returned by the database or the object store, because that text can carry hostnames or credentials.

**What a clean doctor does not prove.**

- `disk` covers the **temp directory only**, the place the download is written. The database volume the restore writes to is on the throwaway server, which doctor cannot measure, so running out of space there still ends a run with exit 5.
- In Kubernetes the temp directory is usually an `emptyDir` with a size limit. That limit is enforced by the kubelet, not by the file system, so doctor sees the node's free space and cannot see the limit. Compare the chart's `job.tmpSize` with the backup size yourself.
- `bucket` lists the prefix. A credential that may list but not read passes doctor and then fails the run at the download. Doctor cannot test reading without downloading.
- Only a real run proves a backup restores.

**Running it where the CronJob runs.** Doctor needs the same environment as a run: the admin DSN, the bucket credentials and the network path to the store. On Kubernetes that means the same Pod template as the CronJob, so it gets the same Secret and NetworkPolicy. Make a one-off Job from the CronJob, change the container's arguments, and read the log:

```sh
kubectl create job kenshoo-doctor --from=cronjob/kenshoo --dry-run=client -o yaml > doctor-job.yaml
# in doctor-job.yaml, under the kenshoo container, add:
#   args: ["doctor", "--config", "/etc/kenshoo/kenshoo.yaml"]
kubectl apply -f doctor-job.yaml
kubectl logs job/kenshoo-doctor -c kenshoo
```

Locally, set `KENSHOO_ADMIN_DSN` and the AWS credential variables, then run `kenshoo doctor`. The subcommand must come first: `kenshoo --config kenshoo.yaml doctor` is a usage error, never a silent full run.

### What the restore runs as

A backup is code: `pg_restore` replays SQL. So for each run kenshoo creates a one-off role (`NOSUPERUSER`, owning only the throwaway database), restores and runs the checks as that role, then drops the database and the role. A hostile dump therefore cannot run programs or read files on the server. The price: a dump that creates an extension that is not marked trusted (such as `postgis`) cannot be restored by that role, unless the extension is already installed in the throwaway server's `template1`. kenshoo detects this before restoring and exits 1 with a reason, not 5.

### Network isolation

With the chart, the Pod gets a NetworkPolicy: all ingress is denied, and egress is allowed only to CoreDNS and to the object store you describe in `networkPolicy.objectStore`. A hostile backup therefore cannot reach the rest of the cluster or the internet. Rendering fails with a clear message if `objectStore.to` or `.ports` is missing; set `networkPolicy.enabled=false` to opt out.

- A policy matches Pod IPs and container ports after a Service's NAT. For an in-cluster store, name the store's Pods (labels) and their container port, not the Service.
- A policy cannot match a hostname. For a store outside the cluster, give its IP range with `ipBlock`; those ranges can change.
- It needs a CNI that enforces NetworkPolicy (k3s does by default). A CNI that ignores NetworkPolicy ignores this silently.
- DNS stays open, so a low-bandwidth channel through the cluster resolver remains.

The reasoning and the trade-offs are in [ADR-0005](https://github.com/Kenshoo-ops/kenshoo-platform/blob/main/docs/adr/0005-restore-isolation-role-and-network.md).

### Debugging a failed restore

By default a failed restore reports only `pg_restore`'s exit status, because its output can quote rows from the backup. To see it, run again with `KENSHOO_DEBUG_RESTORE=1`. The output is then added to the error, quoted on one line. Treat it as sensitive.

### Client tools

kenshoo runs `pg_restore`, so it must be on `PATH`. Use a client with the same major version as the throwaway server and the server that produced the dump. A newer `pg_dump` can write statements an older server rejects (`pg_dump` 18 writes `SET transaction_timeout`, which a 16 server refuses), and `pg_restore` then fails. [`kenshoo doctor`](#checking-your-setup-kenshoo-doctor) compares the client's major version with the server's before the first run.

### Backups this environment cannot restore

Some backups cannot be restored here for a reason that is not the backup's fault. Before restoring, kenshoo runs `pg_restore --list`, which reads only the archive's table of contents (never table data), and checks the dump's version and its extensions. If this environment cannot restore the backup, the run exits **1** (kenshoo could not judge), not 5, and the log line names a reason:

| Reason | Exit | Fix |
|---|---|---|
| `dump_newer_than_server` | 1 | Use a server image at least as new as the `pg_dump` that wrote the backup, or an image with newer client tools |
| `extension_unavailable` | 1 | Use a server image that includes the extension |
| `extension_needs_superuser` | 1 | Install the extension in the server's `template1`, or use a trusted extension |
| `unreadable_archive` | 5 | None: the archive's table of contents cannot be read, so the backup is bad |

Notes:

- An extension that is already installed in the throwaway server (for example from `template1`) is accepted, whether or not it is trusted. The restore passes `--no-comments`, because the one-off role does not own such an extension and could not set its description. Comments are descriptions only; no data is skipped.
- The archive does not record extension versions, so an extension that is present but older than the one the backup used cannot be detected.
- If `pg_restore` still fails after a clean check, the run exits 5, now with more confidence that the backup is the problem.

## Scope

**Version 1:**
- PostgreSQL backups made with `pg_dump -Fc` (custom format), stored in S3-compatible object storage
- Config-driven checks, built-in checks and checks on the backup itself
- Results in logs, the exit code and a JSON report, with an optional results store and `kenshoo history`; Prometheus metrics and Telegram alerts come next
- Runs as a Kubernetes CronJob

**Later:** point-in-time recovery (WAL-G, pgBackRest), other database engines, other storage backends, a Kubernetes operator.

kenshoo only *verifies* backups. It does not take or manage them.

## Part of a larger project

kenshoo is one of four repositories in the [Kenshoo-ops](https://github.com/Kenshoo-ops) organization:

| Repository | Purpose |
|---|---|
| **kenshoo** (this repo) | The verifier, written in Go |
| [kenshoo-platform](https://github.com/Kenshoo-ops/kenshoo-platform) | Infrastructure and GitOps: Terraform, Argo CD, Kyverno policies, Prometheus. Runs on a local k3d cluster today |
| [kenshoo-workflows](https://github.com/Kenshoo-ops/kenshoo-workflows) | Reusable CI pipeline that builds, scans, signs and attests the images |
| [sample-app](https://github.com/Kenshoo-ops/sample-app) | A tiny app used to test the pipeline and the admission policy |

The pipeline signs the image, the cluster refuses anything unsigned, and the verifier runs on that cluster. A tool that reads production backups should itself be deployed safely.

## Roadmap

- [x] Verifier skeleton: configuration, `Store`, `Querier`, `Check` and `Restorer` interfaces, state logic, unit tests
- [x] `pg_dump` fetch step with an in-memory store
- [x] S3-compatible store
- [x] `pg_restore` restore step
- [x] Postgres query layer, built-in checks and custom SQL checks
- [x] Structured JSON report with a versioned schema, and `kenshoo doctor` to check a setup
- [x] Checks on the backup itself (`backup-age`, `backup-size`) and built-in checks
- [x] An opt-in results store and `kenshoo history`
- [ ] Prometheus metrics and Telegram alerts
- [x] Signed container image and Helm chart
- [x] Run it in the cluster with a real backup (Argo CD Application)
- [x] Restore isolation: a one-off non-superuser role and a NetworkPolicy ([ADR-0005](https://github.com/Kenshoo-ops/kenshoo-platform/blob/main/docs/adr/0005-restore-isolation-role-and-network.md))
- [ ] Additional restorers (WAL-G, pgBackRest)

## Contributing

The project is just getting started. Issues and ideas are welcome. Please open an issue before starting a large change, so we can agree on the approach first. All changes go through pull requests; see [CONTRIBUTING.md](CONTRIBUTING.md) for how to build and test.

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
