// Package rules is the domain knowledge: what each migration operation locks,
// whether it rewrites the heap, and what the safe form is.
//
// Rules are Go data, not YAML. The predicates need catalog facts, version
// ranges and transaction context; a YAML DSL would need a mini-language and
// would rot. `migrate-check rules` exports the matrix for documentation.
package rules

import (
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/pgtypes"
)

// Rule is one entry in the matrix.
type Rule struct {
	ID       string
	Title    string
	Severity ir.Severity
	// Since/Until bound the Postgres majors this rule applies to (0 = open).
	Since   int
	Until   int
	Lock    ir.LockMode
	Rewrite ir.Rewrite
	// Scan is true when the statement reads every row even without a rewrite.
	Scan     bool
	Message  string
	SafeForm string
	// Fixtures must name corpus cases. A rule with no fixture cannot merge.
	Fixtures []string
	Match    func(ir.Op) bool
}

// Applies reports whether the rule is in force for a Postgres major version.
func (r Rule) Applies(pgVersion int) bool {
	if r.Since != 0 && pgVersion < r.Since {
		return false
	}
	if r.Until != 0 && pgVersion > r.Until {
		return false
	}
	return true
}

// ParseErrorRule is used for SQL that cannot be parsed. It is always fatal:
// a tool that cannot read the migration must not clear it.
var ParseErrorRule = Rule{
	ID:       "pg.parse.error",
	Title:    "Migration could not be parsed",
	Severity: ir.Blocked,
	Message:  "The SQL could not be parsed. Fix the syntax or report the construct; unparsed migrations are never cleared.",
	Fixtures: []string{"parse-error"},
}

// FallbackRule catches DDL we recognize but have not classified.
var FallbackRule = Rule{
	ID:       "pg.unclassified",
	Title:    "Unclassified DDL",
	Severity: ir.Guarded,
	Lock:     ir.LockAccessExclusive,
	Message:  "This operation is not in the rule matrix yet. It is treated as a brief ACCESS EXCLUSIVE lock: wrap it in a lock_timeout.",
	SafeForm: "lock-timeout-wrapper",
	Fixtures: []string{"alter-table-unclassified"},
}

