// Package ir defines the parser-independent representation of a migration
// statement. Rules match on this IR, never on a parser AST, so the parser can
// be swapped without touching the rule matrix.
package ir

import "github.com/AnshGour16/migrate-check/internal/pgtypes"

// Kind identifies the operation a statement performs.
type Kind int

const (
	KindOther Kind = iota
	KindCreateTable
	KindAddColumn
	KindAlterColumnType
	KindSetNotNull
	KindDropNotNull
	KindSetDefault
	KindDropDefault
	KindAddConstraint
	KindDropConstraint
	KindValidateConstraint
	KindDropColumn
	KindRenameColumn
	KindRenameTable
	KindCreateIndex
	KindDropIndex
	KindDropTable
	KindTruncate
	KindReindex
	KindSetLogged
	KindSetAccessMethod
	KindVacuumFull
	KindCluster
	KindSetTableSpace

	// kindMax is a sentinel, not an operation. Keep it last.
	kindMax
)

// AllKinds returns every Kind in declaration order. Tests use it to prove that
// no Kind can fall through the rule matrix unclassified.
func AllKinds() []Kind {
	out := make([]Kind, 0, int(kindMax))
	for k := KindOther; k < kindMax; k++ {
		out = append(out, k)
	}
	return out
}

// ConstraintKind narrows KindAddConstraint.
type ConstraintKind int

const (
	ConstraintNone ConstraintKind = iota
	ConstraintCheck
	ConstraintForeignKey
	ConstraintUnique
	ConstraintPrimary
	ConstraintExclusion
)

// LockMode is the strongest lock the operation takes on the table.
type LockMode int

const (
	LockNone LockMode = iota
	LockShareUpdateExclusive
	LockShare
	LockShareRowExclusive
	LockAccessExclusive
)

func (l LockMode) String() string {
	switch l {
	case LockShareUpdateExclusive:
		return "SHARE UPDATE EXCLUSIVE"
	case LockShare:
		return "SHARE"
	case LockShareRowExclusive:
		return "SHARE ROW EXCLUSIVE"
	case LockAccessExclusive:
		return "ACCESS EXCLUSIVE"
	default:
		return "none"
	}
}

// Blocks describes what the lock mode prevents.
func (l LockMode) Blocks() string {
	switch l {
	case LockShareUpdateExclusive:
		return "does not block reads or writes"
	case LockShare:
		return "blocks INSERT, UPDATE, DELETE (reads continue)"
	case LockShareRowExclusive:
		return "blocks writes to every referencing table"
	case LockAccessExclusive:
		return "blocks SELECT, INSERT, UPDATE, DELETE"
	default:
		return "nothing"
	}
}

// Rewrite says whether the operation physically copies data.
type Rewrite int

const (
	RewriteNone Rewrite = iota
	RewriteHeap
	RewriteIndex
	RewriteHeapAndIndex
)

func (r Rewrite) String() string {
	switch r {
	case RewriteHeap:
		return "heap"
	case RewriteIndex:
		return "index build"
	case RewriteHeapAndIndex:
		return "heap + indexes"
	default:
		return "no"
	}
}

// Volatility classifies a DEFAULT expression. Postgres 11+ can add a column
// with a non-volatile default without rewriting the table.
type Volatility int

const (
	VolImmutable Volatility = iota
	VolStable
	VolVolatile
	VolUnknown
)

func (v Volatility) IsFastDefault() bool {
	return v == VolImmutable || v == VolStable
}

// Severity is the verdict, ordered from best to worst.
type Severity int

const (
	Safe Severity = iota
	Guarded
	Unsafe
	Blocked
)

func (s Severity) String() string {
	switch s {
	case Safe:
		return "safe"
	case Guarded:
		return "guarded"
	case Unsafe:
		return "unsafe"
	case Blocked:
		return "blocked"
	default:
		return "unknown"
	}
}

// ParseSeverity is the inverse of String, used by the corpus.
func ParseSeverity(s string) (Severity, bool) {
	switch s {
	case "safe":
		return Safe, true
	case "guarded":
		return Guarded, true
	case "unsafe":
		return Unsafe, true
	case "blocked":
		return Blocked, true
	}
	return Safe, false
}

// Op is one classified operation. A single SQL statement can yield several
// Ops (ALTER TABLE with multiple subcommands).
type Op struct {
	Kind   Kind
	Table  string
	Column string

	// AddColumn / AlterColumnType
	TypeName    pgtypes.TypeInfo
	FromType    pgtypes.TypeInfo // resolved from --schema for type changes
	HasDefault  bool
	Volatility  Volatility
	DefaultFunc string
	NotNull     bool
	// Generated is set for identity columns and GENERATED ... STORED columns.
	// Both populate existing rows, so adding one rewrites the table.
	Generated bool

	// Constraints
	Constraint     ConstraintKind
	ConstraintName string
	NotValid       bool
	// UsingIndex is set for ADD CONSTRAINT ... USING INDEX, which adopts an
	// already-built index instead of building one under ACCESS EXCLUSIVE.
	UsingIndex bool

	// Indexes
	IndexName  string
	Concurrent bool
	Unique     bool

	// Context
	InTransaction bool
	Location      int32
	Raw           string
}

// Statement is a single SQL statement and the ops it produced.
type Statement struct {
	SQL           string
	Line          int
	EndLine       int
	Ops           []Op
	InTransaction bool
}
