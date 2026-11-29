package rules

import (
	"testing"

	"github.com/AnshGour16/migrate-check/internal/ir"
)

// TestEveryKindIsClassified is the fail-closed contract at the IR boundary. A
// new Kind with no matching rule used to make Match return nil, and analyze
// silently skipped the finding. Every Kind must now resolve to a rule or the
// pg.unclassified fallback.
func TestEveryKindIsClassified(t *testing.T) {
	for _, k := range ir.AllKinds() {
		if r := Match(ir.Op{Kind: k}, 16); r == nil {
			t.Errorf("kind %d has no rule and no fallback", k)
		}
	}
}

// TestFallbackIsGuarded pins the fallback severity: unclassified DDL may be
// noisy, but it must never be reported safe.
func TestFallbackIsGuarded(t *testing.T) {
	if FallbackRule.Severity != ir.Guarded {
		t.Fatalf("fallback severity = %s, want guarded", FallbackRule.Severity)
	}
	if FallbackRule.Lock != ir.LockAccessExclusive {
		t.Fatalf("fallback lock = %s, want ACCESS EXCLUSIVE", FallbackRule.Lock)
	}
}
