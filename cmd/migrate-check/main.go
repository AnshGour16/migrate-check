// Command migrate-check tells you what a Postgres migration will do to your
// table before it runs, and gives you the version that does not take the site
// down.
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/pflag"

	"github.com/anshg/migrate-check/internal/analyze"
	"github.com/anshg/migrate-check/internal/catalog"
	"github.com/anshg/migrate-check/internal/ir"
	"github.com/anshg/migrate-check/internal/parse"
	"github.com/anshg/migrate-check/internal/report"
	"github.com/anshg/migrate-check/internal/rules"
	"github.com/anshg/migrate-check/internal/schema"
	"github.com/anshg/migrate-check/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "check":
		os.Exit(runCheck(os.Args[2:]))
	case "rules":
		os.Exit(runRules(os.Args[2:]))
	case "debug":
		os.Exit(runDebug(os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Printf("migrate-check %s\n", version.Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func runCheck(args []string) int {
	fs := pflag.NewFlagSet("check", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	schemaFiles := fs.StringArray("schema", nil, "schema SQL file (pg_dump --schema-only); repeatable")
	statsPath := fs.String("stats", "", "table size snapshot (rows, bytes, generated_at)")
	pgVersion := fs.Int("pg-version", 16, "Postgres major version")
	format := fs.String("format", "text", "output format: text or json")
	failOn := fs.String("fail-on", "unsafe", "fail on: unsafe, guarded, or never")
	thresholdRows := fs.Int64("threshold-rows", 10_000, "small-table row cutoff")
	thresholdBytes := fs.String("threshold-bytes", "10MB", "small-table byte cutoff")
	assumeTx := fs.Bool("assume-tx", false, "treat every statement as transaction-wrapped")
	ascii := fs.Bool("ascii", false, "ASCII output instead of box drawing")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	paths := fs.Args()
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "check: at least one migration file or directory is required")
		return 2
	}
	switch *failOn {
	case "unsafe", "guarded", "never":
	default:
		fmt.Fprintf(os.Stderr, "check: invalid --fail-on %q (want unsafe, guarded, or never)\n", *failOn)
		return 2
	}
	tb, err := parseBytes(*thresholdBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check: invalid --threshold-bytes: %v\n", err)
		return 2
	}

	var sch *catalog.Schema
	if len(*schemaFiles) > 0 {
		sch, err = schema.LoadFiles(*schemaFiles)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check: %v\n", err)
			return 2
		}
	}

	var stats *catalog.Stats
	if *statsPath != "" {
		stats, err = catalog.LoadStats(*statsPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check: %v\n", err)
			return 2
		}
	}

	res, err := analyze.RunFiles(paths, analyze.Options{
		PGVersion:      *pgVersion,
		AssumeTx:       *assumeTx,
		ThresholdRows:  *thresholdRows,
		ThresholdBytes: tb,
		Schema:         sch,
		Stats:          stats,
		Now:            time.Now(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "check: %v\n", err)
		return 2
	}

	switch *format {
	case "json":
		if err := report.JSON(os.Stdout, res, *pgVersion, version.Version); err != nil {
			fmt.Fprintf(os.Stderr, "check: %v\n", err)
			return 2
		}
	case "text":
		report.Text(os.Stdout, res, *ascii)
	default:
		fmt.Fprintf(os.Stderr, "check: invalid --format %q (want text or json)\n", *format)
		return 2
	}

	worst := res.Worst()
	switch *failOn {
	case "never":
		return 0
	case "guarded":
		if worst >= ir.Guarded {
			return 1
		}
	default:
		if worst >= ir.Unsafe {
			return 1
		}
	}
	return 0
}

func runRules(args []string) int {
	fs := pflag.NewFlagSet("rules", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pgVersion := fs.Int("pg-version", 16, "Postgres major version")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *format == "json" {
		var applicable []rules.Rule
		for _, r := range rules.All() {
			if r.Applies(*pgVersion) {
				applicable = append(applicable, r)
			}
		}
		fmt.Println("[")
		for i, r := range applicable {
			comma := ","
			if i == len(applicable)-1 {
				comma = ""
			}
			fmt.Printf("  {\"id\":%q,\"severity\":%q,\"lock\":%q,\"rewrite\":%q}%s\n",
				r.ID, r.Severity.String(), r.Lock.String(), r.Rewrite.String(), comma)
		}
		fmt.Println("]")
		return 0
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSEVERITY\tLOCK\tREWRITE\tSINCE")
	for _, r := range rules.All() {
		if !r.Applies(*pgVersion) {
			continue
		}
		since := "—"
		if r.Since != 0 {
			since = strconv.Itoa(r.Since)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Severity, r.Lock, r.Rewrite, since)
	}
	tw.Flush()
	return 0
}

func runDebug(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "debug: exactly one SQL file is required")
		return 2
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "debug: %v\n", err)
		return 2
	}
	out, err := parse.ParseJSON(string(b))
	if err != nil {
		fmt.Fprintf(os.Stderr, "debug: %v\n", err)
		return 2
	}
	fmt.Println(out)
	return 0
}

func parseBytes(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	for _, suf := range []struct {
		s string
		m int64
	}{
		{"TB", 1 << 40},
		{"GB", 1 << 30},
		{"MB", 1 << 20},
		{"KB", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(s, suf.s) {
			mult = suf.m
			s = strings.TrimSpace(strings.TrimSuffix(s, suf.s))
			break
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a size (try 10MB or 5000000)", s)
	}
	if n < 0 {
		return 0, fmt.Errorf("size cannot be negative")
	}
	return int64(n * float64(mult)), nil
}

func usage() {
	fmt.Fprint(os.Stderr, `migrate-check — find the migration that will take production down

Usage:
  migrate-check check [flags] <file|dir>...
  migrate-check rules [--pg-version N]
  migrate-check debug <file.sql>
  migrate-check version

Check flags:
  --schema <file>           schema SQL (pg_dump --schema-only); repeatable
  --stats <file>            table sizes: rows, bytes, generated_at
  --pg-version <n>          Postgres major version (default 16)
  --format text|json        output format (default text)
  --fail-on unsafe|guarded|never
  --threshold-rows <n>      small-table row cutoff (default 10000)
  --threshold-bytes <size>  small-table byte cutoff (default 10MB)
  --assume-tx               treat every statement as transaction-wrapped
  --ascii                   ASCII output instead of box drawing

Exit codes:
  0  clean
  1  findings at or above --fail-on
  2  usage or I/O error

No Docker. No database connection. One binary.
`)
}
