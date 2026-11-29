# Architecture decisions

Short records of the choices that are expensive to reverse.

---

## ADR-001: libpg_query via cgo, not a regex parser and not WASM

**Decision:** parse with `github.com/pganalyze/pg_query_go/v6`, which compiles
libpg_query (PostgreSQL's actual C parser) via cgo.

**Alternatives measured:**

| Option | Cold start | Grammar fidelity | Build |
|---|---|---|---|
| Hand-written regex/tokenizer | ~0ms | poor | trivial |
| CockroachDB pure-Go parser | ~5ms | PG 12-era, gaps | trivial |
| libpg_query via WASM (wazero) | **~1100ms** | exact | trivial, no cgo |
| libpg_query via cgo | **~20ms** | exact | needs a C toolchain |

**Why cgo won:** the product's claim is instant feedback. A 1.1s cold start on
every invocation is not instant, and the WASM module is recompiled on each
process start because the library does not enable a compilation cache. The cgo
build is 24ms end-to-end on Windows and 8MB. Build complexity is paid by
maintainers, not users, because releases ship prebuilt binaries.

**Consequence:** `go install` and source builds require a C compiler. Documented
in the README. Release builds run on native runners (goreleaser), not cross-compiled.

---

## ADR-002: fail closed

**Decision:** the tool may be wrong in the direction of "this needs review." It
may never be wrong in the direction of "this is safe."

Concretely:

- Unparseable SQL is `BLOCKED`, never skipped.
- Missing table size caps an `ACCESS EXCLUSIVE` statement at `GUARDED`.
- Stale stats (>30 days) are treated as missing.
- Unknown default functions are treated as volatile, because a volatile default
  rewrites the table.
- An unrecognized `ALTER TABLE` subcommand is `GUARDED`, not ignored.

**Why:** a false `SAFE` is the only unrecoverable failure mode for a safety tool.
It is the bug that gets the tool uninstalled after an incident, and it is worse
than no tool at all because it transfers blame to the reviewer.

**Consequence:** the tool will occasionally be more conservative than a human
expert. The escape hatch is a documented suppression (planned for v0.1), not a
silent downgrade.

---

## ADR-003: rules are the API

**Decision:** rule IDs are stable and namespaced (`pg.<area>.<issue>`). The
ruleset is versioned separately from the binary.

**Why:** a rule change that flips a passing CI run to failing breaks someone's
build on a Tuesday. That is a breaking change, not an improvement. Users need to
pin the matrix the same way they pin a linter config.

**Consequence:** every rule change needs a changelog entry labeled
`safe-tightening` or `breaking`. `--rules-version` is planned.

---

## ADR-004: schema and stats are separate inputs

**Decision:** `--schema` takes SQL; `--stats` takes a tiny JSON file.

**Why:** `pg_dump --schema-only` carries structure but no row counts. The
original plan treated a schema dump as sufficient, which would have left the
tool unable to size any table — turning every verdict into `GUARDED`.

Splitting the inputs also avoids the adoption wall of a production VPC agent.
The stats query returns three numbers per table, contains no row data, and can
be committed or uploaded as a CI artifact.

**Consequence:** stats can go stale. That is handled explicitly (ADR-002) rather
than assumed away.

---

## ADR-005: the Docker prover is a test oracle, not a feature

**Decision:** no Docker in the product. The mechanical claims (lock mode,
rewrite) are derived from the AST plus catalog facts in ~1ms.

**Why:** the v1 pitch measured wall-clock time on synthetic rows, which measures
the CI runner's disk, not production. The deterministic facts — does this
rewrite, what lock does it take — do not need a database.

**Consequence:** the rule matrix needs a conformance suite to stay honest. That
suite runs in the project's CI against PG 14–18 and asserts observed
`relfilenode` changes and lock waits. Users never pay that cost.
