// Package report renders analysis results for humans and machines.
package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/verdict"
)

type glyphs struct {
	tee  string
	end  string
	pipe string
}

func pickGlyphs(ascii bool) glyphs {
	if ascii {
		return glyphs{tee: "|-", end: "`-", pipe: "| "}
	}
	return glyphs{tee: "├─", end: "└─", pipe: "│ "}
}

// Text writes the human-readable report.
func Text(w io.Writer, res *analyze.Result, ascii bool) {
	g := pickGlyphs(ascii)
	var b strings.Builder

	for i, f := range res.Files {
		if i > 0 {
			b.WriteString("\n")
		}
		if f.Path != "" {
			b.WriteString(f.Path)
			b.WriteString("\n")
		}
		if f.Error != "" {
			fmt.Fprintf(&b, "  ! %s\n", f.Error)
		}
		for _, st := range f.Statements {
			writeStatement(&b, st, g)
		}
	}

	// Summary
	b.WriteString("\n")
	var parts []string
	if res.Summary.Unsafe > 0 {
		parts = append(parts, fmt.Sprintf("%d unsafe", res.Summary.Unsafe))
	}
	if res.Summary.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", res.Summary.Blocked))
	}
	if res.Summary.Guarded > 0 {
		parts = append(parts, fmt.Sprintf("%d guarded", res.Summary.Guarded))
	}
	if res.Summary.Safe > 0 {
		parts = append(parts, fmt.Sprintf("%d safe", res.Summary.Safe))
	}
	if res.Summary.Suppressed > 0 {
		parts = append(parts, fmt.Sprintf("%d suppressed", res.Summary.Suppressed))
	}
	if len(parts) == 0 {
		b.WriteString("no migration operations found\n")
	} else {
		fmt.Fprintf(&b, "%s\n", strings.Join(parts, " · "))
	}

	io.WriteString(w, b.String())
}

func writeStatement(b *strings.Builder, st analyze.StatementResult, g glyphs) {
	sql := st.SQL
	if sql == "" {
		sql = "(unparsed statement)"
	}
	b.WriteString("  ")
	if st.Line > 0 {
		fmt.Fprintf(b, "line %d  ", st.Line)
	}
	b.WriteString(firstLine(sql))
	b.WriteString("\n")

	for i := range st.Findings {
		if i > 0 {
			b.WriteString("  " + g.pipe + "\n")
		}
		writeFinding(b, st.Findings[i], g)
	}
	b.WriteString("\n")
}

func writeFinding(b *strings.Builder, f verdict.Finding, g glyphs) {
	lines := [][2]string{
		{"lock", f.Rule.Lock.String() + "  (" + f.Rule.Lock.Blocks() + ")"},
	}
	switch f.Rule.Rewrite {
	case ir.RewriteNone:
		lines = append(lines, [2]string{"rewrite", "no"})
	case ir.RewriteHeap:
		lines = append(lines, [2]string{"rewrite", "heap"})
	case ir.RewriteIndex:
		lines = append(lines, [2]string{"index", "build"})
	case ir.RewriteHeapAndIndex:
		lines = append(lines, [2]string{"rewrite", "heap + indexes"})
	}
	if f.Rule.Scan && f.Rule.Rewrite == ir.RewriteNone {
		lines = append(lines, [2]string{"scan", "full table"})
	}
	lines = append(lines, [2]string{"subject", subject(f)})
	lines = append(lines, [2]string{"rule", f.Rule.ID})

	for i, ln := range lines {
		prefix := g.tee
		if i == len(lines)-1 {
			prefix = g.end
		}
		fmt.Fprintf(b, "  %s %-9s %s\n", prefix, ln[0]+":", ln[1])
	}

	verdict := strings.ToUpper(f.Severity.String())
	if f.Suppressed {
		verdict += "  [suppressed: " + f.SuppressedBy + "]"
	}
	fmt.Fprintf(b, "     %-9s %s\n", "verdict:", verdict)

	for _, ln := range wrap(f.Rule.Message, 96) {
		fmt.Fprintf(b, "     %s\n", ln)
	}
	for _, note := range f.Notes {
		for _, ln := range wrap("note: "+note, 96) {
			fmt.Fprintf(b, "     %s\n", ln)
		}
	}
	if f.Rule.SafeForm != "" {
		fmt.Fprintf(b, "     fix:  %s\n", safeFormHint(f.Rule.SafeForm))
	}
}

