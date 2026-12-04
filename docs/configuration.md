# Configuration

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
results:                        # optional: keep a report of every run, see results-store.md
  storage:
    type: s3
    bucket: kenshoo-results     # not the backup bucket, or at least not under the backup prefix
    region: <region>
    prefix: runs/
limits:
  restore_timeout: 15m
```

## Built-in checks

A check can be `builtin: <name>` instead of `sql` and `expect`. It is named after itself unless you give it a `name`. It runs against the restored database like any other check, in the same read-only transaction, and shows in the report with its own `value`.

`no_empty_tables` fails when a user table has no rows. `value` is the number of empty tables and `expect` is `= 0`. The output says only that number: table names are never printed, in the report or anywhere else, because a table name can be sensitive.

- `ignore` lists the tables that are meant to be empty, as `table` or `schema.table`. A bare name matches that table in every schema. Entries are plain identifiers (letters, digits, `_`, `$`) and case matters: `Sessions` is not `sessions`. A table whose name needs quotes cannot be ignored by name.
- It counts ordinary tables and partitioned tables. A partition is not counted on its own, because an empty future partition is normal; its parent covers it.
- Not counted: system schemas, tables that belong to an extension (PostGIS keeps an empty `spatial_ref_sys`), views, and tables with `FORCE ROW LEVEL SECURITY`: the role that runs the checks may see no rows in such a table even when it has some, so kenshoo cannot judge it.
- A table that was restored but whose rows were lost is exactly what this catches, and so is a table the application never filled. Put the second kind under `ignore`.

There is no built-in check for invalid indexes: `pg_dump` does not write an invalid index into a backup, so after a restore from a pg_dump backup it could never fail.

## Checks on the backup itself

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
