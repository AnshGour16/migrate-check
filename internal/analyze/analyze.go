// Package analyze wires the parser, rule matrix, schema and stats together.
package analyze

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AnshGour16/migrate-check/internal/catalog"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/parse"
	"github.com/AnshGour16/migrate-check/internal/rules"
	"github.com/AnshGour16/migrate-check/internal/suppress"
	"github.com/AnshGour16/migrate-check/internal/verdict"
)

// Options configures a run.
type Options struct {
	PGVersion      int
	AssumeTx       bool
	ThresholdRows  int64
	ThresholdBytes int64
	StatsMaxAge    time.Duration
	Schema         *catalog.Schema
	Stats          *catalog.Stats
	Baseline       *suppress.Baseline
	Now            time.Time
}

func (o Options) withDefaults() Options {
	if o.PGVersion == 0 {
		o.PGVersion = 16
	}
	if o.ThresholdRows == 0 {
		o.ThresholdRows = 10_000
	}
	if o.ThresholdBytes == 0 {
		o.ThresholdBytes = 10 * 1024 * 1024
	}
	if o.StatsMaxAge == 0 {
		o.StatsMaxAge = 30 * 24 * time.Hour
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// Result is the full analysis of one or more files.
type Result struct {
	Files   []FileResult
	Summary Summary
}

// FileResult is one migration file.
type FileResult struct {
	Path       string
	Statements []StatementResult
	Error      string
}

// StatementResult is one statement and its findings.
type StatementResult struct {
	SQL      string
	Line     int
	EndLine  int
	Findings []verdict.Finding
}

// Summary counts findings by severity. Suppressed findings are counted
// separately: they are visible, but they do not affect the exit code.
type Summary struct {
	Safe       int
	Guarded    int
	Unsafe     int
	Blocked    int
	Suppressed int
}

// Total is the number of active findings.
func (s Summary) Total() int { return s.Safe + s.Guarded + s.Unsafe + s.Blocked }

// Worst returns the highest active severity in the result.
func (r *Result) Worst() ir.Severity {
	worst := ir.Safe
	for _, f := range r.Files {
		for _, st := range f.Statements {
			for _, fd := range st.Findings {
				if fd.Suppressed {
					continue
				}
				if fd.Severity > worst {
					worst = fd.Severity
				}
			}
		}
	}
	return worst
}

// RunFiles analyzes paths, walking directories for .sql files.
func RunFiles(paths []string, opts Options) (*Result, error) {
	files, err := collect(paths)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			res.Files = append(res.Files, FileResult{Path: path, Error: err.Error()})
			res.Summary.Blocked++
			continue
		}
		res.Files = append(res.Files, analyzeOne(path, string(b), opts))
	}
	res.count()
	return res, nil
}

// SQL analyzes a single SQL string. Used by tests and the corpus.
func SQL(sql string, opts Options) *Result {
	res := &Result{}
	res.Files = append(res.Files, analyzeOne("", sql, opts))
	res.count()
	return res
}

func (r *Result) count() {
	for _, f := range r.Files {
		for _, st := range f.Statements {
			for _, fd := range st.Findings {
				if fd.Suppressed {
					r.Summary.Suppressed++
					continue
				}
				switch fd.Severity {
				case ir.Safe:
					r.Summary.Safe++
				case ir.Guarded:
					r.Summary.Guarded++
				case ir.Unsafe:
					r.Summary.Unsafe++
				case ir.Blocked:
					r.Summary.Blocked++
				}
			}
		}
	}
}

func analyzeOne(path, sql string, opts Options) FileResult {
	opts = opts.withDefaults()
	fr := FileResult{Path: path}

	// Directives are read before parsing so an unparseable file can still
	// explain itself. A parse error is never suppressed: a migration the tool
	// cannot read must not pass CI.
	dirs := suppress.ParseDirectives(sql)

	stmts, err := parse.ParseSQL(sql)
	if err != nil {
		fr.Error = err.Error()
		fr.Statements = append(fr.Statements, StatementResult{
			Findings: []verdict.Finding{{
				Rule:     &rules.ParseErrorRule,
				Severity: ir.Blocked,
				Notes:    []string{err.Error()},
			}},
		})
		return fr
	}

	tables := buildTables(opts)
	vopts := verdict.Options{
		ThresholdRows:  opts.ThresholdRows,
		ThresholdBytes: opts.ThresholdBytes,
	}
	filePath := suppress.CanonicalPath(path)

	for _, st := range stmts {
		if len(st.Ops) == 0 {
			continue
		}
		sr := StatementResult{SQL: st.SQL, Line: st.Line, EndLine: st.EndLine}
		inline, hasInline := dirs.ForStatement(st.Line, st.EndLine)

		for _, op := range st.Ops {
			if opts.AssumeTx {
				op.InTransaction = true
			}
			if op.Kind == ir.KindAlterColumnType {
				if t := tables.Table(op.Table); t != nil {
					if ti, ok := t.Column(op.Column); ok {
						op.FromType = ti
					}
				}
			}
			r := rules.Match(op, opts.PGVersion)
			f := verdict.Decide(r, op, tables.Table(op.Table), vopts)

			switch {
			case dirs.File:
				f.Suppressed = true
				f.SuppressedBy = "inline"
			case hasInline && inline.Suppresses(f.Rule.ID):
				f.Suppressed = true
				f.SuppressedBy = "inline"
			case opts.Baseline != nil &&
				opts.Baseline.Has(suppress.Fingerprint(filePath, f.Rule.ID, st.SQL)):
				f.Suppressed = true
				f.SuppressedBy = "baseline"
			}
			sr.Findings = append(sr.Findings, f)
		}
		if len(sr.Findings) > 0 {
			fr.Statements = append(fr.Statements, sr)
		}
	}
	return fr
}

func buildTables(opts Options) *catalog.Schema {
	sch := catalog.NewSchema()
	if opts.Schema != nil {
		sch.Merge(opts.Schema)
	}
	if opts.Stats != nil {
		opts.Stats.Apply(sch, opts.StatsMaxAge, opts.Now)
	}
	return sch
}

func collect(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			out = append(out, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if strings.EqualFold(filepath.Ext(path), ".sql") {
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", p, err)
		}
	}
	sort.Strings(out)
	return out, nil
}
