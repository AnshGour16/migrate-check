// Package verdict turns a mechanical rule into a severity for a specific
// table. This is where "ACCESS EXCLUSIVE" becomes "UNSAFE on 12.4M rows" and
// where missing data is prevented from producing a false "safe".
package verdict

import (
	"github.com/AnshGour16/migrate-check/internal/catalog"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/rules"
)

// Options are the sizing thresholds.
type Options struct {
	ThresholdRows  int64
	ThresholdBytes int64
}

// Finding is one rule applied to one operation.
type Finding struct {
	Rule     *rules.Rule
	Op       ir.Op
	Severity ir.Severity
	Notes    []string
	Size     catalog.SizeClass
	Table    *catalog.Table

	// Suppressed findings are still reported, but do not fail the build.
	Suppressed bool
	// SuppressedBy is "inline" or "baseline".
	SuppressedBy string
}

// Decide applies the size and transaction context to a rule's intrinsic
// severity.
//
// The ordering matters:
//  1. A statement that will error at runtime is always BLOCKED.
//  2. Missing or stale size data can never produce SAFE for an ACCESS
//     EXCLUSIVE statement.
//  3. A small table can downgrade a rewrite to GUARDED, because the mechanism
//     still applies but completes in milliseconds.
func Decide(r *rules.Rule, op ir.Op, table *catalog.Table, opts Options) Finding {
	f := Finding{Rule: r, Op: op, Severity: r.Severity, Table: table}
	if table != nil {
		f.Size = table.Size(opts.ThresholdRows, opts.ThresholdBytes)
	}

	if op.Concurrent && op.InTransaction {
		f.Severity = ir.Blocked
		f.Notes = append(f.Notes,
			"CONCURRENTLY cannot run inside a transaction block; the migration will fail at deploy time")
		return f
	}

	size := f.Size
	if table != nil && table.Stale {
		size = catalog.SizeUnknown
		f.Notes = append(f.Notes,
			"table statistics are stale or undated; verdict capped at guarded")
	}

	if f.Severity == ir.Safe && r.Lock == ir.LockAccessExclusive && size == catalog.SizeUnknown {
		f.Severity = ir.Guarded
		f.Notes = append(f.Notes,
			"table size unknown; pass --stats to prove this is fast")
	}

	if f.Severity == ir.Unsafe && (r.Rewrite != ir.RewriteNone || r.Scan) && size == catalog.SizeSmall {
		f.Severity = ir.Guarded
		f.Notes = append(f.Notes,
			"table is below the size threshold; the mechanism still applies but completes quickly")
	}

	return f
}
