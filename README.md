# migrate-check

**Your migration passes review, then takes down prod at 2am.**

`migrate-check` reads the SQL, checks it against your real table sizes and Postgres
version, and tells you in ~20ms what it locks, whether it rewrites the table, and
whether a 5ms lock will queue behind a 40s query.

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

Prebuilt binaries (recommended):

```bash
brew install migrate-check/tap/migrate-check   # coming with v0.1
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

## Verdicts

| Verdict | Meaning | CI |
|---|---|---|
| `SAFE` | No rewrite, no blocking lock, or a proven-fast metadata change | pass |
| `GUARDED` | Brief `ACCESS EXCLUSIVE` on a large table — safe only with `lock_timeout` | pass (warn) |
| `UNSAFE` | Rewrite, or an O(rows) scan under a blocking lock on a large table | **fail** |
| `BLOCKED` | Will error at runtime, e.g. `CONCURRENTLY` inside a transaction | **fail** |

Exit codes: `0` clean, `1` findings at or above `--fail-on`, `2` usage or I/O error.

## What this tool will never claim

1. It will never predict wall-clock seconds. It tells you the mechanism and the
   size; your hardware decides the duration.
2. It will never say `SAFE` without size data for an `ACCESS EXCLUSIVE` statement.
3. It will never emit a rewrite that silently drops concurrent writes. Type
   changes are labeled **requires an app deploy**.
4. It will never replace your migration runner.

## Status

Week 1 of the v0.1 plan is complete:

- 26 rules across `ALTER TABLE`, indexes, constraints and rewrites
- 33 corpus fixtures, including the no-false-`SAFE` gate
- `--schema` + `--stats` sizing, transaction-block detection
- text and JSON output, CI-friendly exit codes
- ~20ms per run, ~8MB static-ish binary

Next: PG 14–18 version matrix, baseline/suppression files, SARIF, GitHub Action.

## Development

```bash
go test ./...        # corpus + rule contract tests
go vet ./...
gofmt -l .
```

Every rule in `internal/rules` must name at least one corpus case in `Fixtures`.
A rule with no fixture fails the build. That is the no-false-`SAFE` contract.

See `docs/DECISIONS.md` for why the parser is cgo and why unknown never means safe.

## License

MIT
