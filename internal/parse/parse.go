// Package parse turns SQL text into the parser-independent IR.
//
// It uses libpg_query, PostgreSQL's own grammar, through
// github.com/pganalyze/pg_query_go/v6 (cgo). The parse tree is exact rather
// than regex-approximated, which is why the analyzer can distinguish a
// binary-coercible type change from a table rewrite.
package parse

import (
	"fmt"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/AnshGour16/migrate-check/internal/ir"
	"github.com/AnshGour16/migrate-check/internal/pgtypes"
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
		start := skipTrivia(sql, int(raw.StmtLocation))
		text := sliceStatementFrom(sql, raw, start)
		line := 1 + strings.Count(prefix(sql, start), "\n")
		endLine := line + strings.Count(text, "\n")
		inTx := txDepth > 0

		if ts := raw.Stmt.GetTransactionStmt(); ts != nil {
			out = append(out, ir.Statement{SQL: text, Line: line, EndLine: endLine, InTransaction: inTx})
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
		out = append(out, ir.Statement{SQL: text, Line: line, EndLine: endLine, Ops: ops, InTransaction: inTx})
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

// sliceStatementFrom returns the statement text starting at start, which is
// normally past any leading comments.
func sliceStatementFrom(sql string, raw *pg_query.RawStmt, start int) string {
	if start < 0 || start > len(sql) {
		start = 0
	}
	end := len(sql)
	if raw.StmtLen > 0 {
		if e := int(raw.StmtLocation) + int(raw.StmtLen); e > start && e <= len(sql) {
			end = e
		}
	}
	s := strings.TrimSpace(sql[start:end])
	s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	return s
}

// skipTrivia advances past whitespace, line comments and (possibly nested)
// block comments. libpg_query reports a statement's location at the start of
// its leading comment, which would otherwise leak into the report and the
// baseline fingerprint.
func skipTrivia(sql string, i int) int {
	if i < 0 {
		return 0
	}
	for i < len(sql) {
		switch {
		case isSpace(sql[i]):
			i++
		case strings.HasPrefix(sql[i:], "--"):
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				i += j + 1
			} else {
				i = len(sql)
			}
		case strings.HasPrefix(sql[i:], "/*"):
			i = skipBlockComment(sql, i)
		default:
			return i
		}
	}
	return i
}

func skipBlockComment(sql string, i int) int {
	depth := 0
	j := i
	for j < len(sql) {
		switch {
		case strings.HasPrefix(sql[j:], "/*"):
			depth++
			j += 2
		case strings.HasPrefix(sql[j:], "*/"):
			depth--
			j += 2
			if depth == 0 {
				return j
			}
		default:
			j++
		}
	}
	return j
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
	case n.GetTruncateStmt() != nil:
		return extractTruncate(n.GetTruncateStmt())
	case n.GetReindexStmt() != nil:
		return extractReindex(n.GetReindexStmt())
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
			op.Generated = hasConstraint(cd.Constraints, pg_query.ConstrType_CONSTR_IDENTITY) ||
				hasConstraint(cd.Constraints, pg_query.ConstrType_CONSTR_GENERATED)
			ops = append(ops, op)

			// An inline PRIMARY KEY / UNIQUE / REFERENCES builds or validates
			// an index under ACCESS EXCLUSIVE, exactly like ADD CONSTRAINT.
			for _, c := range inlineConstraints(cd) {
				ops = append(ops, ir.Op{
					Kind:       ir.KindAddConstraint,
					Table:      table,
					Column:     op.Column,
					Constraint: c,
				})
			}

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

		case pg_query.AlterTableType_AT_AddConstraint, pg_query.AlterTableType_AT_AddIndexConstraint:
			c := cmd.Def.GetConstraint()
			if c == nil {
				continue
			}
			kind := constraintKind(c.Contype)
			if kind == ir.ConstraintNone {
				// Unknown constraint types still take a lock; surface them
				// through the fallback rather than dropping them silently.
				ops = append(ops, ir.Op{Kind: ir.KindOther, Table: table, ConstraintName: c.Conname})
				continue
			}
			ops = append(ops, ir.Op{
				Kind:           ir.KindAddConstraint,
				Table:          table,
				ConstraintName: c.Conname,
				NotValid:       c.SkipValidation,
				Constraint:     kind,
				UsingIndex:     c.Indexname != "",
			})

		case pg_query.AlterTableType_AT_DropConstraint:
			ops = append(ops, ir.Op{Kind: ir.KindDropConstraint, Table: table, ConstraintName: cmd.Name})

		case pg_query.AlterTableType_AT_ValidateConstraint:
			ops = append(ops, ir.Op{Kind: ir.KindValidateConstraint, Table: table, ConstraintName: cmd.Name})

		case pg_query.AlterTableType_AT_DropColumn:
			ops = append(ops, ir.Op{Kind: ir.KindDropColumn, Table: table, Column: strings.ToLower(cmd.Name)})

		case pg_query.AlterTableType_AT_SetTableSpace:
			ops = append(ops, ir.Op{Kind: ir.KindSetTableSpace, Table: table})

		case pg_query.AlterTableType_AT_SetLogged, pg_query.AlterTableType_AT_SetUnLogged:
			ops = append(ops, ir.Op{Kind: ir.KindSetLogged, Table: table})

		case pg_query.AlterTableType_AT_SetAccessMethod:
			ops = append(ops, ir.Op{Kind: ir.KindSetAccessMethod, Table: table})

		default:
			// Anything else is real DDL with a real lock. The fallback rule
			// reports it as GUARDED; silence would be a false SAFE.
			ops = append(ops, ir.Op{Kind: ir.KindOther, Table: table, Column: strings.ToLower(cmd.Name)})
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
	var ops []ir.Op
	switch s.RemoveType {
	case pg_query.ObjectType_OBJECT_INDEX:
		for _, obj := range s.Objects {
			ops = append(ops, ir.Op{
				Kind:       ir.KindDropIndex,
				IndexName:  objectName(obj),
				Concurrent: s.Concurrent,
			})
		}
	case pg_query.ObjectType_OBJECT_TABLE:
		for _, obj := range s.Objects {
			ops = append(ops, ir.Op{Kind: ir.KindDropTable, Table: objectName(obj)})
		}
	default:
		// DROP VIEW / TYPE / SCHEMA / DATABASE ... still breaks running code.
		// Surface it instead of returning nil.
		for _, obj := range s.Objects {
			ops = append(ops, ir.Op{Kind: ir.KindOther, Table: objectName(obj)})
		}
	}
	return ops
}

func extractTruncate(s *pg_query.TruncateStmt) []ir.Op {
	var ops []ir.Op
	for _, rel := range s.Relations {
		ops = append(ops, ir.Op{Kind: ir.KindTruncate, Table: relName(rel.GetRangeVar())})
	}
	return ops
}

func extractReindex(s *pg_query.ReindexStmt) []ir.Op {
	concurrent := false
	for _, p := range s.Params {
		if d := p.GetDefElem(); d != nil && strings.EqualFold(d.Defname, "concurrently") {
			concurrent = true
		}
	}
	return []ir.Op{{
		Kind:       ir.KindReindex,
		Table:      relName(s.Relation),
		IndexName:  s.Name,
		Concurrent: concurrent,
	}}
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
			"localtimestamp", "current_date", "current_time":
			return ir.VolStable, name
		case "random", "gen_random_uuid", "uuid_generate_v4", "clock_timestamp",
			"timeofday", "nextval", "setval":
			// timeofday() is VOLATILE: it returns the actual wall clock, not
			// the transaction start, so it cannot be used as a fast default.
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
	case pg_query.ConstrType_CONSTR_EXCLUSION:
		return ir.ConstraintExclusion
	}
	return ir.ConstraintNone
}

// inlineConstraints returns the index-building constraints declared directly
// on a new column. They are equivalent to a separate ADD CONSTRAINT.
func inlineConstraints(cd *pg_query.ColumnDef) []ir.ConstraintKind {
	var out []ir.ConstraintKind
	for _, n := range cd.Constraints {
		c := n.GetConstraint()
		if c == nil {
			continue
		}
		switch c.Contype {
		case pg_query.ConstrType_CONSTR_PRIMARY:
			out = append(out, ir.ConstraintPrimary)
		case pg_query.ConstrType_CONSTR_UNIQUE:
			out = append(out, ir.ConstraintUnique)
		case pg_query.ConstrType_CONSTR_EXCLUSION:
			out = append(out, ir.ConstraintExclusion)
		case pg_query.ConstrType_CONSTR_FOREIGN:
			out = append(out, ir.ConstraintForeignKey)
		}
	}
	return out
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