// All returns the matrix in match order. The first matching rule wins.
func All() []Rule {
	return []Rule{
		{
			ID:       "pg.create-table",
			Title:    "CREATE TABLE",
			Severity: ir.Safe,
			Lock:     ir.LockNone,
			Message:  "A new table is invisible to other sessions until the transaction commits, so it cannot block existing traffic.",
			Fixtures: []string{"create-table"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindCreateTable
			},
		},
		{
			ID:       "pg.add-column.generated",
			Title:    "ADD COLUMN with GENERATED / IDENTITY values",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "An identity or GENERATED ... STORED column must compute a value for every existing row, so Postgres rewrites the table and rebuilds its indexes.",
			SafeForm: "add-nullable-backfill-default",
			Fixtures: []string{"add-column-identity", "add-column-generated"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn && op.Generated
			},
		},
		{
			ID:       "pg.add-column.not-null-no-default",
			Title:    "ADD COLUMN NOT NULL without a default",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Scan:     true,
			Message:  "Postgres must read every row to prove the new column is never null.",
			SafeForm: "add-nullable-backfill-not-null",
			Fixtures: []string{"add-column-not-null-no-default"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn && op.NotNull && !op.HasDefault
			},
		},
		{
			ID:       "pg.add-column.volatile-default",
			Title:    "ADD COLUMN with a volatile default",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Message:  "A volatile default cannot be stored as a constant, so Postgres rewrites every row and rebuilds the table's indexes to evaluate it.",
			SafeForm: "add-nullable-backfill-default",
			Fixtures: []string{"add-column-volatile-default", "add-column-timeofday-default"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn && op.HasDefault &&
					(op.Volatility == ir.VolVolatile || op.Volatility == ir.VolUnknown)
			},
		},
		{
			ID:       "pg.add-column.default-rewrite-pre11",
			Title:    "ADD COLUMN with a default (Postgres 10 and earlier)",
			Severity: ir.Unsafe,
			Until:    10,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Message:  "Before Postgres 11 every ADD COLUMN with a default rewrites the table and rebuilds its indexes.",
			SafeForm: "add-nullable-backfill-default",
			Fixtures: []string{"add-column-default-pg10"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn && op.HasDefault
			},
		},
		{
			ID:       "pg.add-column.constant-default",
			Title:    "ADD COLUMN with a non-volatile default",
			Severity: ir.Safe,
			Since:    11,
			Lock:     ir.LockAccessExclusive,
			Message:  "Postgres 11+ stores a non-volatile default in the catalog instead of rewriting the table.",
			Fixtures: []string{"add-column-constant-default", "add-column-now-default"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn && op.HasDefault && op.Volatility.IsFastDefault()
			},
		},
		{
			ID:       "pg.add-column.plain",
			Title:    "ADD COLUMN",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Adding a nullable column with no default is catalog-only.",
			Fixtures: []string{"add-column-plain", "unknown-size-ax"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddColumn
			},
		},
		{
			ID:       "pg.alter-type.binary-coercible",
			Title:    "ALTER COLUMN TYPE, metadata-only",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "This type change is binary-coercible (or a widening typmod), so Postgres only updates the catalog.",
			Fixtures: []string{"alter-type-varchar-widen", "alter-type-text-to-varchar"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAlterColumnType && pgtypes.IsBinaryCoercible(op.FromType, op.TypeName)
			},
		},
		{
			ID:       "pg.alter-type.rewrite",
			Title:    "ALTER COLUMN TYPE with a table rewrite",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "This type change is not binary-coercible: Postgres copies the heap and rebuilds every index under ACCESS EXCLUSIVE.",
			SafeForm: "expand-contract",
			Fixtures: []string{"alter-type-int-to-bigint", "alter-type-unknown-source", "small-table-rewrite"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAlterColumnType
			},
		},
		{
			ID:       "pg.set-not-null",
			Title:    "SET NOT NULL",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Scan:     true,
			Message:  "Postgres scans the whole table to prove no nulls exist, holding ACCESS EXCLUSIVE for the duration.",
			SafeForm: "check-not-valid-then-validate",
			Fixtures: []string{"set-not-null"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindSetNotNull
			},
		},
		{
			ID:       "pg.drop-not-null",
			Title:    "DROP NOT NULL",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Dropping a NOT NULL constraint is catalog-only.",
			Fixtures: []string{"drop-not-null"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropNotNull
			},
		},
		{
			ID:       "pg.set-default",
			Title:    "SET DEFAULT",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Changing a column default only updates the catalog.",
			Fixtures: []string{"set-default"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindSetDefault
			},
		},
		{
			ID:       "pg.drop-default",
			Title:    "DROP DEFAULT",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Dropping a column default only updates the catalog.",
			Fixtures: []string{"drop-default"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropDefault
			},
		},
		{
			ID:       "pg.drop-constraint",
			Title:    "DROP CONSTRAINT",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Dropping a constraint is catalog-only. If it backs an index, the index goes with it, so the lock is still brief.",
			Fixtures: []string{"drop-constraint"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropConstraint
			},
		},
		{
			ID:       "pg.add-check.not-valid",
			Title:    "ADD CHECK ... NOT VALID",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "NOT VALID adds the constraint without scanning; validate it separately.",
			SafeForm: "check-not-valid-then-validate",
			Fixtures: []string{"add-check-not-valid"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint && op.Constraint == ir.ConstraintCheck && op.NotValid
			},
		},
		{
			ID:       "pg.add-check.validating",
			Title:    "ADD CHECK (validating)",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Scan:     true,
			Message:  "A validating CHECK scans every row under ACCESS EXCLUSIVE. Add it NOT VALID and validate separately.",
			SafeForm: "check-not-valid-then-validate",
			Fixtures: []string{"add-check-validating"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint && op.Constraint == ir.ConstraintCheck
			},
		},
		{
			ID:       "pg.add-foreign-key.not-valid",
			Title:    "ADD FOREIGN KEY ... NOT VALID",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "NOT VALID adds the foreign key without scanning; validate it separately.",
			SafeForm: "fk-not-valid-then-validate",
			Fixtures: []string{"add-fk-not-valid"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint && op.Constraint == ir.ConstraintForeignKey && op.NotValid
			},
		},
		{
			ID:       "pg.add-foreign-key.validating",
			Title:    "ADD FOREIGN KEY (validating)",
			Severity: ir.Unsafe,
			Lock:     ir.LockShareRowExclusive,
			Scan:     true,
			Message:  "A validating foreign key scans the table and locks both sides against writes. Add it NOT VALID and validate separately.",
			SafeForm: "fk-not-valid-then-validate",
			Fixtures: []string{"add-fk-validating"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint && op.Constraint == ir.ConstraintForeignKey
			},
		},
		{
			ID:       "pg.add-constraint.using-index",
			Title:    "ADD CONSTRAINT ... USING INDEX",
			Severity: ir.Safe,
			Lock:     ir.LockAccessExclusive,
			Message:  "Adopting an existing index only updates the catalog; the index was already built.",
			Fixtures: []string{"add-constraint-using-index"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint && op.UsingIndex &&
					(op.Constraint == ir.ConstraintPrimary || op.Constraint == ir.ConstraintUnique)
			},
		},
		{
			ID:       "pg.add-primary-key",
			Title:    "ADD PRIMARY KEY / UNIQUE / EXCLUDE constraint",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Scan:     true,
			Rewrite:  ir.RewriteIndex,
			Message:  "Adding a unique or exclusion constraint builds an index non-concurrently under ACCESS EXCLUSIVE.",
			SafeForm: "unique-index-concurrently",
			Fixtures: []string{"add-primary-key", "add-exclusion-constraint", "add-column-inline-primary-key"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindAddConstraint &&
					(op.Constraint == ir.ConstraintPrimary || op.Constraint == ir.ConstraintUnique ||
						op.Constraint == ir.ConstraintExclusion)
			},
		},
		{
			ID:       "pg.validate-constraint",
			Title:    "VALIDATE CONSTRAINT",
			Severity: ir.Safe,
			Lock:     ir.LockShareUpdateExclusive,
			Scan:     true,
			Message:  "Validation scans the table without blocking reads or writes.",
			Fixtures: []string{"validate-constraint"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindValidateConstraint
			},
		},
		{
			ID:       "pg.create-index.concurrent",
			Title:    "CREATE INDEX CONCURRENTLY",
			Severity: ir.Safe,
			Lock:     ir.LockShareUpdateExclusive,
			Scan:     true,
			Message:  "Concurrent index builds do not block reads or writes, but they cannot run inside a transaction and may leave an INVALID index on failure.",
			Fixtures: []string{"create-index-concurrent"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindCreateIndex && op.Concurrent
			},
		},
		{
			ID:       "pg.create-index.nonconcurrent",
			Title:    "CREATE INDEX (non-concurrent)",
			Severity: ir.Unsafe,
			Lock:     ir.LockShare,
			Scan:     true,
			Rewrite:  ir.RewriteIndex,
			Message:  "A plain CREATE INDEX holds a SHARE lock: reads continue, every write waits for the build.",
			SafeForm: "create-index-concurrently",
			Fixtures: []string{"create-index-nonconcurrent"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindCreateIndex
			},
		},
		{
			ID:       "pg.drop-index.concurrent",
			Title:    "DROP INDEX CONCURRENTLY",
			Severity: ir.Safe,
			Lock:     ir.LockShareUpdateExclusive,
			Message:  "Dropping an index concurrently does not block reads or writes.",
			Fixtures: []string{"drop-index-concurrent"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropIndex && op.Concurrent
			},
		},
		{
			ID:       "pg.drop-index.nonconcurrent",
			Title:    "DROP INDEX",
			Severity: ir.Guarded,
			Lock:     ir.LockAccessExclusive,
			Message:  "A plain DROP INDEX takes a brief ACCESS EXCLUSIVE lock. Prefer DROP INDEX CONCURRENTLY on large tables.",
			SafeForm: "lock-timeout-wrapper",
			Fixtures: []string{"drop-index"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropIndex
			},
		},
		{
			ID:       "pg.drop-table",
			Title:    "DROP TABLE",
			Severity: ir.Guarded,
			Lock:     ir.LockAccessExclusive,
			Message:  "Dropping a table is metadata-only, but the data is gone and any app code still reading it fails at deploy time.",
			SafeForm: "deploy-order",
			Fixtures: []string{"drop-table"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropTable
			},
		},
		{
			ID:       "pg.truncate",
			Title:    "TRUNCATE",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Message:  "TRUNCATE takes ACCESS EXCLUSIVE and discards every row. It is fast, but it cannot be rolled back from the application's point of view and it resets nothing else.",
			Fixtures: []string{"truncate"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindTruncate
			},
		},
		{
			ID:       "pg.reindex.concurrent",
			Title:    "REINDEX CONCURRENTLY",
			Severity: ir.Safe,
			Lock:     ir.LockShareUpdateExclusive,
			Scan:     true,
			Message:  "A concurrent reindex scans the table without blocking reads or writes.",
			Fixtures: []string{"reindex-concurrent"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindReindex && op.Concurrent
			},
		},
		{
			ID:       "pg.reindex.nonconcurrent",
			Title:    "REINDEX (non-concurrent)",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteIndex,
			Scan:     true,
			Message:  "A plain REINDEX rebuilds the index under ACCESS EXCLUSIVE. Use REINDEX (CONCURRENTLY).",
			SafeForm: "reindex-concurrently",
			Fixtures: []string{"reindex-nonconcurrent"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindReindex
			},
		},
		{
			ID:       "pg.drop-column",
			Title:    "DROP COLUMN",
			Severity: ir.Guarded,
			Lock:     ir.LockAccessExclusive,
			Message:  "Dropping a column is metadata-only, but running app code that still selects it will fail at deploy time.",
			SafeForm: "deploy-order",
			Fixtures: []string{"drop-column"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindDropColumn
			},
		},
		{
			ID:       "pg.rename-column",
			Title:    "RENAME COLUMN",
			Severity: ir.Guarded,
			Lock:     ir.LockAccessExclusive,
			Message:  "Renaming is metadata-only, but any app server still using the old name breaks immediately.",
			SafeForm: "deploy-order",
			Fixtures: []string{"rename-column"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindRenameColumn
			},
		},
		{
			ID:       "pg.rename-table",
			Title:    "RENAME TABLE",
			Severity: ir.Guarded,
			Lock:     ir.LockAccessExclusive,
			Message:  "Renaming a table is metadata-only, but breaks app code and any view or query using the old name.",
			SafeForm: "deploy-order",
			Fixtures: []string{"rename-table"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindRenameTable
			},
		},
		{
			ID:       "pg.vacuum-full",
			Title:    "VACUUM FULL",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "VACUUM FULL rewrites the table under ACCESS EXCLUSIVE. Use pg_repack for an online rewrite.",
			SafeForm: "pg-repack",
			Fixtures: []string{"vacuum-full"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindVacuumFull
			},
		},
		{
			ID:       "pg.cluster",
			Title:    "CLUSTER",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "CLUSTER rewrites the table under ACCESS EXCLUSIVE. Use pg_repack for an online rewrite.",
			SafeForm: "pg-repack",
			Fixtures: []string{"cluster"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindCluster
			},
		},
		{
			ID:       "pg.set-logged",
			Title:    "SET LOGGED / SET UNLOGGED",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "Changing a table's persistence rewrites the heap and every index under ACCESS EXCLUSIVE.",
			Fixtures: []string{"set-logged"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindSetLogged
			},
		},
		{
			ID:       "pg.set-access-method",
			Title:    "SET ACCESS METHOD",
			Severity: ir.Unsafe,
			Since:    15,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "Changing the table access method rewrites the heap and every index under ACCESS EXCLUSIVE.",
			Fixtures: []string{"set-access-method"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindSetAccessMethod
			},
		},
		{
			ID:       "pg.set-tablespace",
			Title:    "SET TABLESPACE",
			Severity: ir.Unsafe,
			Lock:     ir.LockAccessExclusive,
			Rewrite:  ir.RewriteHeapAndIndex,
			Scan:     true,
			Message:  "Moving a table to another tablespace copies the heap and every index under ACCESS EXCLUSIVE.",
			SafeForm: "pg-repack",
			Fixtures: []string{"set-tablespace"},
			Match: func(op ir.Op) bool {
				return op.Kind == ir.KindSetTableSpace
			},
		},
	}
}

// Match returns the first applicable rule, or the fallback for any operation
// the matrix does not classify. Returning nil here would let a new Kind pass
// silently, which is exactly the false-SAFE this tool exists to prevent.
func Match(op ir.Op, pgVersion int) *Rule {
	all := All()
	for i := range all {
		if !all[i].Applies(pgVersion) {
			continue
		}
		if all[i].Match(op) {
			return &all[i]
		}
	}
	fallback := FallbackRule
	return &fallback
}
