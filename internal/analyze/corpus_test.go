package analyze_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/catalog"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/rules"
	"github.com/AnshGour16/migrate-check/internal/schema"
)

// fixedNow keeps stats-age checks deterministic.
var fixedNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

type corpusCase struct {
	Name      string         `json:"name"`
	PGVersion int            `json:"pg_version"`
	SchemaSQL string         `json:"schema_sql"`
	Stats     *catalog.Stats `json:"stats"`
	Migration string         `json:"migration"`
	AssumeTx  bool           `json:"assume_tx"`
	Expect    []expectation  `json:"expect"`
}

type expectation struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
}

func loadCases(t *testing.T) []corpusCase {
	t.Helper()
	b, err := os.ReadFile("../../corpus/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []corpusCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatalf("corpus: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("corpus is empty")
	}
	return cases
}

// TestCorpus is the no-false-SAFE gate: every fixture's rule and severity must
// match exactly.
func TestCorpus(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			var sch *catalog.Schema
			var err error
			if c.SchemaSQL != "" {
				sch, err = schema.LoadSQL(c.SchemaSQL)
				if err != nil {
					t.Fatalf("schema: %v", err)
				}
			}

			res := analyze.SQL(c.Migration, analyze.Options{
				PGVersion: c.PGVersion,
				AssumeTx:  c.AssumeTx,
				Schema:    sch,
				Stats:     c.Stats,
				Now:       fixedNow,
			})

			got := map[string]ir.Severity{}
			for _, f := range res.Files {
				for _, st := range f.Statements {
					for _, fd := range st.Findings {
						got[fd.Rule.ID] = fd.Severity
					}
				}
			}

			if len(got) != len(c.Expect) {
				t.Fatalf("got %d findings %v, want %d", len(got), got, len(c.Expect))
			}
			for _, e := range c.Expect {
				want, ok := ir.ParseSeverity(e.Severity)
				if !ok {
					t.Fatalf("bad expected severity %q", e.Severity)
				}
				actual, ok := got[e.Rule]
				if !ok {
					t.Fatalf("missing rule %s; got %v", e.Rule, got)
				}
				if actual != want {
					t.Errorf("%s: got %s, want %s", e.Rule, actual, want)
				}
			}
		})
	}
}

// TestEveryRuleHasAFixture enforces the rule that no entry in the matrix ships
// without a corpus case proving it.
func TestEveryRuleHasAFixture(t *testing.T) {
	names := map[string]bool{}
	exercised := map[string]bool{}
	for _, c := range loadCases(t) {
		names[c.Name] = true
		for _, e := range c.Expect {
			exercised[e.Rule] = true
		}
	}
	for _, r := range append(rules.All(), rules.ParseErrorRule, rules.FallbackRule) {
		if !exercised[r.ID] {
			t.Errorf("rule %s is not exercised by any corpus case", r.ID)
		}
		if len(r.Fixtures) == 0 {
			t.Errorf("rule %s has no corpus fixture", r.ID)
			continue
		}
		for _, f := range r.Fixtures {
			if !names[f] {
				t.Errorf("rule %s references missing fixture %q", r.ID, f)
			}
		}
	}
}

// TestNoFalseSafe is the product contract: a fixture that expects a warning or
// worse must never be reported safe.
func TestNoFalseSafe(t *testing.T) {
	for _, c := range loadCases(t) {
		for _, e := range c.Expect {
			want, _ := ir.ParseSeverity(e.Severity)
			if want < ir.Guarded {
				continue
			}
			var sch *catalog.Schema
			if c.SchemaSQL != "" {
				sch, _ = schema.LoadSQL(c.SchemaSQL)
			}
			res := analyze.SQL(c.Migration, analyze.Options{
				PGVersion: c.PGVersion,
				AssumeTx:  c.AssumeTx,
				Schema:    sch,
				Stats:     c.Stats,
				Now:       fixedNow,
			})
			for _, f := range res.Files {
				for _, st := range f.Statements {
					for _, fd := range st.Findings {
						if fd.Rule.ID == e.Rule && fd.Severity < ir.Guarded {
							t.Errorf("%s: %s was cleared as safe", c.Name, e.Rule)
						}
					}
				}
			}
		}
	}
}

func TestParseErrorIsBlocked(t *testing.T) {
	res := analyze.SQL("ALTER TABLE", analyze.Options{PGVersion: 16})
	if res.Worst() != ir.Blocked {
		t.Fatalf("unparseable SQL should be blocked, got %s", res.Worst())
	}
}
