// Package gorm builds GORM conditions.
package gorm

import (
	"fmt"
	"strings"
	"sync"

	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	querybuilder "github.com/gestgo/gest/package/common/query-builder"
)

// Parse converts a client's filter on the model T for use with db.Where. An
// empty filter returns nil; do not pass that to Where.
func Parse[T any](filter []byte, names schema.Namer) (clause.Expression, error) {
	n, err := querybuilder.Parse[T](filter)
	if err != nil || n == nil {
		return nil, err
	}
	s, err := schema.Parse(new(T), &cache, names)
	if err != nil {
		return nil, err
	}
	return build(n, s)
}

var cache sync.Map

func build(n *querybuilder.Node, s *schema.Schema) (clause.Expression, error) {
	if n.Children != nil {
		list := make([]clause.Expression, len(n.Children))
		for i, c := range n.Children {
			e, err := build(c, s)
			if err != nil {
				return nil, err
			}
			list[i] = e
		}
		if n.Or {
			return clause.And(clause.Or(list...)), nil
		}
		return clause.And(list...), nil
	}
	f := s.LookUpField(n.Field.Path[0].Name)
	if len(n.Field.Path) != 1 || f == nil || f.DBName == "" {
		return nil, fmt.Errorf("%w: cannot filter by %q", querybuilder.ErrInvalid, n.Field.Name)
	}
	col := clause.Column{Table: clause.CurrentTable, Name: f.DBName}
	switch n.Operator {
	case querybuilder.Contains:
		pattern := "%" + strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(strings.ToLower(n.Value.(string))) + "%"
		return clause.Expr{SQL: "LOWER(?) LIKE ? ESCAPE '!'", Vars: []any{col, pattern}}, nil
	case querybuilder.In:
		return clause.Expr{SQL: "? IN ?", Vars: []any{col, n.Value}}, nil
	case querybuilder.NotIn:
		return clause.Expr{SQL: "? NOT IN ?", Vars: []any{col, n.Value}}, nil
	case querybuilder.Ne:
		return clause.Expr{SQL: "? <> ?", Vars: []any{col, n.Value}}, nil
	default: // the remaining operators are spelled the same in SQL
		return clause.Expr{SQL: "? " + string(n.Operator) + " ?", Vars: []any{col, n.Value}}, nil
	}
}
