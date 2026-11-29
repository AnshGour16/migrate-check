// Package suppress implements the two escape hatches from a fail-closed
// verdict: an inline comment for one statement, and a baseline file for
// findings that already existed when the tool was adopted.
//
// Suppression is never silent. A suppressed finding is still printed and still
// counted, so a directive cannot be used to hide an unsafe migration from the
// person reviewing the report. It only stops the finding from failing the
// build.
package suppress

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Directive is a parsed `-- migrate-check: ...` comment.
type Directive struct {
	// All suppresses every rule for the statement.
	All bool
	// Rules suppresses the named rule IDs.
	Rules map[string]bool
	// File suppresses every finding in the file.
	File bool
}

func (d Directive) empty() bool { return !d.All && !d.File && len(d.Rules) == 0 }

func (d Directive) merge(other Directive) Directive {
	if other.All {
		d.All = true
	}
	if other.File {
		d.File = true
	}
	if len(other.Rules) > 0 {
		if d.Rules == nil {
			d.Rules = map[string]bool{}
		}
		for r := range other.Rules {
			d.Rules[r] = true
		}
	}
	return d
}

// Set is every directive in one file, keyed by the line it appears on.
type Set struct {
	File   bool
	ByLine map[int]Directive
}

// The directive must start the comment. A comment is only considered when it
// stands alone on its line or trails a semicolon, which keeps a `--` inside a
// string literal from acting as a directive.
var directiveRE = regexp.MustCompile(`(?i)^\s*migrate-check:\s*(ignore-file|ignore)\b(.*)$`)

// ParseDirectives scans SQL for suppression comments.
func ParseDirectives(sql string) *Set {
	s := &Set{ByLine: map[int]Directive{}}
	for i, line := range strings.Split(sql, "\n") {
		d, ok := parseDirective(line)
		if !ok {
			continue
		}
		if d.File {
			s.File = true
			continue
		}
		lineNo := i + 1
		if existing, ok := s.ByLine[lineNo]; ok {
			s.ByLine[lineNo] = existing.merge(d)
		} else {
			s.ByLine[lineNo] = d
		}
	}
	return s
}

func parseDirective(line string) (Directive, bool) {
	idx := strings.Index(line, "--")
	if idx < 0 {
		return Directive{}, false
	}
	prefix := strings.TrimSpace(line[:idx])
	if prefix != "" && !strings.HasSuffix(prefix, ";") {
		return Directive{}, false
	}
	m := directiveRE.FindStringSubmatch(line[idx+2:])
	if m == nil {
		return Directive{}, false
	}
	d := Directive{Rules: map[string]bool{}}
	if strings.EqualFold(m[1], "ignore-file") {
		d.File = true
		return d, true
	}
	for _, r := range strings.FieldsFunc(m[2], func(c rune) bool {
		return c == ',' || c == ' ' || c == '\t'
	}) {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if r == "*" {
			d.All = true
			continue
		}
		d.Rules[r] = true
	}
	if len(d.Rules) == 0 {
		d.All = true
	}
	return d, true
}

// ForStatement returns the directives that apply to a statement spanning
// startLine..endLine. A directive on the line immediately before the statement
// applies to it, as does one trailing the statement.
func (s *Set) ForStatement(startLine, endLine int) (Directive, bool) {
	if s == nil {
		return Directive{}, false
	}
	var out Directive
	found := false
	if endLine < startLine {
		endLine = startLine
	}
	for line := startLine - 1; line <= endLine; line++ {
		if d, ok := s.ByLine[line]; ok {
			out = out.merge(d)
			found = true
		}
	}
	return out, found
}

// Suppresses reports whether the directive covers a rule.
func (d Directive) Suppresses(rule string) bool {
	return d.All || d.Rules[rule]
}

// Baseline is the persisted set of accepted findings.
type Baseline struct {
	SchemaVersion int       `json:"schema_version"`
	GeneratedAt   time.Time `json:"generated_at"`
	Findings      []Entry   `json:"findings"`

	index map[string]Entry
}

