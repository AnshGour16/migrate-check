package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	schemaName = "mc_conformance"
	tableName  = "mc_target"
)

// observedCase is one claim from the rule matrix, checked against a real
// Postgres instance. tool_* are what the analyzer reports; heap_rewrite and
// index_rewrite are what the database actually does.
type observedCase struct {
	Name         string   `json:"name"`
	SQL          string   `json:"sql"`
	Setup        []string `json:"setup,omitempty"`
	ToolRule     string   `json:"tool_rule"`
	ToolLock     string   `json:"tool_lock"`
	ToolRewrite  string   `json:"tool_rewrite"`
	HeapRewrite  bool     `json:"heap_rewrite"`
	IndexRewrite bool     `json:"index_rewrite"`
	Blocker      string   `json:"blocker,omitempty"`
	Blocked      bool     `json:"blocked"`
	SkipLock     bool     `json:"skip_lock,omitempty"`
	PGMin        int      `json:"pg_min,omitempty"`
	PGMax        int      `json:"pg_max,omitempty"`
	Note         string   `json:"note,omitempty"`
}

type observedResult struct {
	Name         string `json:"name"`
	ToolLock     string `json:"tool_lock,omitempty"`
	ToolRewrite  string `json:"tool_rewrite,omitempty"`
	HeapChanged  bool   `json:"heap_changed"`
	IndexChanged bool   `json:"index_changed"`
	Blocker      string `json:"blocker,omitempty"`
	Blocked      bool   `json:"blocked"`
	SkippedLock  bool   `json:"skipped_lock,omitempty"`
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
}

type observedReport struct {
	PGVersion   int              `json:"pg_version"`
	GeneratedAt time.Time        `json:"generated_at"`
	Cases       []observedResult `json:"cases"`
}

type toolFinding struct {
	Rule    string `json:"rule"`
	Lock    string `json:"lock"`
	Rewrite string `json:"rewrite"`
}

type toolReport struct {
	Files []struct {
		Statements []struct {
			Findings []toolFinding `json:"findings"`
		} `json:"statements"`
	} `json:"files"`
}

func TestObserved(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("set DATABASE_URL to run the observed-behavior conformance suite")
	}
	bin := analyzerBinary(t)

	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer admin.Close(ctx)

	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE"); err != nil {
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schemaName); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := admin.Exec(ctx, "SET search_path TO "+schemaName+", public"); err != nil {
		t.Fatalf("set search_path: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE")
	})

	major := serverMajor(t, ctx, admin)
	if major < 14 || major > 18 {
		t.Skipf("Postgres %d is outside the conformance range 14-18", major)
	}

	report := &observedReport{PGVersion: major, GeneratedAt: time.Now().UTC()}
	defer writeReport(t, report)

	for _, c := range loadCases(t) {
		c := c
		if c.PGMin > 0 && major < c.PGMin {
			continue
		}
		if c.PGMax > 0 && major > c.PGMax {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			caseCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			res := runCase(caseCtx, admin, dsn, bin, major, c)
			report.Cases = append(report.Cases, res)
			if !res.OK {
				t.Error(res.Error)
			}
		})
	}
}

func analyzerBinary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("MIGRATE_CHECK_BIN")
	if bin == "" {
		bin = filepath.Join("..", "bin", "migrate-check")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatalf("resolve analyzer binary: %v", err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("analyzer binary %s not found; build it with `go build -o bin/migrate-check ./cmd/migrate-check` or set MIGRATE_CHECK_BIN", abs)
	}
	return abs
}

func loadCases(t *testing.T) []observedCase {
	t.Helper()
	b, err := os.ReadFile("cases.json")
	if err != nil {
		t.Fatalf("read cases.json: %v", err)
	}
	var cases []observedCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatalf("parse cases.json: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("conformance cases are empty")
	}
	return cases
}

