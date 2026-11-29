## What changed

<!-- Describe the behavior change, not just the files. -->

## Why

<!-- Link the issue or explain the failure mode. -->

## Testing

- [ ] `gofmt -l .` prints nothing
- [ ] `go vet ./...`
- [ ] `go test ./...`
- [ ] Conformance suite (if a lock, rewrite, or scan claim changed)

## Rule checklist

- [ ] Every new or changed rule has a fixture in `corpus/cases.json`
- [ ] Unclassified DDL still surfaces as `pg.unclassified`
- [ ] No path can report a dangerous statement as `SAFE`
- [ ] `CHANGELOG.md` updated (mark `safe-tightening` or `breaking`)
