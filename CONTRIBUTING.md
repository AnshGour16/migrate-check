# Contributing

Thanks for helping make Postgres migrations safer.

## The contract

Every change must preserve these invariants:

1. **No false `SAFE`.** If the tool cannot prove a statement is fast, it reports
   `GUARDED` or higher.
2. **Every rule has a fixture.** A rule with no corpus case fails `go test`.
3. **Unclassified DDL surfaces.** Unknown `ALTER TABLE` subcommands become
   `pg.unclassified`, never silence.
4. **Parse errors are never suppressible.**
5. **Suppression stays visible.** Suppressed findings are printed and counted.

## Setup

Requirements: Go 1.26+ and a C compiler. The parser is libpg_query via cgo.

Linux and macOS:

```bash
make build
make test
```

Windows:

```powershell
.\scripts\dev.ps1 build
.\scripts\dev.ps1 test
```

## Before opening a pull request

```bash
gofmt -l .          # must print nothing
go vet ./...
go test ./...
```

If you changed a lock, rewrite, or scan claim, add or update a case in
`conformance/cases.json` and run the conformance suite against a real
Postgres 14–18:

```bash
go build -o bin/migrate-check ./cmd/migrate-check
cd conformance
DATABASE_URL='postgres://postgres:postgres@localhost:5432/mc?sslmode=disable' \
  MIGRATE_CHECK_BIN="$PWD/../bin/migrate-check" \
  go test -v ./...
```

## Adding a rule

1. Add the rule to `internal/rules/rules.go` with a stable ID, severity, lock,
   rewrite/scan flags, message, safe form, and at least one fixture name.
2. Add the fixture to `corpus/cases.json`. The fixture must assert the exact
   finding set.
3. Run `go test ./...`. `TestEveryRuleHasAFixture` and
   `TestEveryKindIsClassified` must pass.
4. Add a conformance case if the rule makes a physical claim (rewrite or lock
   behavior).
5. Update `CHANGELOG.md`. Mark safe-tightening changes explicitly.

## Changing output

Rule IDs, JSON field names, exit codes, and CLI flags are public API. A change
to any of them is `breaking` in the changelog and needs a major or minor
release.

## Commits and pull requests

Keep pull requests focused. Describe the behavior change, the Postgres version
it applies to, and how you tested it. Include a fixture for every rule change.
Do not mix refactors with rule changes.

## Releases

Maintainers tag `vX.Y.Z` on `main`. The release workflow builds native binaries
for Linux, macOS, and Windows, publishes checksums, and attaches them to the
GitHub release. The Homebrew formula is then bumped to the new tag with the
published checksums.
