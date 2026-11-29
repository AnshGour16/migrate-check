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

---

## ADR-006: suppression is visible, never silent

**Decision:** an inline `-- migrate-check: ignore` comment or a baseline file can
stop a finding from failing CI. It cannot remove the finding from the report.
Suppressed findings are printed with `[suppressed: inline|baseline]`, counted in
the summary, and included in JSON and SARIF with a suppression record.

**Why:** the first thing every team asks for is a way to turn the tool on without
fixing years of migrations. The dangerous version of that feature is a mechanism
that hides an unsafe statement from the reviewer as well as from the exit code.
That converts a safety tool into a rubber stamp. Visibility keeps the escape
hatch honest: the reviewer still sees `UNSAFE`, and can ask why it was accepted.

**Consequences:**

- Baseline entries fingerprint file + rule + normalized SQL. Reformatting is
  stable; editing the statement re-surfaces it. A stale baseline fails open
  (toward review), not closed.
- Parse errors are never suppressible. A file the tool cannot read must not pass.
- The output has three states, not two: pass, fail, and accepted-but-visible.

---

## ADR-007: release binaries are built natively, not cross-compiled

**Decision:** the release workflow builds on a matrix of native runners
(Linux amd64/arm64, macOS amd64/arm64, Windows amd64) instead of one
cross-compiling job.

**Why:** cgo cannot be cross-compiled without a target C toolchain and sysroot.
The usual shortcut — `zig cc` — adds a second toolchain to the release path and
is another thing that can silently produce a broken binary. Native runners make
the build boring, which is what a release build should be. `-trimpath` and
`-ldflags "-s -w"` keep the binary reproducible and small.

**Consequence:** a release takes five runners instead of one. That is acceptable
for a CLI that ships a handful of times per month. `go install` still requires a
local C compiler, which the README states up front.

---

## ADR-008: observed behavior is a CI oracle, not a runtime dependency

**Decision:** `conformance/` runs representative statements against real
Postgres 14–18 in CI and compares the rule matrix to `relfilenode` changes and
lock waits. It is a separate Go module and a separate workflow.

**Why:** ADR-005 derives lock and rewrite facts statically. The only way to know
the matrix is still right is to execute it. Keeping the harness in a separate
module means the CLI and `go install` never depend on a database driver.

**Consequence:** CI needs Docker service containers. The suite writes
`corpus/observed/pg<major>.json` artifacts, so a disagreement between the
matrix and reality is reviewable. A failing conformance check blocks PRs;
direct pushes still run it immediately after the push.

---

## ADR-009: Homebrew installs the release archive, not a source build

**Decision:** the tap formula installs the prebuilt `migrate-check` binary from
the GitHub release, with per-platform URLs and SHA256 checksums.

**Why:** building from source would require Go and a C compiler on every
Homebrew user's machine, defeating the "one binary" install path. The release
archives are already native, checksummed, and tested.

**Consequence:** the formula is pinned to a release tag and must be bumped with
each release. A macOS CI job installs it on Intel and Apple Silicon and runs
`brew test`.