func serverMajor(t *testing.T, ctx context.Context, conn *pgx.Conn) int {
	t.Helper()
	var raw string
	if err := conn.QueryRow(ctx, "SHOW server_version_num").Scan(&raw); err != nil {
		t.Fatalf("read server_version_num: %v", err)
	}
	num, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("parse server_version_num %q: %v", raw, err)
	}
	return num / 10000
}

func runCase(ctx context.Context, admin *pgx.Conn, dsn, bin string, major int, c observedCase) observedResult {
	res := observedResult{Name: c.Name, Blocker: c.Blocker}
	fail := func(format string, args ...any) observedResult {
		res.Error = fmt.Sprintf(format, args...)
		return res
	}

	if err := resetTable(ctx, admin, c.Setup); err != nil {
		return fail("setup: %v", err)
	}

	tool, err := analyze(ctx, bin, major, c.SQL)
	if err != nil {
		return fail("analyzer: %v", err)
	}
	res.ToolLock = tool.Lock
	res.ToolRewrite = tool.Rewrite
	if tool.Rule != c.ToolRule {
		return fail("rule: got %q, want %q", tool.Rule, c.ToolRule)
	}
	if tool.Lock != c.ToolLock {
		return fail("lock: got %q, want %q", tool.Lock, c.ToolLock)
	}
	if tool.Rewrite != c.ToolRewrite {
		return fail("rewrite: got %q, want %q", tool.Rewrite, c.ToolRewrite)
	}

	heapBefore, indexesBefore, err := storageState(ctx, admin)
	if err != nil {
		return fail("read storage state: %v", err)
	}
	if _, err := admin.Exec(ctx, c.SQL); err != nil {
		return fail("execute %q: %v", c.SQL, err)
	}
	heapAfter, indexesAfter, err := storageState(ctx, admin)
	if err != nil {
		return fail("read storage state after: %v", err)
	}
	res.HeapChanged = heapBefore != heapAfter
	res.IndexChanged = !equalStrings(indexesBefore, indexesAfter)
	if res.HeapChanged != c.HeapRewrite {
		return fail("heap changed: got %v, want %v", res.HeapChanged, c.HeapRewrite)
	}
	if res.IndexChanged != c.IndexRewrite {
		return fail("index changed: got %v, want %v", res.IndexChanged, c.IndexRewrite)
	}

	if c.SkipLock || c.Blocker == "" {
		res.SkippedLock = true
		res.OK = true
		return res
	}

	if err := resetTable(ctx, admin, c.Setup); err != nil {
		return fail("reset for lock probe: %v", err)
	}
	blocked, err := lockProbe(ctx, dsn, c.SQL, c.Blocker)
	if err != nil {
		return fail("lock probe: %v", err)
	}
	res.Blocked = blocked
	if blocked != c.Blocked {
		return fail("blocked: got %v, want %v", blocked, c.Blocked)
	}
	res.OK = true
	return res
}

