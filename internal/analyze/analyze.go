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

	"github.com/anshg/migrate-check/internal/catalog"
	"github.com/anshg/migrate-check/internal/ir"
	"github.com/anshg/migrate-check/internal/parse"
	"github.com/anshg/migrate-check/internal/rules"
	"github.com/anshg/migrate-check/internal/verdict"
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
	Findings []verdict.Finding
}

// Summary counts findings by severity.
type Summary struct {
	Safe    int
	Guarded int
	Unsafe  int
	Blocked int
}

// Total is the number of findings.
func (s Summary) Total() int { return s.Safe + s.Guarded + s.Unsafe + s.Blocked }

// Worst returns the highest severity in the result.
func (r *Result) Worst() ir.Severity {
	worst := ir.Safe
	for _, f := range r.Files {
		for _, st := range f.Statements {
			for _, fd := range st.Findings {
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
		fr := analyzeOne(path, string(b), opts)
		res.Files = append(res.Files, fr)
		for _, st := range fr.Statements {
			for _, f := range st.Findings {
				switch f.Severity {
				case ir.Safe:
					res.Summary.Safe++
				case ir.Guarded:
					res.Summary.Guarded++
				case ir.Unsafe:
					res.Summary.Unsafe++
				case ir.Blocked:
					res.Summary.Blocked++
				}
			}
		}
	}
	return res, nil
}

// SQL analyzes a single SQL string. Used by tests and the corpus.
func SQL(sql string, opts Options) *Result {
	res := &Result{}
	fr := analyzeOne("", sql, opts)
	res.Files = append(res.Files, fr)
	for _, st := range fr.Statements {
		for _, f := range st.Findings {
			switch f.Severity {
			case ir.Safe:
				res.Summary.Safe++
			case ir.Guarded:
				res.Summary.Guarded++
			case ir.Unsafe:
				res.Summary.Unsafe++
			case ir.Blocked:
				res.Summary.Blocked++
			}
		}
	}
	return res
}

func analyzeOne(path, sql string, opts Options) FileResult {
	opts = opts.withDefaults()
	fr := FileResult{Path: path}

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

	for _, st := range stmts {
		if len(st.Ops) == 0 {
			continue
		}
		sr := StatementResult{SQL: st.SQL, Line: st.Line}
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
			if r == nil {
				continue
			}
			sr.Findings = append(sr.Findings, verdict.Decide(r, op, tables.Table(op.Table), vopts))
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
