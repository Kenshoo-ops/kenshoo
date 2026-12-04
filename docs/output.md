# Exit codes and the JSON report

## Throwaway server and exit codes

kenshoo restores into a database it creates itself on a throwaway PostgreSQL server and drops it afterwards. It never touches any other database. Set `KENSHOO_ADMIN_DSN` to that server (a superuser, or a role with `CREATEDB` and `CREATEROLE`); the server's major version must equal `target.version`.

| Exit code | Meaning | `reason` in the JSON report |
|---|---|---|
| 0 | Verified: restored and every check passed | none |
| 1 | kenshoo itself failed (configuration, storage, database, timeout), or this environment cannot restore this backup (see [Backups this environment cannot restore](troubleshooting.md#backups-this-environment-cannot-restore)): it could not judge the backup | `timeout`, `interrupted`, `dump_newer_than_server`, `extension_unavailable`, `extension_needs_superuser`, or none |
| 2 | Bad usage, for example `KENSHOO_ADMIN_DSN` is not set, or a stray word after the flags | `usage` |
| 3 | Restoring this backup type is not implemented yet | `not_implemented` |
| 4 | The store holds no backup | none |
| 5 | The backup could not be restored: the backup is bad | `unreadable_archive`, or none |
| 6 | Restored, but a check failed (a data check, or `backup-age` or `backup-size`): the backup is bad | none |

Exit 1 is the one to read twice: it means "could not judge", never "the backup is bad". The `reason` tells a person or a program which kind of "could not judge" it was, without parsing log lines (see [Machine-readable output](#machine-readable-output)). A run that failed for another cause (a wrong password, an unreachable store) is exit 1 with no `reason`.

[`kenshoo doctor`](doctor.md) uses only 0 (no check failed), 1 (a check failed) and 2 (bad usage). [`kenshoo history`](results-store.md) uses 0 (read), 1 (could not read) and 2 (bad usage).

## Machine-readable output

Every run builds one report. By default it only exists inside kenshoo and the output is the same as ever. Two flags let a program read it:

- `--format json` prints the report on stdout and **nothing else**, so it can be piped straight into `jq`. The progress lines that normally go to stdout go to stderr instead.
- `--report <path>` also writes the report to a file, with or without `--format json`. The file has mode `0600`, also when it already existed with another mode. A symbolic link, a device or a named pipe is refused, and an existing regular file is replaced. If the file cannot be written, kenshoo prints a warning and the exit code is unchanged: losing the report never changes what the run found.

`--version`, `--validate` and a flag error have no report and always answer in plain text. Every other run has one, even a run that ends early, so a timeout or a missing `KENSHOO_ADMIN_DSN` still produces JSON.

```json
{
  "schema_version": 1,
  "kenshoo_version": "0.2.2",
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

## How long a restore takes

A successful run prints one line, for example `restore took 4m12s` (milliseconds under a second). It is the `restore` step of the report: the time `pg_restore` needed to load this backup into an empty database. A restore that failed prints no such line, because it says nothing about recovery.

Read it as a **lower bound** on recovering this backup, and only for the restore step. It was measured on the machine that ran kenshoo, with an empty database and an idle server, so a production server with other hardware or load can be slower. It also leaves out everything around the restore: noticing the failure, downloading the backup (the `fetch` step shows that part for this run), provisioning a server, and pointing the application at the new database. Use it to see how restore time grows with backup size, not as a recovery-time promise.
