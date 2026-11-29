# migrate-check

[![ci](https://github.com/AnshGour16/migrate-check/actions/workflows/ci.yml/badge.svg)](https://github.com/AnshGour16/migrate-check/actions/workflows/ci.yml)
[![conformance](https://github.com/AnshGour16/migrate-check/actions/workflows/conformance.yml/badge.svg)](https://github.com/AnshGour16/migrate-check/actions/workflows/conformance.yml)
[![release](https://img.shields.io/github/v/release/AnshGour16/migrate-check)](https://github.com/AnshGour16/migrate-check/releases/latest)
[![license](https://img.shields.io/github/license/AnshGour16/migrate-check)](LICENSE)

**Your migration passes review, then takes down prod at 2am.**

`migrate-check` reads the SQL, checks it against your real table sizes and Postgres
version, and tells you in ~20ms what it locks, whether it rewrites the table, and
why a brief lock can still stall the site.

No Docker. No database connection. One binary.

```text
$ migrate-check check migrations/0042.sql --schema prod-schema.sql --stats prod-stats.json

migrations/0042.sql
  line 1  ALTER TABLE users ALTER COLUMN age TYPE bigint
  ├─ lock:     ACCESS EXCLUSIVE  (blocks SELECT, INSERT, UPDATE, DELETE)
  ├─ rewrite:  heap + indexes
  ├─ subject:  users  (12.4M rows / 9.1GB)
  └─ rule:     pg.alter-type.rewrite
     verdict:  UNSAFE
     This type change is not binary-coercible: Postgres copies the heap and rebuilds
     every index under ACCESS EXCLUSIVE.
     fix:  expand/contract — requires an app deploy, not a pure-SQL fix
```

## Why this exists

Every other migration linter answers *"is this pattern risky?"* — generic advice,
the same on a 500-row table and a 12M-row table. Developers learn to ignore it.

This tool answers *"is this risky for **my** table, on **my** Postgres version?"*

Two failure modes it models that linters usually miss:

1. **A rewrite holds the lock for its entire duration.** `int → bigint` is not
   binary-coercible, so Postgres copies the heap and rebuilds every index under
   `ACCESS EXCLUSIVE`. Reads and writes are dead until it finishes.
2. **The lock queue is the outage, not the lock.** A 4ms `ADD COLUMN` still
   requests `ACCESS EXCLUSIVE`. If one analytics query is already running, the
   `ALTER` waits — and every query behind it waits too. The tool tells you to
   wrap brief DDL in `lock_timeout` and retry.

## The four claims

Each one is testable, and each is covered by a corpus fixture:

| Claim | Why it matters |
|---|---|
| **Size-aware severity** | The same migration is `SAFE` at 5k rows and `UNSAFE` at 12M |
| **Lock-queue guidance** | A 4ms lock can still cause a 40s outage |
| **Transaction-block detection** | `CREATE INDEX CONCURRENTLY` inside `BEGIN` is a runtime error |
| **Version-correct rules** | `ADD COLUMN ... DEFAULT` rewrites on 10, not on 11+ |

## Install

Homebrew (macOS and Linux, Intel and Apple Silicon):

```bash
brew install AnshGour16/migrate-check/migrate-check
migrate-check version
```

Prebuilt binaries are attached to every release (Linux, macOS, Windows;
amd64 and arm64):

```bash
curl -fsSL https://github.com/AnshGour16/migrate-check/releases/latest/download/migrate-check_linux_amd64.tar.gz \
  | tar -xz -C /usr/local/bin migrate-check
migrate-check version
```

Build from source. The parser is libpg_query, so **cgo and a C compiler are
required**:

```bash
CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o bin/migrate-check ./cmd/migrate-check
```

On Windows, use the helper script, which finds the 64-bit toolchain:

```powershell
.\scripts\dev.ps1 build
```

## Usage

```bash
# one file
migrate-check check migrations/0042.sql

# a whole directory
migrate-check check migrations/

# with real table sizes
migrate-check check migrations/ --schema prod-schema.sql --stats prod-stats.json

# fail on warnings too
migrate-check check migrations/ --fail-on guarded

# machine-readable
migrate-check check migrations/ --format json

# SARIF for GitHub code scanning
migrate-check check migrations/ --format sarif > migrate-check.sarif

# accept today's findings, then fail only on new ones
migrate-check check migrations/ --write-baseline .migrate-check-baseline.json
migrate-check check migrations/ --baseline .migrate-check-baseline.json

# see the matrix
migrate-check rules --pg-version 16

# inspect the parse tree (contributors)
migrate-check debug migrations/0042.sql
```

### Inputs

`--schema` accepts ordinary SQL — typically `pg_dump --schema-only`. It supplies
column types, which is how the tool knows whether a type change is
binary-coercible. It carries no row counts.

`--stats` is three numbers per table:

```json
{
  "generated_at": "2026-11-28T00:00:00Z",
  "tables": {
    "users": { "rows": 12400000, "bytes": 9800000000 }
  }
}
```

Generate it without touching row data:

```sql
SELECT json_build_object(
  'generated_at', now(),
  'tables', json_object_agg(
    relname,
    json_build_object('rows', reltuples::bigint, 'bytes', pg_total_relation_size(oid))
  )
)
FROM pg_class
WHERE relkind = 'r' AND relnamespace = 'public'::regnamespace;
```

Stats older than 30 days are treated as unknown. Missing size data caps an
`ACCESS EXCLUSIVE` statement at `GUARDED` — it can never be reported `SAFE`.

### Suppressing a finding

Inline, on the line before the statement or trailing it:

```sql
-- migrate-check: ignore pg.create-index.nonconcurrent
CREATE INDEX idx_users_email ON users (email);
```

`ignore` with no rule IDs suppresses every rule for that statement;
`ignore-file` suppresses the whole file. Suppressed findings are still printed
and counted — they just do not fail the build. Parse errors cannot be suppressed.

For an existing repository, accept today's findings once:

```bash
migrate-check check migrations/ --write-baseline .migrate-check-baseline.json
git add .migrate-check-baseline.json
```

The baseline stores a fingerprint of file + rule + normalized SQL. Reformatting
a statement keeps it suppressed; changing it re-surfaces the finding. Deleting
the baseline is the fastest way to re-audit everything.

## Verdicts

| Verdict | Meaning | CI |
|---|---|---|
| `SAFE` | No rewrite, no blocking lock, or a proven-fast metadata change | pass |
| `GUARDED` | Brief `ACCESS EXCLUSIVE` on a large table — safe only with `lock_timeout` | pass (warn) |
| `UNSAFE` | Rewrite, or an O(rows) scan under a blocking lock on a large table | **fail** |
| `BLOCKED` | Will error at runtime, e.g. `CONCURRENTLY` inside a transaction | **fail** |

Exit codes: `0` clean, `1` findings at or above `--fail-on`, `2` usage or I/O error.

## GitHub Actions

The repository ships a composite action. It downloads the release binary for the
runner's OS and architecture — no Go, no compiler, no Docker in your workflow.

```yaml
name: migrations

on: [pull_request]

permissions:
  contents: read
  security-events: write

jobs:
  migrate-check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - id: mc
        uses: AnshGour16/migrate-check@v0.2.2
        with:
          files: migrations
          schema: prod-schema.sql
          stats: prod-stats.json
          format: sarif

      - uses: github/codeql-action/upload-sarif@v3
        if: always()
        with:
          sarif_file: ${{ steps.mc.outputs.sarif-file }}
```

`stats` is optional, but without it every `ACCESS EXCLUSIVE` statement is capped
at `GUARDED` — the action cannot prove a table is small.

## Tested against real Postgres

The analyzer never connects to a database. The project's CI does. The
[`conformance/`](conformance) suite runs representative statements against
Postgres 14–18 and checks the rule matrix against observed behavior:

- did the table's `pg_class.relfilenode` change (heap rewrite)?
- did any index `relfilenode` change (index rebuild)?
- did the statement block behind an open reader or writer (`lock_timeout`)?

The results are committed under [`corpus/observed/`](corpus/observed) and
regenerated for every Postgres major version. Users never need Docker; only the
project's CI does.

## What this tool will never claim

1. It will never predict wall-clock seconds. It tells you the mechanism and the
   size; your hardware decides the duration.
2. It will never say `SAFE` without size data for an `ACCESS EXCLUSIVE` statement.
3. It will never emit a rewrite that silently drops concurrent writes. Type
   changes are labeled **requires an app deploy**.
4. It will never replace your migration runner.
5. It will never hide a suppressed finding. Suppression changes the exit code,
   not the report.
6. It will never pretend to analyze data changes. `UPDATE`, `INSERT`, `DELETE`,
   and `CREATE TABLE AS SELECT` are out of scope; only schema and maintenance
   statements are classified. Batch and time-limit backfills yourself.

## Status

v0.2.2 is the latest release. The analyzer ships:

- 37 rules across `ALTER TABLE`, indexes, constraints, rewrites, `DROP`,
  `TRUNCATE` and `REINDEX`
- 50 corpus fixtures, including the no-false-`SAFE` gate and one case per rule
- every unclassified `ALTER TABLE` subcommand surfaces as `pg.unclassified`
  instead of passing silently
- PG 14–18 version matrix, plus a PG 10 regression fixture for pre-11 defaults
- inline suppression and baseline files, both visible in output
- text, JSON, and SARIF 2.1.0 output
- composite GitHub Action and a native release pipeline
- ~24ms per run, ~9MB binary

The repository also includes:

- observed-behavior conformance suite: 17 cases against real Postgres 14–18
- Homebrew tap with prebuilt macOS and Linux binaries
- Dependabot for the Go modules and GitHub Actions

## Development

```bash
go test ./...        # corpus + rule contract tests
go vet ./...
gofmt -l .
```

Every rule in `internal/rules` must name at least one corpus case in `Fixtures`.
A rule with no fixture fails the build. That is the no-false-`SAFE` contract.

The conformance suite is a separate module and needs a running Postgres:

```bash
go build -o bin/migrate-check ./cmd/migrate-check
cd conformance
DATABASE_URL='postgres://postgres:postgres@localhost:5432/mc?sslmode=disable' \
  MIGRATE_CHECK_BIN="$PWD/../bin/migrate-check" \
  go test -v ./...
```

See `docs/DECISIONS.md` for why the parser is cgo, why unknown never means safe,
and why observed behavior is a CI oracle rather than a runtime dependency.

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the invariants, development setup,
and the rule-plus-fixture workflow. Security reports go through
[`SECURITY.md`](SECURITY.md), not public issues. This project follows the
[`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md).

## License

MIT
