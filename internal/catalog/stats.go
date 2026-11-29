package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// StatsTable is one table's size snapshot.
//
// Rows and Bytes are pointers so that a missing field is distinguishable from
// a genuine zero (an empty table is not the same as an unmeasured one).
type StatsTable struct {
	Rows  *int64 `json:"rows,omitempty"`
	Bytes *int64 `json:"bytes,omitempty"`
}

// Stats is the contents of --stats. It carries no row data and no PII: three
// numbers per table is enough to size the risk.
type Stats struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Tables      map[string]StatsTable `json:"tables"`
}

// LoadStats reads a stats file.
func LoadStats(path string) (*Stats, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	var s Stats
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.Tables == nil {
		s.Tables = map[string]StatsTable{}
	}
	return &s, nil
}

// Age reports how old the snapshot is. A zero GeneratedAt means the age is
// unknown, which is treated as stale.
func (s *Stats) Age(now time.Time) (time.Duration, bool) {
	if s == nil || s.GeneratedAt.IsZero() {
		return 0, false
	}
	return now.Sub(s.GeneratedAt), true
}

// Apply merges sizes into a schema. Tables present only in stats are added so
// that a migration against a table missing from the schema file still gets a
// severity.
func (s *Stats) Apply(schema *Schema, maxAge time.Duration, now time.Time) {
	if s == nil || schema == nil {
		return
	}
	age, known := s.Age(now)
	stale := !known || age > maxAge
	for name, st := range s.Tables {
		t := schema.EnsureTable(name)
		if t == nil {
			continue
		}
		if st.Rows != nil {
			t.Rows = *st.Rows
		}
		if st.Bytes != nil {
			t.Bytes = *st.Bytes
		}
		t.Stale = stale
	}
}
