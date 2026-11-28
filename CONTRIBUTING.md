# Contributing

Thanks for helping. kenshoo is small on purpose, so a short conversation before a big change saves everyone time: please open an issue first for anything larger than a bug fix.

## Build and test

You need Go (the version in `go.mod` or newer).

    go vet ./...
    go test ./...

The end-to-end test needs a real PostgreSQL 16 server and the PostgreSQL 16 client tools (`pg_dump`, `pg_restore`). Without them it is skipped locally; CI fails instead of skipping, so a skipped run is not a pass.

    brew install postgresql@16
    export PATH="$(brew --prefix postgresql@16)/bin:$PATH"
    docker run -d --name kenshoo-test-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:16
    export KENSHOO_TEST_PG_DSN='postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable'
    go test ./...

On Linux, install `postgresql-client-16` from your package manager instead of using brew.

## Pull requests

- Keep them small: one change, one reason.
- A bug fix starts with a test that fails without the fix. Please check that it can fail (break the fix in a scratch copy and run the test).
- Run `gofmt -l .`, `go vet ./...` and `go test ./...` before pushing. CI also runs `staticcheck` and `govulncheck`.
- Never put real DSNs, credentials or backup contents in an issue, a test or a log excerpt.

## Security

Do not report vulnerabilities in a public issue. See [SECURITY.md](SECURITY.md).
