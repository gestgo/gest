// Package mongo builds MongoDB filters.
package mongo

import (
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	querybuilder "github.com/gestgo/gest/package/common/query-builder"
)

var operators = map[querybuilder.Operator]string{
	querybuilder.Eq: "$eq", querybuilder.Ne: "$ne", querybuilder.Lt: "$lt", querybuilder.Lte: "$lte",
	querybuilder.Gt: "$gt", querybuilder.Gte: "$gte", querybuilder.In: "$in", querybuilder.NotIn: "$nin",
}

// Parse converts a client's filter on T. An empty filter matches everything.
func Parse[T any](filter []byte) (bson.M, error) {
	n, err := querybuilder.Parse[T](filter)
	if err != nil || n == nil {
		return bson.M{}, err
	}
	return build(n), nil
}

func build(n *querybuilder.Node) bson.M {
	if n.Children != nil {
		list := make(bson.A, len(n.Children))
		for i, c := range n.Children {
			list[i] = build(c)
		}
		if n.Or {
			return bson.M{"$or": list}
		}
		return bson.M{"$and": list}
	}
	path := make([]string, len(n.Field.Path))
	for i, f := range n.Field.Path {
		name, _, _ := strings.Cut(f.Tag.Get("bson"), ",")
		if name == "" {
			name = strings.ToLower(f.Name) // the driver's own default
		}
		path[i] = name
	}
	field := strings.Join(path, ".")
	if n.Operator == querybuilder.Contains {
		return bson.M{field: bson.Regex{Pattern: regexp.QuoteMeta(n.Value.(string)), Options: "i"}}
	}
	return bson.M{field: bson.M{operators[n.Operator]: n.Value}}
}
