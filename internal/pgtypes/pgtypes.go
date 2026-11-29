// Package pgtypes models the small amount of Postgres type information the
// analyzer needs: the internal type name, its typmods, and whether a type
// change is metadata-only or forces a table rewrite.
package pgtypes

import "strings"

// TypeInfo is a normalized view of a Postgres column type.
type TypeInfo struct {
	// Base is the internal pg_catalog name, e.g. "int4", "varchar", "text".
	Base string
	// Mods holds typmods as written, e.g. [200] for varchar(200).
	Mods []int
	// Display is the human-facing form, e.g. "bigint" or "varchar(200)".
	Display string
	// Known is false when the type could not be determined (no schema input).
	Known bool
}

var displayNames = map[string]string{
	"int2":        "smallint",
	"int4":        "integer",
	"int8":        "bigint",
	"float4":      "real",
	"float8":      "double precision",
	"bool":        "boolean",
	"bpchar":      "char",
	"varchar":     "varchar",
	"text":        "text",
	"numeric":     "numeric",
	"timestamptz": "timestamptz",
	"timestamp":   "timestamp",
	"date":        "date",
	"time":        "time",
	"timetz":      "timetz",
	"uuid":        "uuid",
	"jsonb":       "jsonb",
	"json":        "json",
	"bytea":       "bytea",
	"interval":    "interval",
}

// DisplayName renders a type name for humans.
func DisplayName(base string, mods []int) string {
	b := strings.ToLower(base)
	name, ok := displayNames[b]
	if !ok {
		name = b
	}
	if len(mods) == 0 {
		return name
	}
	parts := make([]string, len(mods))
	for i, m := range mods {
		parts[i] = itoa(m)
	}
	return name + "(" + strings.Join(parts, ",") + ")"
}

// IsBinaryCoercible reports whether changing from -> to is metadata-only.
//
// This is deliberately conservative: anything we cannot prove is metadata-only
// is reported as a rewrite. A false "safe" is the one bug this tool must never
// ship.
func IsBinaryCoercible(from, to TypeInfo) bool {
	if !from.Known || !to.Known {
		return false
	}
	if from.Base == to.Base {
		switch from.Base {
		case "varchar", "bpchar":
			// Widening an unconstrained or shorter typmod is metadata-only.
			if len(to.Mods) == 0 {
				return true
			}
			if len(from.Mods) == 0 {
				return false // adding a length constraint requires verification
			}
			return to.Mods[0] >= from.Mods[0]
		default:
			// numeric(10,2) -> numeric(12,2) and friends rewrite the heap.
			return false
		}
	}
	// Binary-coercible cross-type casts in pg_cast (castmethod = 'b').
	if from.Base == "text" && to.Base == "varchar" && len(to.Mods) == 0 {
		return true
	}
	if from.Base == "varchar" && to.Base == "text" {
		return true
	}
	if from.Base == "bpchar" && to.Base == "text" {
		return true
	}
	return false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
