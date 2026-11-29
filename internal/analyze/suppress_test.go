package analyze_test

import (
	"testing"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/suppress"
)

func TestInlineSuppression(t *testing.T) {
	sql := `-- migrate-check: ignore pg.create-index.nonconcurrent
CREATE INDEX idx_users_age ON users (age);`
	res := analyze.SQL(sql, analyze.Options{PGVersion: 16})
	if res.Worst() != ir.Safe {
		t.Fatalf("suppressed finding still fails: worst=%s", res.Worst())
	}
	if res.Summary.Suppressed != 1 {
		t.Fatalf("suppressed count = %d, want 1", res.Summary.Suppressed)
	}
	if res.Summary.Unsafe != 0 {
		t.Fatalf("suppressed finding counted as unsafe: %+v", res.Summary)
	}
	f := res.Files[0].Statements[0].Findings[0]
	if !f.Suppressed || f.SuppressedBy != "inline" {
		t.Fatalf("finding not marked inline-suppressed: %+v", f)
	}
}

func TestInlineSuppressionIsRuleScoped(t *testing.T) {
	sql := `-- migrate-check: ignore pg.add-column.plain
CREATE INDEX idx_users_age ON users (age);`
	res := analyze.SQL(sql, analyze.Options{PGVersion: 16})
	if res.Worst() != ir.Unsafe {
		t.Fatalf("a directive for another rule must not suppress: worst=%s", res.Worst())
	}
	if res.Summary.Suppressed != 0 {
		t.Fatalf("suppressed count = %d, want 0", res.Summary.Suppressed)
	}
}

func TestInlineIgnoreAll(t *testing.T) {
	sql := `ALTER TABLE users ADD COLUMN phone text NOT NULL; -- migrate-check: ignore`
	res := analyze.SQL(sql, analyze.Options{PGVersion: 16})
	if res.Worst() != ir.Safe || res.Summary.Suppressed != 1 {
		t.Fatalf("bare ignore failed: worst=%s summary=%+v", res.Worst(), res.Summary)
	}
}

func TestParseErrorCannotBeSuppressed(t *testing.T) {
	sql := `-- migrate-check: ignore-file
ALTER TABLE`
	res := analyze.SQL(sql, analyze.Options{PGVersion: 16})
	if res.Worst() != ir.Blocked {
		t.Fatalf("parse error was suppressed: worst=%s", res.Worst())
	}
}

func TestBaselineSuppression(t *testing.T) {
	const sql = "ALTER TABLE users ALTER COLUMN age TYPE bigint;"
	bl := suppress.NewBaseline()
	bl.Add(suppress.NewEntry("", "pg.alter-type.rewrite", sql, "legacy"))

	res := analyze.SQL(sql, analyze.Options{PGVersion: 16, Baseline: bl})
	if res.Worst() != ir.Safe {
		t.Fatalf("baseline did not suppress: worst=%s", res.Worst())
	}
	if res.Summary.Suppressed != 1 {
		t.Fatalf("suppressed count = %d, want 1", res.Summary.Suppressed)
	}

	// A changed statement must not match the old baseline entry.
	changed := analyze.SQL("ALTER TABLE users ALTER COLUMN age TYPE numeric;",
		analyze.Options{PGVersion: 16, Baseline: bl})
	if changed.Worst() != ir.Unsafe {
		t.Fatalf("stale baseline hid a changed statement: worst=%s", changed.Worst())
	}
}
