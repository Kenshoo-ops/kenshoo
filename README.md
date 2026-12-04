# kenshoo

**Prove your backups actually restore.**

kenshoo (from the Japanese 検証, *kenshō*, "verification") restores your latest database backup into a throwaway database, runs checks against the restored data, and reports whether the backup is really usable. A backup job that finishes with "success" only proves a file was written. kenshoo proves the file works.

> **Status: early development, current release v0.2.2.** It verifies `pg_dump -Fc` backups from S3-compatible storage end to end and ships as a signed container image and a Helm chart. It has run on a k3d cluster with a self-hosted S3 store, not yet against a cloud object store. Metrics and alerts are not built yet.

## Why

Most teams take backups. Far fewer ever restore them, and the usual way to find out a backup is broken is during an incident. Backups fail silently: a truncated file, a schema change, a missing extension, a full disk, an expired key. kenshoo turns "can we recover?" into something you measure continuously.

## How it works

Each run is one short-lived job:

1. Find the newest backup in storage and download it.
2. Create an empty database on a throwaway PostgreSQL server.
3. Restore the backup into it, as a one-off role with no superuser rights.
4. Run your checks: SQL queries with an expected result, plus built-in checks.
5. Report the verdict in the logs, the exit code and a JSON report.
6. Drop the database and the role.

The main signal is **time since the last verified restore**: the number that tells you whether you could recover right now.

## Quick start

Copy [examples/kenshoo.example.yaml](examples/kenshoo.example.yaml) and adapt it. Then point kenshoo at a throwaway PostgreSQL server and the bucket's credentials:

```sh
go install github.com/Kenshoo-ops/kenshoo/cmd/kenshoo@latest

export KENSHOO_ADMIN_DSN='postgres://postgres:secret@localhost:5432/postgres'   # the throwaway server
export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=...                        # read access to the backups

kenshoo doctor --config kenshoo.yaml   # check the setup first
kenshoo --config kenshoo.yaml          # one verification run
```

`pg_restore` must be on `PATH`, with the same major version as the server. On Kubernetes, use the Helm chart instead: see [Run it on Kubernetes](docs/kubernetes.md).

## Exit codes

- **0**: verified, the backup restored and every check passed
- **1**: kenshoo could not judge the backup (setup, storage, timeout). Never means "the backup is bad"
- **2**: bad usage
- **3**: backup type not implemented
- **4**: no backup in the store
- **5**: the backup could not be restored
- **6**: restored, but a check failed

Details and the JSON report: [Exit codes and the JSON report](docs/output.md).

## Documentation

- [Configuration](docs/configuration.md): the config file, built-in checks, checks on the backup itself
- [Results store and `kenshoo history`](docs/results-store.md): keep a report of every run
- [Exit codes and the JSON report](docs/output.md)
- [Checking your setup: `kenshoo doctor`](docs/doctor.md)
- [Run it on Kubernetes](docs/kubernetes.md): the Helm chart
- [Restore isolation](docs/restore-isolation.md): the one-off role and the NetworkPolicy
- [Troubleshooting](docs/troubleshooting.md): failed restores, client versions, extensions

## Scope

Version 1 verifies PostgreSQL backups made with `pg_dump -Fc`, stored in S3-compatible object storage, as a Kubernetes CronJob. Next: Prometheus metrics and alerts. Later: point-in-time recovery (WAL-G, pgBackRest), other engines and storage backends.

kenshoo only *verifies* backups. It does not take or manage them.

## Part of a larger project

kenshoo is the verifier in the [Kenshoo-ops](https://github.com/Kenshoo-ops) organization. [kenshoo-workflows](https://github.com/Kenshoo-ops/kenshoo-workflows) builds, scans and signs its image, and [kenshoo-platform](https://github.com/Kenshoo-ops/kenshoo-platform) runs it on a cluster that refuses unsigned images. A tool that reads production backups should itself be deployed safely.

## Contributing

Issues and ideas are welcome. Please open an issue before a large change. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to build and test.

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
