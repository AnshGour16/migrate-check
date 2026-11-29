package report

import (
	"encoding/json"
	"io"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/ir"
)

type jsonReport struct {
	SchemaVersion int         `json:"schema_version"`
	ToolVersion   string      `json:"tool_version"`
	PGVersion     int         `json:"pg_version"`
	Files         []jsonFile  `json:"files"`
	Summary       jsonSummary `json:"summary"`
	OK            bool        `json:"ok"`
}

type jsonSummary struct {
	Safe       int `json:"safe"`
	Guarded    int `json:"guarded"`
	Unsafe     int `json:"unsafe"`
	Blocked    int `json:"blocked"`
	Suppressed int `json:"suppressed"`
}

type jsonFile struct {
	Path       string          `json:"path"`
	Error      string          `json:"error,omitempty"`
	Statements []jsonStatement `json:"statements"`
}

type jsonStatement struct {
	SQL      string        `json:"sql"`
	Line     int           `json:"line"`
	Findings []jsonFinding `json:"findings"`
}

type jsonFinding struct {
	Rule         string   `json:"rule"`
	Title        string   `json:"title"`
	Severity     string   `json:"severity"`
	Lock         string   `json:"lock"`
	Blocks       string   `json:"blocks"`
	Rewrite      string   `json:"rewrite"`
	Scan         bool     `json:"scan"`
	Table        string   `json:"table,omitempty"`
	Index        string   `json:"index,omitempty"`
	Rows         *int64   `json:"rows,omitempty"`
	Bytes        *int64   `json:"bytes,omitempty"`
	Message      string   `json:"message"`
	Notes        []string `json:"notes,omitempty"`
	SafeForm     string   `json:"safe_form,omitempty"`
	Suppressed   bool     `json:"suppressed,omitempty"`
	SuppressedBy string   `json:"suppressed_by,omitempty"`
}

// JSON writes the machine-readable report.
func JSON(w io.Writer, res *analyze.Result, pgVersion int, toolVersion string) error {
	out := jsonReport{
		SchemaVersion: 1,
		ToolVersion:   toolVersion,
		PGVersion:     pgVersion,
		Summary: jsonSummary{
			Safe:       res.Summary.Safe,
			Guarded:    res.Summary.Guarded,
			Unsafe:     res.Summary.Unsafe,
			Blocked:    res.Summary.Blocked,
			Suppressed: res.Summary.Suppressed,
		},
		OK: res.Worst() < ir.Unsafe,
	}
	if out.Files == nil {
		out.Files = []jsonFile{}
	}

	for _, f := range res.Files {
		jf := jsonFile{Path: f.Path, Error: f.Error}
		for _, st := range f.Statements {
			js := jsonStatement{SQL: st.SQL, Line: st.Line}
			for _, fd := range st.Findings {
				jfd := jsonFinding{
					Rule:         fd.Rule.ID,
					Title:        fd.Rule.Title,
					Severity:     fd.Severity.String(),
					Lock:         fd.Rule.Lock.String(),
					Blocks:       fd.Rule.Lock.Blocks(),
					Rewrite:      fd.Rule.Rewrite.String(),
					Scan:         fd.Rule.Scan,
					Table:        fd.Op.Table,
					Index:        fd.Op.IndexName,
					Message:      fd.Rule.Message,
					Notes:        fd.Notes,
					SafeForm:     fd.Rule.SafeForm,
					Suppressed:   fd.Suppressed,
					SuppressedBy: fd.SuppressedBy,
				}
				if fd.Table != nil {
					if fd.Table.Rows >= 0 {
						rows := fd.Table.Rows
						jfd.Rows = &rows
					}
					if fd.Table.Bytes >= 0 {
						bytes := fd.Table.Bytes
						jfd.Bytes = &bytes
					}
				}
				js.Findings = append(js.Findings, jfd)
			}
			jf.Statements = append(jf.Statements, js)
		}
		out.Files = append(out.Files, jf)
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
