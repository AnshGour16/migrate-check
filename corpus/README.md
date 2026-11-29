# Corpus

`cases.json` is the contract behind the tool's only promise: **it never reports
a dangerous migration as safe.**

Each case is self-contained:

```json
{
  "name": "alter-type-int-to-bigint",
  "pg_version": 16,
  "schema_sql": "CREATE TABLE users (id bigint PRIMARY KEY, age integer);",
  "stats": {
    "generated_at": "2026-11-28T00:00:00Z",
    "tables": { "users": { "rows": 12400000, "bytes": 9800000000 } }
  },
  "migration": "ALTER TABLE users ALTER COLUMN age TYPE bigint;",
  "expect": [{ "rule": "pg.alter-type.rewrite", "severity": "unsafe" }]
}
```

Rules:

1. Every rule in `internal/rules` must name at least one case in `Fixtures`.
   A rule with no fixture fails `TestEveryRuleHasAFixture`.
2. Every case's findings must match exactly. There is no "close enough."
3. A case that expects `unsafe` or `guarded` must never produce `safe`
   (`TestNoFalseSafe`).

Adding a rule means adding a case. That is the whole review process.

## Observed-behavior conformance

The JSON corpus asserts what the rule matrix *claims*. The
[`conformance/`](../conformance) suite runs a representative subset against real
Postgres 14–18 in CI and records:

- `pg_class.relfilenode` before/after (did the heap change?)
- whether any index `relfilenode` changed (or a new index appeared)
- whether a probe session blocked, using `ACCESS SHARE` or `ROW EXCLUSIVE` in
  one session and `lock_timeout` on the DDL in another

Those results live in [`corpus/observed/`](observed) and are compared against
the matrix. Users never need Docker; the project does.
