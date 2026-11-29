package report

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"

	"github.com/AnshGour16/migrate-check/internal/analyze"
	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/rules"
	"github.com/AnshGour16/migrate-check/internal/suppress"
	"github.com/AnshGour16/migrate-check/internal/verdict"
)

// SARIF 2.1.0, for GitHub code scanning and any other SARIF consumer.

const sarifSchema = "https://docs.oasis-open.org/sarif/sarif/v2.1.0/cs01/schemas/sarif-schema-2.1.0.json"

const docsBase = "https://github.com/AnshGour16/migrate-check/blob/main/docs/safe-forms.md"

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool       sarifTool     `json:"tool"`
	Results    []sarifResult `json:"results"`
	Properties sarifProps    `json:"properties,omitempty"`
}

type sarifProps struct {
	PGVersion int `json:"pg_version"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules,omitempty"`
}

type sarifRule struct {
	ID                   string      `json:"id"`
	ShortDescription     sarifText   `json:"shortDescription"`
	FullDescription      sarifText   `json:"fullDescription,omitempty"`
	HelpURI              string      `json:"helpUri,omitempty"`
	DefaultConfiguration sarifConfig `json:"defaultConfiguration"`
}

type sarifText struct {
	Text string `json:"text"`
}

type sarifConfig struct {
	Level string `json:"level"`
}

type sarifResult struct {
	RuleID       string             `json:"ruleId"`
	RuleIndex    int                `json:"ruleIndex"`
	Level        string             `json:"level"`
	Message      sarifText          `json:"message"`
	Locations    []sarifLocation    `json:"locations"`
	Suppressions []sarifSuppression `json:"suppressions,omitempty"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           sarifRegion   `json:"region"`
}

type sarifArtifact struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn,omitempty"`
	EndLine     int `json:"endLine,omitempty"`
}

type sarifSuppression struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

// SARIF writes a SARIF 2.1.0 log. SAFE findings are omitted: code scanning is
// for things a reviewer must act on. Suppressed findings are included with a
// suppression record so the dismissal is visible rather than invisible.
func SARIF(w io.Writer, res *analyze.Result, pgVersion int, toolVersion string) error {
	run := sarifRun{
		Tool: sarifTool{Driver: sarifDriver{
			Name:           "migrate-check",
			Version:        toolVersion,
			InformationURI: "https://github.com/AnshGour16/migrate-check",
			Rules:          []sarifRule{},
		}},
		Results:    []sarifResult{},
		Properties: sarifProps{PGVersion: pgVersion},
	}

	ruleIndex := map[string]int{}
	addRule := func(rule *rules.Rule) int {
		if i, ok := ruleIndex[rule.ID]; ok {
			return i
		}
		r := sarifRule{
			ID:                   rule.ID,
			ShortDescription:     sarifText{Text: rule.Title},
			FullDescription:      sarifText{Text: rule.Message},
			DefaultConfiguration: sarifConfig{Level: sarifLevel(rule.Severity)},
		}
		if rule.SafeForm != "" {
			r.HelpURI = docsBase + "#" + anchor(rule.SafeForm)
		}
		ruleIndex[rule.ID] = len(run.Tool.Driver.Rules)
		run.Tool.Driver.Rules = append(run.Tool.Driver.Rules, r)
		return ruleIndex[rule.ID]
	}

	for _, file := range res.Files {
		if file.Error != "" {
			// A file that cannot be read or parsed has no line to point at, but
			// it must still fail the scan.
			r := sarifResult{
				RuleID:    rules.ParseErrorRule.ID,
				RuleIndex: addRule(&rules.ParseErrorRule),
				Level:     "error",
				Message:   sarifText{Text: file.Path + ": " + file.Error},
				Locations: []sarifLocation{{PhysicalLocation: sarifPhysical{
					ArtifactLocation: sarifArtifact{URI: filepath.ToSlash(file.Path)},
					Region:           sarifRegion{StartLine: 1},
				}}},
			}
			run.Results = append(run.Results, r)
			continue
		}
		for _, st := range file.Statements {
			for _, f := range st.Findings {
				if f.Severity == ir.Safe && !f.Suppressed {
					continue
				}
				idx := addRule(f.Rule)
				result := sarifResult{
					RuleID:    f.Rule.ID,
					RuleIndex: idx,
					Level:     sarifLevel(f.Severity),
					Message:   sarifText{Text: sarifMessage(f)},
					Locations: []sarifLocation{{PhysicalLocation: sarifPhysical{
						ArtifactLocation: sarifArtifact{URI: suppress.CanonicalPath(file.Path)},
						Region: sarifRegion{
							StartLine:   atLeast(st.Line, 1),
							StartColumn: 1,
							EndLine:     atLeast(st.EndLine, st.Line),
						},
					}}},
				}
				if f.Suppressed {
					kind := "external"
					if f.SuppressedBy == "inline" {
						kind = "inSource"
					}
					result.Suppressions = []sarifSuppression{{Kind: kind, Status: "accepted"}}
				}
				run.Results = append(run.Results, result)
			}
		}
	}

	out := sarifLog{
		Schema:  sarifSchema,
		Version: "2.1.0",
		Runs:    []sarifRun{run},
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func sarifLevel(s ir.Severity) string {
	switch s {
	case ir.Blocked, ir.Unsafe:
		return "error"
	case ir.Guarded:
		return "warning"
	default:
		return "note"
	}
}

func sarifMessage(f verdict.Finding) string {
	msg := f.Rule.Title
	if f.Op.Table != "" {
		msg += " on " + f.Op.Table
		if f.Table != nil && f.Table.Rows >= 0 {
			msg += fmt.Sprintf(" (%s rows)", humanRows(f.Table.Rows))
		}
	}
	return msg + ". " + f.Rule.Message
}

// anchor maps a safe-form ID to its heading in docs/safe-forms.md.
func anchor(safeForm string) string {
	switch safeForm {
	case "add-nullable-backfill-not-null":
		return "not-null"
	case "add-nullable-backfill-default":
		return "defaults"
	case "check-not-valid-then-validate":
		return "constraints"
	case "fk-not-valid-then-validate":
		return "foreign-keys"
	case "create-index-concurrently":
		return "indexes"
	case "reindex-concurrently":
		return "reindex-concurrently"
	case "unique-index-concurrently":
		return "unique"
	case "lock-timeout-wrapper":
		return "lock-timeout"
	case "deploy-order":
		return "deploy-order"
	case "pg-repack":
		return "repack"
	default:
		return safeForm
	}
}

func atLeast(a, b int) int {
	if a > b {
		return a
	}
	return b
}
