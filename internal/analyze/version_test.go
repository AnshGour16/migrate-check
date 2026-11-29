package analyze_test

import (
	"testing"
	"time"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/catalog"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/rules"
)

// supportedVersions is the launch matrix. Every rule must apply to at least one
// of them, and the same migration must get the same verdict across all of them
// unless a rule is explicitly version-bounded.
var supportedVersions = []int{14, 15, 16, 17, 18}

// largeUsers is the size fixture that lets a fast metadata change stay SAFE
// instead of being capped at GUARDED for unknown size.
func largeUsers() *catalog.Stats {
	rows := int64(12_400_000)
	bytes := int64(9_800_000_000)
	return &catalog.Stats{
		GeneratedAt: fixedNow.Add(-24 * time.Hour),
		Tables: map[string]catalog.StatsTable{
			"users": {Rows: &rows, Bytes: &bytes},
		},
	}
}

func TestVersionMatrix(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		rule string
		want ir.Severity
	}{
		{
			name: "fast default is safe on every supported version",
			sql:  "ALTER TABLE users ADD COLUMN status text DEFAULT 'pending';",
			rule: "pg.add-column.constant-default",
			want: ir.Safe,
		},
		{
			name: "concurrent index is safe on every supported version",
			sql:  "CREATE INDEX CONCURRENTLY idx ON users (age);",
			rule: "pg.create-index.concurrent",
			want: ir.Safe,
		},
		{
			name: "int to bigint rewrites on every supported version",
			sql:  "ALTER TABLE users ALTER COLUMN age TYPE bigint;",
			rule: "pg.alter-type.rewrite",
			want: ir.Unsafe,
		},
		{
			name: "validating check scans on every supported version",
			sql:  "ALTER TABLE users ADD CONSTRAINT age_positive CHECK (age > 0);",
			rule: "pg.add-check.validating",
			want: ir.Unsafe,
		},
	}

	for _, v := range supportedVersions {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res := analyze.SQL(c.sql, analyze.Options{
					PGVersion: v,
					Stats:     largeUsers(),
					Now:       fixedNow,
				})
				sev, ok := findingFor(res, c.rule)
				if !ok {
					t.Fatalf("PG %d: rule %s did not fire", v, c.rule)
				}
				if sev != c.want {
					t.Fatalf("PG %d: got %s, want %s", v, sev, c.want)
				}
			})
		}
	}
}

func TestPre11DefaultRewrites(t *testing.T) {
	sql := "ALTER TABLE users ADD COLUMN status text DEFAULT 'pending';"

	res := analyze.SQL(sql, analyze.Options{PGVersion: 10, Stats: largeUsers(), Now: fixedNow})
	sev, ok := findingFor(res, "pg.add-column.default-rewrite-pre11")
	if !ok || sev != ir.Unsafe {
		t.Fatalf("PG 10: expected pre-11 rewrite, got %s (found=%v)", sev, ok)
	}

	for _, v := range supportedVersions {
		res := analyze.SQL(sql, analyze.Options{PGVersion: v, Stats: largeUsers(), Now: fixedNow})
		if _, ok := findingFor(res, "pg.add-column.default-rewrite-pre11"); ok {
			t.Fatalf("PG %d: pre-11 rule fired on a supported version", v)
		}
		sev, ok := findingFor(res, "pg.add-column.constant-default")
		if !ok || sev != ir.Safe {
			t.Fatalf("PG %d: fast default not classified safe", v)
		}
	}
}

func TestRuleVersionBounds(t *testing.T) {
	for _, r := range rules.All() {
		if r.Since < 0 || r.Until < 0 {
			t.Errorf("%s: negative version bound", r.ID)
		}
		if r.Since != 0 && r.Until != 0 && r.Since > r.Until {
			t.Errorf("%s: Since %d > Until %d", r.ID, r.Since, r.Until)
		}
		applies := false
		for v := 10; v <= 18; v++ {
			if r.Applies(v) {
				applies = true
				break
			}
		}
		if !applies {
			t.Errorf("%s: does not apply to any Postgres version in 10..18", r.ID)
		}
		if r.Since == 0 && r.Until == 0 {
			for _, v := range supportedVersions {
				if !r.Applies(v) {
					t.Errorf("%s: unbounded rule does not apply to supported PG %d", r.ID, v)
				}
			}
		}
	}
}

func findingFor(res *analyze.Result, rule string) (ir.Severity, bool) {
	for _, f := range res.Files {
		for _, st := range f.Statements {
			for _, fd := range st.Findings {
				if fd.Rule.ID == rule {
					return fd.Severity, true
				}
			}
		}
	}
	return ir.Safe, false
}
