// Package catalog holds the table metadata the analyzer uses to turn a
// mechanical fact ("this takes ACCESS EXCLUSIVE") into a severity
// ("this takes ACCESS EXCLUSIVE on 12.4M rows").
package catalog

import (
	"strings"

	"github.com/AnshGour16/migrate-check/internal/pgtypes"
)

// SizeClass buckets a table by the configured thresholds.
type SizeClass int

const (
	SizeUnknown SizeClass = iota
	SizeSmall
	SizeLarge
)

func (s SizeClass) String() string {
	switch s {
	case SizeSmall:
		return "small"
	case SizeLarge:
		return "large"
	default:
		return "unknown"
	}
}

// Table is the merged view of schema (columns) and stats (rows, bytes).
type Table struct {
	Name    string
	Rows    int64 // -1 when unknown
	Bytes   int64 // -1 when unknown
	Stale   bool  // stats older than the max age
	Columns map[string]pgtypes.TypeInfo
}

// NewTable returns a table with unknown size.
func NewTable(name string) *Table {
	return &Table{
		Name:    strings.ToLower(name),
		Rows:    -1,
		Bytes:   -1,
		Columns: map[string]pgtypes.TypeInfo{},
	}
}

// Column looks up a column type.
func (t *Table) Column(name string) (pgtypes.TypeInfo, bool) {
	if t == nil {
		return pgtypes.TypeInfo{}, false
	}
	ti, ok := t.Columns[strings.ToLower(name)]
	return ti, ok
}

// Size buckets the table. Rows are authoritative; bytes are a secondary guard
// for narrow tables with a huge row count.
func (t *Table) Size(thresholdRows, thresholdBytes int64) SizeClass {
	if t == nil || t.Rows < 0 {
		return SizeUnknown
	}
	if t.Rows <= thresholdRows {
		if t.Bytes < 0 || t.Bytes <= thresholdBytes {
			return SizeSmall
		}
	}
	return SizeLarge
}

// Schema is a set of tables parsed from a schema file.
type Schema struct {
	Tables map[string]*Table
}

// NewSchema returns an empty schema.
func NewSchema() *Schema {
	return &Schema{Tables: map[string]*Table{}}
}

// Table looks up a table by unqualified, case-insensitive name.
func (s *Schema) Table(name string) *Table {
	if s == nil {
		return nil
	}
	return s.Tables[strings.ToLower(name)]
}

// EnsureTable returns the table, creating it if absent.
func (s *Schema) EnsureTable(name string) *Table {
	if s == nil {
		return nil
	}
	key := strings.ToLower(name)
	if t, ok := s.Tables[key]; ok {
		return t
	}
	t := NewTable(key)
	s.Tables[key] = t
	return t
}

// Merge copies tables from other into s, preserving existing columns.
func (s *Schema) Merge(other *Schema) {
	if s == nil || other == nil {
		return
	}
	for name, t := range other.Tables {
		if existing, ok := s.Tables[name]; ok {
			for col, ti := range t.Columns {
				existing.Columns[col] = ti
			}
			if existing.Rows < 0 {
				existing.Rows = t.Rows
			}
			if existing.Bytes < 0 {
				existing.Bytes = t.Bytes
			}
			continue
		}
		s.Tables[name] = t
	}
}
