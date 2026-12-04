# Troubleshooting

## Debugging a failed restore

By default a failed restore reports only `pg_restore`'s exit status, because its output can quote rows from the backup. To see it, run again with `KENSHOO_DEBUG_RESTORE=1`. The output is then added to the error, quoted on one line. Treat it as sensitive.

## Client tools

kenshoo runs `pg_restore`, so it must be on `PATH`. Use a client with the same major version as the throwaway server and the server that produced the dump. A newer `pg_dump` can write statements an older server rejects (`pg_dump` 18 writes `SET transaction_timeout`, which a 16 server refuses), and `pg_restore` then fails. [`kenshoo doctor`](doctor.md) compares the client's major version with the server's before the first run.

## Backups this environment cannot restore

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
