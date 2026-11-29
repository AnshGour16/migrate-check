// Package schema builds table and column metadata from a schema file.
//
// The input is ordinary SQL (for example the output of
// `pg_dump --schema-only`). A schema dump carries structure but no row counts,
// which is why --stats exists separately.
package schema

import (
	"fmt"
	"os"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/AnshGour16/migrate-check/internal/catalog"
	"github.com/AnshGour16/migrate-check/internal/parse"
)

// LoadFiles parses one or more schema files and merges them.
func LoadFiles(paths []string) (*catalog.Schema, error) {
	sch := catalog.NewSchema()
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		part, err := LoadSQL(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		sch.Merge(part)
	}
	return sch, nil
}

// LoadSQL parses schema SQL and returns the tables it defines.
func LoadSQL(sql string) (*catalog.Schema, error) {
	sql = parse.StripBOM(sql)
	res, err := pg_query.Parse(sql)
	if err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}

	sch := catalog.NewSchema()
	for _, raw := range res.Stmts {
		if raw == nil || raw.Stmt == nil {
			continue
		}
		if cs := raw.Stmt.GetCreateStmt(); cs != nil {
			if cs.Relation == nil {
				continue
			}
			t := sch.EnsureTable(cs.Relation.Relname)
			for _, elt := range cs.TableElts {
				if cd := elt.GetColumnDef(); cd != nil {
					t.Columns[strings.ToLower(cd.Colname)] = parse.TypeFromNode(cd.TypeName)
				}
			}
		}
		if at := raw.Stmt.GetAlterTableStmt(); at != nil {
			if at.Relation == nil {
				continue
			}
			t := sch.EnsureTable(at.Relation.Relname)
			for _, cn := range at.Cmds {
				cmd := cn.GetAlterTableCmd()
				if cmd == nil {
					continue
				}
				switch cmd.Subtype {
				case pg_query.AlterTableType_AT_AddColumn:
					if cd := cmd.Def.GetColumnDef(); cd != nil {
						t.Columns[strings.ToLower(cd.Colname)] = parse.TypeFromNode(cd.TypeName)
					}
				case pg_query.AlterTableType_AT_AlterColumnType:
					if cd := cmd.Def.GetColumnDef(); cd != nil {
						t.Columns[strings.ToLower(cmd.Name)] = parse.TypeFromNode(cd.TypeName)
					}
				case pg_query.AlterTableType_AT_DropColumn:
					delete(t.Columns, strings.ToLower(cmd.Name))
				}
			}
		}
	}
	return sch, nil
}
