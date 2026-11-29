# Observed-behavior conformance suite

The analyzer never connects to a database. This suite does, because a rule
matrix is only trustworthy if its claims are checked against real Postgres.

It runs a representative set of statements against Postgres 14–18 and checks:

- the analyzer's reported `lock` and `rewrite` values;
- whether the heap's `pg_class.relfilenode` changed;
- whether any index `relfilenode` changed (or a new index appeared);
- whether the statement blocked behind an open reader (`ACCESS SHARE`) or
  writer (`ROW EXCLUSIVE`), using `lock_timeout`.

The cases live in [`cases.json`](cases.json). Each one names the expected rule,
lock mode, rewrite label, physical rewrite behavior, and blocker outcome.

## Run locally

Start any Postgres 14–18 instance and build the analyzer:

```bash
go build -o bin/migrate-check ./cmd/migrate-check
```

Then:

```bash
cd conformance
DATABASE_URL='postgres://postgres:postgres@localhost:5432/mc?sslmode=disable' \
MIGRATE_CHECK_BIN="$PWD/../bin/migrate-check" \
go test -v ./...
```

The suite creates and drops a dedicated `mc_conformance` schema. It writes
`corpus/observed/pg<major>.json` when it finishes.

## CI

[`.github/workflows/conformance.yml`](../.github/workflows/conformance.yml)
runs the suite against `postgres:14` through `postgres:18` and uploads each
observed report as an artifact.

## Why some lock probes are skipped

`CREATE INDEX CONCURRENTLY` and `REINDEX ... CONCURRENTLY` take
`SHARE UPDATE EXCLUSIVE`, which is compatible with reads and writes, but they
also wait for open snapshots. A simple lock probe would time out for the wrong
reason, so those cases assert the physical index build and leave the lock mode
to the matrix and the conflict tests.
