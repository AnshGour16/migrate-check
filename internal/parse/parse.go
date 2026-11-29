// Package parse turns SQL text into the parser-independent IR.
//
// It uses libpg_query (the real PostgreSQL grammar) compiled to WebAssembly,
// so there is no cgo and no MinGW/MSVC dependency, and the parse tree is exact
// rather than regex-approximated.
package parse

import (
	"fmt"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/anshg/migrate-check/internal/ir"
	"github.com/anshg/migrate-check/internal/pgtypes"
)

// ParseSQL parses a migration file into statements. Transaction blocks are
// tracked so a CONCURRENTLY statement wrapped in BEGIN/COMMIT can be flagged
// as a runtime error before it ships.
func ParseSQL(sql string) ([]ir.Statement, error) {
	sql = StripBOM(sql)
	res, err := pg_query.Parse(sql)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}

	var out []ir.Statement
	txDepth := 0

	for _, raw := range res.Stmts {
		if raw == nil || raw.Stmt == nil {
			continue
		}
		text := sliceStatement(sql, raw)
		loc := int(raw.StmtLocation)
		for loc < len(sql) && isSpace(sql[loc]) {
			loc++
		}
		line := 1 + strings.Count(prefix(sql, loc), "\n")
		inTx := txDepth > 0

		if ts := raw.Stmt.GetTransactionStmt(); ts != nil {
			out = append(out, ir.Statement{SQL: text, Line: line, InTransaction: inTx})
			switch ts.Kind {
			case pg_query.TransactionStmtKind_TRANS_STMT_BEGIN,
				pg_query.TransactionStmtKind_TRANS_STMT_START:
				txDepth++
			case pg_query.TransactionStmtKind_TRANS_STMT_COMMIT,
				pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK:
				if txDepth > 0 {
					txDepth--
				}
			}
			continue
		}

		ops := extractOps(raw.Stmt)
		for i := range ops {
			ops[i].InTransaction = inTx
			ops[i].Location = raw.StmtLocation
			ops[i].Raw = text
		}
		out = append(out, ir.Statement{SQL: text, Line: line, Ops: ops, InTransaction: inTx})
	}

	return out, nil
}

// ParseJSON exposes the raw AST for debugging and for contributors adding
// rules. It is not part of the stable output contract.
func ParseJSON(sql string) (string, error) {
	return pg_query.ParseToJSON(StripBOM(sql))
}

// StripBOM removes a UTF-8 byte order mark. Editors on Windows add one
// routinely; libpg_query treats it as a syntax error.
func StripBOM(s string) string {
	return strings.TrimPrefix(s, "\ufeff")
}