func subject(f verdict.Finding) string {
	if f.Op.Table != "" {
		t := f.Op.Table
		if f.Table == nil || f.Table.Rows < 0 {
			return t + "  (size unknown)"
		}
		s := fmt.Sprintf("%s  (%s rows", t, humanRows(f.Table.Rows))
		if f.Table.Bytes >= 0 {
			s += " / " + humanBytes(f.Table.Bytes)
		}
		s += ")"
		if f.Table.Stale {
			s += " [stats stale]"
		}
		return s
	}
	if f.Op.IndexName != "" {
		return "index " + f.Op.IndexName
	}
	return "—"
}

func safeFormHint(id string) string {
	switch id {
	case "expand-contract":
		return "expand/contract — requires an app deploy, not a pure-SQL fix (docs/safe-forms.md#expand-contract)"
	case "add-nullable-backfill-not-null":
		return "add nullable → backfill → CHECK NOT VALID → VALIDATE → SET NOT NULL (docs/safe-forms.md#not-null)"
	case "add-nullable-backfill-default":
		return "add nullable → backfill in batches → SET DEFAULT (docs/safe-forms.md#defaults)"
	case "check-not-valid-then-validate":
		return "ADD CONSTRAINT ... NOT VALID, then VALIDATE CONSTRAINT (docs/safe-forms.md#constraints)"
	case "fk-not-valid-then-validate":
		return "ADD FOREIGN KEY ... NOT VALID, then VALIDATE CONSTRAINT (docs/safe-forms.md#foreign-keys)"
	case "create-index-concurrently":
		return "CREATE INDEX CONCURRENTLY, outside a transaction (docs/safe-forms.md#indexes)"
	case "reindex-concurrently":
		return "REINDEX (CONCURRENTLY) TABLE, outside a transaction (docs/safe-forms.md#reindex-concurrently)"
	case "unique-index-concurrently":
		return "CREATE UNIQUE INDEX CONCURRENTLY, then ADD CONSTRAINT ... USING INDEX (docs/safe-forms.md#unique)"
	case "lock-timeout-wrapper":
		return "SET lock_timeout = '2s'; retry with backoff so a queued DDL cannot block the site (docs/safe-forms.md#lock-timeout)"
	case "deploy-order":
		return "deploy order: ship code that stops using the old name before this runs (docs/safe-forms.md#deploy-order)"
	case "pg-repack":
		return "pg_repack for an online rewrite (docs/safe-forms.md#repack)"
	default:
		return id
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " …"
	}
	const max = 110
	if len(s) > max {
		s = s[:max-1] + "…"
	}
	return s
}

func wrap(s string, width int) []string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return nil
	}
	var out []string
	line := words[0]
	for _, w := range words[1:] {
		if len(line)+1+len(w) > width {
			out = append(out, line)
			line = w
			continue
		}
		line += " " + w
	}
	return append(out, line)
}

func humanRows(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return trimZero(fmt.Sprintf("%.1fB", float64(n)/1e9))
	case n >= 1_000_000:
		return trimZero(fmt.Sprintf("%.1fM", float64(n)/1e6))
	case n >= 1_000:
		return trimZero(fmt.Sprintf("%.1fK", float64(n)/1e3))
	default:
		return fmt.Sprintf("%d", n)
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return trimZero(fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGTPE"[exp]))
}

func trimZero(s string) string {
	return strings.Replace(s, ".0", "", 1)
}
