package suppress

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDirectiveForms(t *testing.T) {
	sql := `-- migrate-check: ignore pg.create-index.nonconcurrent
CREATE INDEX a ON t (x);
ALTER TABLE t ADD COLUMN b int; -- migrate-check: ignore pg.add-column.plain
ALTER TABLE t ADD COLUMN c int; -- migrate-check: ignore
-- migrate-check: ignore-file
`
	set := ParseDirectives(sql)
	if !set.File {
		t.Fatal("ignore-file not detected")
	}
	d, ok := set.ForStatement(2, 2)
	if !ok || !d.Suppresses("pg.create-index.nonconcurrent") {
		t.Fatalf("preceding-line directive not applied: %+v", d)
	}
	d, ok = set.ForStatement(3, 3)
	if !ok || !d.Suppresses("pg.add-column.plain") {
		t.Fatalf("trailing directive not applied: %+v", d)
	}
	d, ok = set.ForStatement(4, 4)
	if !ok || !d.All {
		t.Fatalf("bare ignore should suppress all: %+v", d)
	}
}

func TestDirectiveMustBeAComment(t *testing.T) {
	// A string literal containing the directive text must not suppress
	// anything: that would turn data into a control channel.
	sql := `INSERT INTO t (note) VALUES ('-- migrate-check: ignore');`
	if set := ParseDirectives(sql); set.File || len(set.ByLine) != 0 {
		t.Fatalf("directive parsed out of a string literal: %+v", set)
	}
	// A directive in the middle of a line is not a directive.
	sql = `SELECT 1 -- migrate-check: ignore`
	if set := ParseDirectives(sql); len(set.ByLine) != 0 {
		t.Fatalf("mid-line directive parsed: %+v", set)
	}
}

func TestFingerprint(t *testing.T) {
	a := Fingerprint("migrations/1.sql", "pg.create-index.nonconcurrent",
		"CREATE INDEX idx ON users (email);")
	b := Fingerprint("migrations/1.sql", "pg.create-index.nonconcurrent",
		"CREATE   INDEX idx\n  ON users (email);")
	if a != b {
		t.Fatal("whitespace reformatting changed the fingerprint")
	}
	if a == Fingerprint("migrations/2.sql", "pg.create-index.nonconcurrent",
		"CREATE INDEX idx ON users (email);") {
		t.Fatal("file path must be part of the fingerprint")
	}
	if a == Fingerprint("migrations/1.sql", "pg.create-index.nonconcurrent",
		"CREATE INDEX idx ON users (id);") {
		t.Fatal("statement change must change the fingerprint")
	}
	if a == Fingerprint("migrations/1.sql", "pg.create-index.nonconcurrent",
		"create index idx on users (email);") {
		t.Fatal("case change must change the fingerprint (fail closed)")
	}
}

func TestBaselineRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "baseline.json")

	bl := NewBaseline()
	bl.Add(NewEntry("migrations/1.sql", "pg.alter-type.rewrite",
		"ALTER TABLE users ALTER COLUMN age TYPE bigint;", "accepted in #412"))
	if err := bl.Write(path); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadBaseline(path)
	if err != nil {
		t.Fatal(err)
	}
	fp := Fingerprint("migrations/1.sql", "pg.alter-type.rewrite",
		"ALTER TABLE users ALTER COLUMN age TYPE bigint;")
	if !loaded.Has(fp) {
		t.Fatal("round-tripped baseline does not match its own fingerprint")
	}
	if loaded.Has("deadbeef") {
		t.Fatal("baseline matched an unknown fingerprint")
	}
}

func TestBaselineRejectsFutureSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "baseline.json")
	if err := os.WriteFile(path, []byte(`{"schema_version": 99, "findings": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBaseline(path); err == nil {
		t.Fatal("expected an error for an unsupported schema version")
	}
}

func TestCanonicalPath(t *testing.T) {
	got := CanonicalPath("migrations/0001.sql")
	if got != "migrations/0001.sql" {
		t.Fatalf("relative path changed: %q", got)
	}
	// An absolute path inside the working directory must come back relative and
	// slash-separated, so a baseline written on Linux matches a run on Windows.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(cwd, "migrations", "0001.sql")
	if got := CanonicalPath(abs); got != "migrations/0001.sql" {
		t.Fatalf("absolute path not normalized: %q", got)
	}
}