func prefix(sql string, n int) string {
	if n < 0 {
		return ""
	}
	if n > len(sql) {
		n = len(sql)
	}
	return sql[:n]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func sliceStatement(sql string, raw *pg_query.RawStmt) string {
	start := int(raw.StmtLocation)
	if start < 0 || start > len(sql) {
		start = 0
	}
	end := len(sql)
	if raw.StmtLen > 0 && start+int(raw.StmtLen) <= len(sql) {
		end = start + int(raw.StmtLen)
	}
	s := strings.TrimSpace(sql[start:end])
	s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	return s
}

func extractOps(n *pg_query.Node) []ir.Op {
	switch {
	case n.GetAlterTableStmt() != nil:
		return extractAlterTable(n.GetAlterTableStmt())
	case n.GetIndexStmt() != nil:
		return extractCreateIndex(n.GetIndexStmt())
	case n.GetDropStmt() != nil:
		return extractDrop(n.GetDropStmt())
	case n.GetRenameStmt() != nil:
		return extractRename(n.GetRenameStmt())
	case n.GetVacuumStmt() != nil:
		return extractVacuum(n.GetVacuumStmt())
	case n.GetClusterStmt() != nil:
		return []ir.Op{{Kind: ir.KindCluster, Table: relName(n.GetClusterStmt().Relation)}}
	case n.GetCreateStmt() != nil:
		return []ir.Op{{Kind: ir.KindCreateTable, Table: relName(n.GetCreateStmt().Relation)}}
	}
	return nil
}

func extractAlterTable(s *pg_query.AlterTableStmt) []ir.Op {
	table := relName(s.Relation)
	if table == "" {
		return nil
	}
	var ops []ir.Op

	for _, cn := range s.Cmds {
		cmd := cn.GetAlterTableCmd()
		if cmd == nil {
			continue
		}
		switch cmd.Subtype {
		case pg_query.AlterTableType_AT_AddColumn:
			cd := cmd.Def.GetColumnDef()
			if cd == nil {
				continue
			}
			op := ir.Op{
				Kind:     ir.KindAddColumn,
				Table:    table,
				Column:   strings.ToLower(cd.Colname),
				TypeName: TypeFromNode(cd.TypeName),
				NotNull:  cd.IsNotNull || hasConstraint(cd.Constraints, pg_query.ConstrType_CONSTR_NOTNULL),
			}
			defExpr, hasDef := columnDefault(cd)
			op.HasDefault = hasDef
			if hasDef {
				op.Volatility, op.DefaultFunc = defaultVolatility(defExpr)
			} else {
				op.Volatility = ir.VolImmutable
			}
			ops = append(ops, op)

		case pg_query.AlterTableType_AT_AlterColumnType:
			cd := cmd.Def.GetColumnDef()
			if cd == nil {
				continue
			}
			ops = append(ops, ir.Op{
				Kind:     ir.KindAlterColumnType,
				Table:    table,
				Column:   strings.ToLower(cmd.Name),
				TypeName: TypeFromNode(cd.TypeName),
			})

		case pg_query.AlterTableType_AT_SetNotNull:
			ops = append(ops, ir.Op{Kind: ir.KindSetNotNull, Table: table, Column: strings.ToLower(cmd.Name)})

		case pg_query.AlterTableType_AT_DropNotNull:
			ops = append(ops, ir.Op{Kind: ir.KindDropNotNull, Table: table, Column: strings.ToLower(cmd.Name)})

		case pg_query.AlterTableType_AT_ColumnDefault:
			kind := ir.KindSetDefault
			if cmd.Def == nil {
				kind = ir.KindDropDefault
			}
			ops = append(ops, ir.Op{Kind: kind, Table: table, Column: strings.ToLower(cmd.Name)})

		case pg_query.AlterTableType_AT_AddConstraint:
			c := cmd.Def.GetConstraint()
			if c == nil {
				continue
			}
			op := ir.Op{
				Kind:           ir.KindAddConstraint,
				Table:          table,
				ConstraintName: c.Conname,
				NotValid:       c.SkipValidation,
				Constraint:     constraintKind(c.Contype),
			}
			ops = append(ops, op)

		case pg_query.AlterTableType_AT_DropConstraint:
			ops = append(ops, ir.Op{Kind: ir.KindDropConstraint, Table: table, ConstraintName: cmd.Name})

		case pg_query.AlterTableType_AT_ValidateConstraint:
			ops = append(ops, ir.Op{Kind: ir.KindValidateConstraint, Table: table, ConstraintName: cmd.Name})

		case pg_query.AlterTableType_AT_DropColumn:
			ops = append(ops, ir.Op{Kind: ir.KindDropColumn, Table: table, Column: strings.ToLower(cmd.Name)})

		case pg_query.AlterTableType_AT_SetTableSpace:
			ops = append(ops, ir.Op{Kind: ir.KindSetTableSpace, Table: table})
		}
	}
	return ops
}

func extractCreateIndex(s *pg_query.IndexStmt) []ir.Op {
	return []ir.Op{{
		Kind:       ir.KindCreateIndex,
		Table:      relName(s.Relation),
		IndexName:  s.Idxname,
		Concurrent: s.Concurrent,
		Unique:     s.Unique,
	}}
}

func extractDrop(s *pg_query.DropStmt) []ir.Op {
	if s.RemoveType != pg_query.ObjectType_OBJECT_INDEX {
		return nil
	}
	var ops []ir.Op
	for _, obj := range s.Objects {
		ops = append(ops, ir.Op{
			Kind:       ir.KindDropIndex,
			IndexName:  objectName(obj),
			Concurrent: s.Concurrent,
		})
	}
	return ops
}

func extractRename(s *pg_query.RenameStmt) []ir.Op {
	switch s.RenameType {
	case pg_query.ObjectType_OBJECT_COLUMN:
		return []ir.Op{{
			Kind:   ir.KindRenameColumn,
			Table:  relName(s.Relation),
			Column: strings.ToLower(s.Subname),
		}}
	case pg_query.ObjectType_OBJECT_TABLE:
		return []ir.Op{{Kind: ir.KindRenameTable, Table: relName(s.Relation)}}
	}
	return nil
}

func extractVacuum(s *pg_query.VacuumStmt) []ir.Op {
	full := false
	for _, opt := range s.Options {
		if d := opt.GetDefElem(); d != nil && strings.EqualFold(d.Defname, "full") {
			full = true
		}
	}
	if !full {
		return nil
	}
	var ops []ir.Op
	for _, rel := range s.Rels {
		ops = append(ops, ir.Op{Kind: ir.KindVacuumFull, Table: relName(rel.GetRangeVar())})
	}
	if len(ops) == 0 {
		ops = append(ops, ir.Op{Kind: ir.KindVacuumFull})
	}
	return ops
}

// TypeFromNode normalizes a TypeName node.
func TypeFromNode(tn *pg_query.TypeName) pgtypes.TypeInfo {
	if tn == nil {
		return pgtypes.TypeInfo{}
	}
	base := ""
	if len(tn.Names) > 0 {
		base = objectName(tn.Names[len(tn.Names)-1])
	}
	base = strings.ToLower(base)

	var mods []int
	for _, m := range tn.Typmods {
		if c := m.GetAConst(); c != nil {
			if v, ok := aConstInt(c); ok {
				mods = append(mods, v)
			}
		}
	}

	isArray := len(tn.ArrayBounds) > 0
	display := pgtypes.DisplayName(base, mods)
	if isArray {
		display += "[]"
	}
	if isArray {
		base += "[]"
	}

	return pgtypes.TypeInfo{
		Base:    base,
		Mods:    mods,
		Display: display,
		Known:   base != "",
	}
}

func defaultVolatility(n *pg_query.Node) (ir.Volatility, string) {
	if n == nil {
		return ir.VolImmutable, ""
	}
	if n.GetAConst() != nil {
		return ir.VolImmutable, ""
	}
	if tc := n.GetTypeCast(); tc != nil {
		return defaultVolatility(tc.Arg)
	}
	if n.GetSqlvalueFunction() != nil {
		return ir.VolStable, "current_timestamp"
	}
	if fc := n.GetFuncCall(); fc != nil {
		name := funcName(fc)
		switch name {
		case "now", "current_timestamp", "transaction_timestamp", "statement_timestamp",
			"localtimestamp", "current_date", "current_time", "timeofday":
			return ir.VolStable, name
		case "random", "gen_random_uuid", "uuid_generate_v4", "clock_timestamp", "nextval", "setval":
			return ir.VolVolatile, name
		default:
			// Unknown function: assume the worst. A false "safe" here means a
			// silent full-table rewrite in production.
			return ir.VolUnknown, name
		}
	}
	return ir.VolUnknown, ""
}

func funcName(fc *pg_query.FuncCall) string {
	if len(fc.Funcname) == 0 {
		return ""
	}
	return strings.ToLower(objectName(fc.Funcname[len(fc.Funcname)-1]))
}

func hasConstraint(nodes []*pg_query.Node, t pg_query.ConstrType) bool {
	for _, n := range nodes {
		if c := n.GetConstraint(); c != nil && c.Contype == t {
			return true
		}
	}
	return false
}

// columnDefault finds the DEFAULT expression of a column definition. In the
// raw parse tree it lives in the constraint list (CONSTR_DEFAULT), not in
// ColumnDef.raw_default, which is only populated during parse analysis.
func columnDefault(cd *pg_query.ColumnDef) (*pg_query.Node, bool) {
	if cd.RawDefault != nil {
		return cd.RawDefault, true
	}
	for _, n := range cd.Constraints {
		c := n.GetConstraint()
		if c != nil && c.Contype == pg_query.ConstrType_CONSTR_DEFAULT {
			return c.RawExpr, true
		}
	}
	return nil, false
}

func constraintKind(t pg_query.ConstrType) ir.ConstraintKind {
	switch t {
	case pg_query.ConstrType_CONSTR_CHECK:
		return ir.ConstraintCheck
	case pg_query.ConstrType_CONSTR_FOREIGN:
		return ir.ConstraintForeignKey
	case pg_query.ConstrType_CONSTR_UNIQUE:
		return ir.ConstraintUnique
	case pg_query.ConstrType_CONSTR_PRIMARY:
		return ir.ConstraintPrimary
	}
	return ir.ConstraintNone
}

func relName(r *pg_query.RangeVar) string {
	if r == nil {
		return ""
	}
	return strings.ToLower(r.Relname)
}

func objectName(n *pg_query.Node) string {
	if n == nil {
		return ""
	}
	if s := n.GetString_(); s != nil {
		return s.Sval
	}
	if l := n.GetList(); l != nil && len(l.Items) > 0 {
		return objectName(l.Items[len(l.Items)-1])
	}
	return ""
}

func aConstInt(c *pg_query.A_Const) (int, bool) {
	switch v := c.Val.(type) {
	case *pg_query.A_Const_Ival:
		return int(v.Ival.Ival), true
	case *pg_query.A_Const_Fval:
		f, err := strconv.ParseFloat(v.Fval.Fval, 64)
		if err != nil {
			return 0, false
		}
		return int(f), true
	}
	return 0, false
}
