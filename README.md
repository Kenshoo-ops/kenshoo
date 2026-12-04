# kenshoo

**Prove your backups actually restore.**

kenshoo (from the Japanese 検証, *kenshō*, "verification") restores your latest database backup into a throwaway database, runs checks against the restored data, and reports whether the backup is really usable. A backup job that finishes with "success" only proves a file was written. kenshoo proves the file works.

> **Status: early development, current release v0.1.1.** kenshoo verifies a real backup end to end: it fetches the newest `pg_dump -Fc` (custom format) dump from S3-compatible storage, restores it into a throwaway database, runs your SQL checks and reports through logs and the exit code. It ships as a signed container image and a Helm chart (CronJob). The restore is isolated: it runs as a one-off non-superuser database role, and the chart's NetworkPolicy lets the Pod reach only DNS and the object store (see [What the restore runs as](#what-the-restore-runs-as) and [Network isolation](#network-isolation)). It has been run on a local k3d cluster deployed by Argo CD: Kyverno admitted only the signed image, a good backup came out `verified` (exit 0) and a corrupt one made it exit 5. That run used a self-hosted S3 store (Garage); it has not been tried against a cloud object store yet. Prometheus metrics and alerts are not built yet. See the [roadmap](#roadmap).

## Why

Most teams take backups. Far fewer ever restore them, and the usual way to find out a backup is broken is during an incident. Backups fail silently: a truncated file, a schema change, a missing extension, a full disk, an expired key. kenshoo turns "can we recover?" into something you measure continuously.

## How it works

Each run is one short-lived job:

1. Load the configuration (what to verify, where backups live, which checks to run).
2. Find the newest backup in storage and download it.
3. Start an empty temporary PostgreSQL database.
4. Restore the backup into it.
5. Run the checks from the config: each one is a SQL query with an expected result.
6. Report the result in the logs and the exit code (metrics and alerts are planned).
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
limits:
  restore_timeout: 15m
```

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

## Scope

**Version 1:**
- PostgreSQL backups made with `pg_dump -Fc` (custom format), stored in S3-compatible object storage
- Config-driven checks
- Results in logs and the exit code; Prometheus metrics and Telegram alerts come next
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

## Throwaway server and exit codes

kenshoo restores into a database it creates itself on a throwaway PostgreSQL server and drops it afterwards. It never touches any other database. Set `KENSHOO_ADMIN_DSN` to that server (a superuser, or a role with `CREATEDB` and `CREATEROLE`); the server's major version must equal `target.version`.

| Exit code | Meaning |
|---|---|
| 0 | Verified: restored and every check passed |
| 1 | kenshoo itself failed (configuration, storage, database, timeout), or this environment cannot restore this backup (see [Backups this environment cannot restore](#backups-this-environment-cannot-restore)): it could not judge the backup |
| 2 | Bad usage, for example `KENSHOO_ADMIN_DSN` is not set |
| 3 | Restoring this backup type is not implemented yet |
| 4 | The store holds no backup |
| 5 | The backup could not be restored: the backup is bad |
| 6 | Restored, but a data check failed: the backup is bad |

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

- `state` is `verified`, `restore_failed`, `check_failed`, `no_backup`, or `error` when kenshoo could not judge. `exit_code` is the process exit code, so exits 2 and 3 (which have no verdict) are `error`.
- `reason` appears only when there is one: `dump_newer_than_server`, `unreadable_archive`, `extension_unavailable`, `extension_needs_superuser`, `timeout`, `interrupted`, `usage` or `not_implemented`. Readers must ignore a reason they do not know; more may be added.
- `backup` is left out when nothing was fetched, `server` before the database exists, and `steps` and `checks` are always lists.
- `steps` says how long each step took, in whole milliseconds, in the order they ran: `fetch`, `provision`, `preflight`, `restore`, `checks`. Only steps that started are listed, so a run that stopped early lists fewer. A step that failed, or was cut off by the timeout or a signal, is listed with the time up to that moment. Each check also has its own `duration_ms`. A check's `value` is the exact number its query returned, so a large count is never rounded; it is left out when the check got no number. `last_modified` is the object's upload time.
- Times are UTC with exactly three fractional digits. The report holds names, sizes, times and counts, never row data, SQL, error text or a DSN.
- `schema_version` changes only when a field is removed or renamed. Adding a field does not change it.

### How long a restore takes

A successful run prints one line, for example `restore took 4m12s` (milliseconds under a second). It is the `restore` step of the report: the time `pg_restore` needed to load this backup into an empty database. A restore that failed prints no such line, because it says nothing about recovery.

Read it as a **lower bound** on recovering this backup, and only for the restore step. It was measured on the machine that ran kenshoo, with an empty database and an idle server, so a production server with other hardware or load can be slower. It also leaves out everything around the restore: noticing the failure, downloading the backup (the `fetch` step shows that part for this run), provisioning a server, and pointing the application at the new database. Use it to see how restore time grows with backup size, not as a recovery-time promise.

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

kenshoo runs `pg_restore`, so it must be on `PATH`. Use a client with the same major version as the throwaway server and the server that produced the dump. A newer `pg_dump` can write statements an older server rejects (`pg_dump` 18 writes `SET transaction_timeout`, which a 16 server refuses), and `pg_restore` then fails.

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
