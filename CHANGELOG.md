# Changelog

All notable changes are recorded here. Rule changes are labeled:

- `safe-tightening` — a migration that used to pass may now warn or fail.
- `breaking` — a rule ID, flag, or output field changed.

## v0.2.1 — 2026-11-29

### Fixed

- `ADD COLUMN ... DEFAULT timeofday()` is `UNSAFE`: `timeofday()` is volatile,
  so Postgres rewrites the table. It was previously misclassified as a
  non-volatile fast default (`safe-tightening`).

## v0.2.0 — 2026-11-29

### Added

- `CREATE TABLE`, `DROP TABLE`, `TRUNCATE`, `REINDEX`, `SET LOGGED`/`SET
  UNLOGGED`, `SET ACCESS METHOD`, `DROP CONSTRAINT` and `DROP DEFAULT` are now
  classified. Unhandled `ALTER TABLE` subcommands and non-table `DROP`
  statements surface as `pg.unclassified` (`GUARDED`); they can no longer pass
  silently.
- `ADD COLUMN` now detects identity and `GENERATED ... STORED` columns, plus
  inline `PRIMARY KEY` / `UNIQUE` / `EXCLUDE` / `REFERENCES` constraints.
  `ADD CONSTRAINT ... USING INDEX` is recognized as metadata-only.
- Inline suppression: `-- migrate-check: ignore <rule>...`, bare `ignore`, and
  `ignore-file`. Suppressed findings stay visible and are counted separately.
- Baseline files: `--write-baseline` and `--baseline`. Fingerprints cover file,
  rule, and normalized SQL, so reformatting is stable and edits re-surface.
- SARIF 2.1.0 output via `--format sarif`, including suppression records.
- PG 14–18 version-matrix tests and a PG 10 regression fixture for pre-11
  `ADD COLUMN ... DEFAULT` rewrites.
- Composite GitHub Action that downloads the release binary (no Go or compiler
  in the consumer's workflow).
- Native release pipeline for Linux, macOS, and Windows on amd64/arm64.

### Fixed

- Leading comments no longer leak into the reported SQL or the baseline
  fingerprint; line numbers now point at the statement, not its comment.
- Baseline paths are normalized with an absolute base, fixing a Windows-only
  `filepath.Rel` failure.
- Parse-error SARIF results now define their own rule instead of reusing
  `ruleIndex: 0`.

## v0.1.0

### Added

- Static analyzer for Postgres migrations: 26 rules, 33 corpus fixtures.
- Size-aware verdicts (`SAFE`, `GUARDED`, `UNSAFE`, `BLOCKED`) from `--stats`.
- Schema-aware type changes from `--schema`; binary-coercible changes are `SAFE`.
- Transaction-block detection: `CONCURRENTLY` inside `BEGIN` is `BLOCKED`.
- Text and JSON output, `--fail-on`, `--threshold-rows/bytes`, `--assume-tx`,
  `--ascii`, `rules`, `debug`, and `version` commands.