// Entry is one accepted finding. The SQL is kept for humans; the fingerprint
// is what matching uses.
type Entry struct {
	Fingerprint string `json:"fingerprint"`
	Rule        string `json:"rule"`
	File        string `json:"file"`
	SQL         string `json:"sql"`
	Note        string `json:"note,omitempty"`
}

// NewEntry builds a baseline entry for a finding.
func NewEntry(file, rule, sql, note string) Entry {
	return Entry{
		Fingerprint: Fingerprint(file, rule, sql),
		Rule:        rule,
		File:        filepath.ToSlash(file),
		SQL:         sql,
		Note:        note,
	}
}

// Fingerprint is stable across line moves and whitespace reformatting, and
// changes when the statement itself changes. A stale baseline therefore
// re-surfaces the finding instead of hiding a new one.
func Fingerprint(file, rule, sql string) string {
	h := sha256.New()
	io.WriteString(h, filepath.ToSlash(file))
	h.Write([]byte{0})
	io.WriteString(h, rule)
	h.Write([]byte{0})
	io.WriteString(h, normalizeSQL(sql))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// CanonicalPath normalizes a path for fingerprints: relative to the working
// directory when possible, slash-separated on every OS. A baseline committed on
// Linux therefore matches a run on Windows.
func CanonicalPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	// filepath.Rel requires an absolute base on Windows; "." produces a volume
	// mismatch even when both paths are on the same drive.
	cwd, err := os.Getwd()
	if err != nil {
		return filepath.ToSlash(p)
	}
	rel, err := filepath.Rel(cwd, abs)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}

// normalizeSQL collapses whitespace runs, trims, and drops a trailing
// semicolon. It deliberately does not lowercase: a case change is a statement
// change, and re-surfacing is the safe direction.
func normalizeSQL(sql string) string {
	s := strings.Join(strings.Fields(sql), " ")
	return strings.TrimSuffix(strings.TrimSpace(s), ";")
}

// LoadBaseline reads a baseline file.
func LoadBaseline(path string) (*Baseline, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = trimBOM(b)
	var bl Baseline
	if err := json.Unmarshal(b, &bl); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if bl.SchemaVersion != 0 && bl.SchemaVersion != 1 {
		return nil, fmt.Errorf("%s: unsupported baseline schema_version %d", path, bl.SchemaVersion)
	}
	bl.buildIndex()
	return &bl, nil
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func (b *Baseline) buildIndex() {
	b.index = make(map[string]Entry, len(b.Findings))
	for _, e := range b.Findings {
		if e.Fingerprint == "" {
			continue
		}
		b.index[e.Fingerprint] = e
	}
}

// Has reports whether a fingerprint is accepted by the baseline.
func (b *Baseline) Has(fp string) bool {
	if b == nil {
		return false
	}
	if b.index == nil {
		b.buildIndex()
	}
	_, ok := b.index[fp]
	return ok
}

// Add appends entries and keeps the index in sync.
func (b *Baseline) Add(entries ...Entry) {
	b.Findings = append(b.Findings, entries...)
	if b.index == nil {
		b.buildIndex()
		return
	}
	for _, e := range entries {
		b.index[e.Fingerprint] = e
	}
}

// Sort orders entries by file, then rule, then SQL so a written baseline is
// deterministic and diffable.
func (b *Baseline) Sort() {
	sort.SliceStable(b.Findings, func(i, j int) bool {
		a, c := b.Findings[i], b.Findings[j]
		if a.File != c.File {
			return a.File < c.File
		}
		if a.Rule != c.Rule {
			return a.Rule < c.Rule
		}
		return a.SQL < c.SQL
	})
}

// Write saves the baseline atomically.
func (b *Baseline) Write(path string) error {
	b.SchemaVersion = 1
	b.GeneratedAt = time.Now().UTC().Truncate(time.Second)
	b.Sort()
	if b.Findings == nil {
		b.Findings = []Entry{}
	}
	out, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// NewBaseline returns an empty baseline.
func NewBaseline() *Baseline {
	return &Baseline{
		SchemaVersion: 1,
		Findings:      []Entry{},
		index:         map[string]Entry{},
	}
}
