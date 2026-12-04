# Checking your setup: `kenshoo doctor`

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
  "kenshoo_version": "0.2.1",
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