func resetTable(ctx context.Context, conn *pgx.Conn, setup []string) error {
	if _, err := conn.Exec(ctx, "DROP TABLE IF EXISTS "+schemaName+"."+tableName+" CASCADE"); err != nil {
		return err
	}
	create := fmt.Sprintf("CREATE TABLE %s.%s (id bigint PRIMARY KEY, n integer, v varchar(50), created_at timestamptz)", schemaName, tableName)
	if _, err := conn.Exec(ctx, create); err != nil {
		return err
	}
	insert := fmt.Sprintf("INSERT INTO %s.%s (id, n, v, created_at) SELECT g, g, 'v'||g, now() FROM generate_series(1, 200) g", schemaName, tableName)
	if _, err := conn.Exec(ctx, insert); err != nil {
		return err
	}
	for _, s := range setup {
		if _, err := conn.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

func storageState(ctx context.Context, conn *pgx.Conn) (string, []string, error) {
	var heap string
	if err := conn.QueryRow(ctx, "SELECT relfilenode::text FROM pg_class WHERE oid = $1::regclass", schemaName+"."+tableName).Scan(&heap); err != nil {
		return "", nil, err
	}
	rows, err := conn.Query(ctx, `
		SELECT c.relfilenode::text
		FROM pg_class c
		JOIN pg_index i ON i.indexrelid = c.oid
		WHERE i.indrelid = $1::regclass
		ORDER BY c.relname`, schemaName+"."+tableName)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()

	var indexes []string
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			return "", nil, err
		}
		indexes = append(indexes, node)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	return heap, indexes, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func analyze(ctx context.Context, bin string, major int, sql string) (toolFinding, error) {
	dir, err := os.MkdirTemp("", "mc-conformance-*")
	if err != nil {
		return toolFinding{}, err
	}
	defer os.RemoveAll(dir)

	schemaPath := filepath.Join(dir, "schema.sql")
	migrationPath := filepath.Join(dir, "migration.sql")
	if err := os.WriteFile(schemaPath, []byte("CREATE TABLE mc_target (id bigint PRIMARY KEY, n integer, v varchar(50), created_at timestamptz);\n"), 0644); err != nil {
		return toolFinding{}, err
	}
	if err := os.WriteFile(migrationPath, []byte(sql+";\n"), 0644); err != nil {
		return toolFinding{}, err
	}

	cmd := exec.CommandContext(ctx, bin,
		"check",
		"--schema", schemaPath,
		"--pg-version", strconv.Itoa(major),
		"--format", "json",
		"--fail-on", "never",
		migrationPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return toolFinding{}, fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}

	var report toolReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return toolFinding{}, fmt.Errorf("parse analyzer JSON: %v: %s", err, stdout.String())
	}
	for _, file := range report.Files {
		for _, statement := range file.Statements {
			for _, finding := range statement.Findings {
				if finding.Rule == "pg.unclassified" {
					continue
				}
				return finding, nil
			}
		}
	}
	return toolFinding{}, fmt.Errorf("no finding in analyzer output: %s", stdout.String())
}

func lockProbe(ctx context.Context, dsn, sql, blocker string) (bool, error) {
	blockerConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return false, err
	}
	defer blockerConn.Close(ctx)
	if _, err := blockerConn.Exec(ctx, "SET search_path TO "+schemaName+", public"); err != nil {
		return false, err
	}

	ddlConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return false, err
	}
	defer ddlConn.Close(ctx)
	if _, err := ddlConn.Exec(ctx, "SET search_path TO "+schemaName+", public"); err != nil {
		return false, err
	}

	var begin string
	switch blocker {
	case "read":
		begin = "BEGIN; SELECT 1 FROM " + schemaName + "." + tableName + " LIMIT 1"
	case "write":
		begin = "BEGIN; INSERT INTO " + schemaName + "." + tableName + " (id, n, v, created_at) VALUES (1000000, 1, 'blocker', now())"
	default:
		return false, fmt.Errorf("unknown blocker %q", blocker)
	}
	if _, err := blockerConn.Exec(ctx, begin); err != nil {
		return false, fmt.Errorf("blocker: %w", err)
	}
	defer func() {
		_, _ = blockerConn.Exec(context.Background(), "ROLLBACK")
	}()

	if _, err := ddlConn.Exec(ctx, "SET lock_timeout = '500ms'"); err != nil {
		return false, err
	}
	_, err = ddlConn.Exec(ctx, sql)
	if err == nil {
		return false, nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return true, nil
	}
	return false, fmt.Errorf("unexpected DDL error: %w", err)
}

func writeReport(t *testing.T, report *observedReport) {
	t.Helper()
	dir := filepath.Join("..", "corpus", "observed")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Logf("write observed report: %v", err)
		return
	}
	path := filepath.Join(dir, fmt.Sprintf("pg%d.json", report.PGVersion))
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Logf("marshal observed report: %v", err)
		return
	}
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0644); err != nil {
		t.Logf("write observed report: %v", err)
		return
	}
	t.Logf("observed results written to %s", path)
}
