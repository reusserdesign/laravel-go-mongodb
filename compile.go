package mongodb

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// conversions are the operator aliases Laravel MongoDB accepts.
var conversions = map[string]string{
	"=": "eq", "==": "eq", "!=": "ne", "<>": "ne", "<": "lt", "<=": "lte", ">": "gt", ">=": "gte",
	"regexp": "regex", "not regexp": "not regex", "rlike": "regex", "ilike": "like",
	"elemmatch": "elemMatch", "geointersects": "geoIntersects", "geowithin": "geoWithin",
	"nearsphere": "nearSphere", "maxdistance": "maxDistance", "centersphere": "centerSphere",
	"uniquedocs": "uniqueDocs",
}

// operators are the operators Where takes, after conversion.
var operators = map[string]bool{
	"eq": true, "ne": true, "lt": true, "lte": true, "gt": true, "gte": true, "in": true, "nin": true,
	"like": true, "not like": true, "regex": true, "not regex": true, "exists": true, "type": true,
	"mod": true, "size": true, "all": true, "elemMatch": true, "near": true, "nearSphere": true,
	"geoWithin": true, "geoIntersects": true, "geometry": true, "maxDistance": true, "center": true,
	"centerSphere": true, "box": true, "polygon": true, "uniqueDocs": true, "not": true, "text": true,
	"slice": true,
}

// encode returns v as the driver writes it, with structs mapped as
// documents are.
func encode(v any) (any, error) {
	return codec.Value(v)
}

// hasOperator reports whether v is a document with a key that starts with
// $, which an equality would read as a query operator.
func hasOperator(v any) bool {
	switch t := v.(type) {
	case bson.D:
		for _, e := range t {
			if strings.HasPrefix(e.Key, "$") || hasOperator(e.Value) {
				return true
			}
		}
	case bson.A:
		for _, item := range t {
			if hasOperator(item) {
				return true
			}
		}
	}

	return false
}

func castKey(key string, v any) any {
	if !codec.IsIDKey(key) {
		return v
	}
	switch list := v.(type) {
	case bson.A:
		out := make(bson.A, len(list))
		for i, item := range list {
			out[i] = codec.CastID(item)
		}
		return out
	}

	return codec.CastID(v)
}

func basic(column, operator string, value any) func() (bson.D, error) {
	return func() (bson.D, error) {
		op := operatorName(operator)
		if converted, ok := conversions[op]; ok {
			op = converted
		}
		if !operators[op] {
			return nil, fmt.Errorf("mongodb: Where doesn't take the operator %q", operator)
		}
		key := codec.Key(column)
		if re, ok := value.(string); ok && (op == "regex" || op == "not regex") {
			parsed, err := delimitedRegex(re)
			if err != nil {
				return nil, err
			}
			value = parsed
		}
		if op == "like" || op == "not like" {
			pattern, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("mongodb: like takes a string pattern for %s, but got %T", column, value)
			}
			return like(column, pattern, false, op == "not like")()
		}
		v, err := encode(value)
		if err != nil {
			return nil, err
		}
		if op == "in" || op == "nin" {
			return in(column, "$"+op, value)()
		}
		v = castKey(key, v)
		switch op {
		case "eq":
			if hasOperator(v) {
				if codec.IsIDKey(key) {
					return nil, fmt.Errorf("mongodb: the value compared with %s can't hold a MongoDB operator", column)
				}
				return bson.D{{Key: key, Value: bson.D{{Key: "$eq", Value: v}}}}, nil
			}
			return bson.D{{Key: key, Value: v}}, nil
		case "regex":
			return bson.D{{Key: key, Value: v}}, nil
		case "not regex":
			return bson.D{{Key: key, Value: bson.D{{Key: "$not", Value: v}}}}, nil
		}

		return bson.D{{Key: key, Value: bson.D{{Key: "$" + op, Value: v}}}}, nil
	}
}

var regexDelimiters = "/#~"

// delimitedRegex parses a regular expression written with delimiters and
// flags, such as /^john/i, as Laravel MongoDB does.
func delimitedRegex(s string) (bson.Regex, error) {
	if s == "" || !strings.ContainsRune(regexDelimiters, rune(s[0])) {
		return bson.Regex{}, fmt.Errorf("mongodb: missing the starting delimiter in the regular expression %q; the delimiters are / # ~", s)
	}
	delimiter := s[:1]
	end := strings.LastIndex(s, delimiter)
	if end == 0 {
		return bson.Regex{}, fmt.Errorf("mongodb: missing the ending delimiter %s in the regular expression %q", delimiter, s)
	}

	return bson.Regex{Pattern: s[1:end], Options: s[end+1:]}, nil
}

func nested(group func(q *Query) *Query) func() (bson.D, error) {
	return func() (bson.D, error) {
		inner := group(&Query{})
		if inner.err != nil {
			return nil, inner.err
		}

		return inner.filter()
	}
}

func toArray(values any) (bson.A, error) {
	if a, ok := values.(bson.A); ok {
		return a, nil
	}
	rv := reflect.ValueOf(values)
	if !rv.IsValid() || rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, fmt.Errorf("mongodb: WhereIn takes a slice, but got %T", values)
	}
	out := make(bson.A, rv.Len())
	for i := range rv.Len() {
		v, err := encode(rv.Index(i).Interface())
		if err != nil {
			return nil, err
		}
		out[i] = v
	}

	return out, nil
}

func in(column, op string, values any) func() (bson.D, error) {
	return func() (bson.D, error) {
		list, err := toArray(values)
		if err != nil {
			return nil, err
		}
		key := codec.Key(column)

		return bson.D{{Key: key, Value: bson.D{{Key: op, Value: castKey(key, list)}}}}, nil
	}
}

func fixed(column string, condition any) func() (bson.D, error) {
	return func() (bson.D, error) {
		return bson.D{{Key: codec.Key(column), Value: condition}}, nil
	}
}

func between(column string, low, high any, not bool) func() (bson.D, error) {
	return func() (bson.D, error) {
		key := codec.Key(column)
		lo, err := encode(low)
		if err != nil {
			return nil, err
		}
		hi, err := encode(high)
		if err != nil {
			return nil, err
		}
		lo, hi = castKey(key, lo), castKey(key, hi)
		if not {
			return bson.D{{Key: "$or", Value: bson.A{
				bson.D{{Key: key, Value: bson.D{{Key: "$lt", Value: lo}}}},
				bson.D{{Key: key, Value: bson.D{{Key: "$gt", Value: hi}}}},
			}}}, nil
		}

		return bson.D{{Key: key, Value: bson.D{{Key: "$gte", Value: lo}, {Key: "$lte", Value: hi}}}}, nil
	}
}

var (
	likeWildcards = regexp.MustCompile(`(^|[^\\])%+`)
	likeAny       = regexp.MustCompile(`(^|[^\\])_`)
	likeEscaped   = regexp.MustCompile(`\\\\(%|_)`)
)

// likeRegex returns the regular expression of a SQL LIKE pattern, as
// Laravel MongoDB writes it: unescaped % is .*, unescaped _ is ., and the
// rest matches literally.
func likeRegex(pattern string) string {
	quoted := regexp.QuoteMeta(pattern)
	quoted = likeWildcards.ReplaceAllString(quoted, "$1.*")
	// Consecutive underscores need a second pass: each match consumes the
	// character before the next underscore.
	for likeAny.MatchString(quoted) {
		next := likeAny.ReplaceAllString(quoted, "$1.")
		if next == quoted {
			break
		}
		quoted = next
	}
	quoted = likeEscaped.ReplaceAllString(quoted, "$1")

	return "^" + quoted + "$"
}

func like(column, pattern string, caseSensitive, not bool) func() (bson.D, error) {
	return func() (bson.D, error) {
		options := "i"
		if caseSensitive {
			options = ""
		}
		re := bson.Regex{Pattern: likeRegex(pattern), Options: options}
		key := codec.Key(column)
		if not {
			return bson.D{{Key: key, Value: bson.D{{Key: "$not", Value: re}}}}, nil
		}

		return bson.D{{Key: key, Value: re}}, nil
	}
}

func dateOperator(operator, method string) (string, error) {
	op := operatorName(operator)
	if converted, ok := conversions[op]; ok {
		op = converted
	}
	switch op {
	case "eq", "ne", "lt", "lte", "gt", "gte":
		return op, nil
	}

	return "", fmt.Errorf("mongodb: %s doesn't take the operator %q; it takes =, !=, <, <=, >, >=", method, operator)
}

func dateClause(column, operator string, value any) func() (bson.D, error) {
	return func() (bson.D, error) {
		op, err := dateOperator(operator, "WhereDate")
		if err != nil {
			return nil, err
		}
		var day time.Time
		switch v := value.(type) {
		case time.Time:
			day = v.UTC()
		case string:
			if day, err = time.Parse(time.DateOnly, v); err != nil {
				if day, err = time.Parse(time.RFC3339, v); err != nil {
					return nil, fmt.Errorf("mongodb: WhereDate takes a date such as 2026-12-04, but got %q", v)
				}
			}
		default:
			return nil, fmt.Errorf("mongodb: WhereDate takes a time.Time or a string, but got %T", value)
		}
		start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
		end := start.Add(24*time.Hour - time.Millisecond)
		startOf, endOf := bson.NewDateTimeFromTime(start), bson.NewDateTimeFromTime(end)
		key := codec.Key(column)
		switch op {
		case "eq":
			return bson.D{{Key: key, Value: bson.D{{Key: "$gte", Value: startOf}, {Key: "$lte", Value: endOf}}}}, nil
		case "ne":
			return bson.D{{Key: key, Value: bson.D{{Key: "$not", Value: bson.D{{Key: "$gte", Value: startOf}, {Key: "$lte", Value: endOf}}}}}}, nil
		case "lt", "gte":
			return bson.D{{Key: key, Value: bson.D{{Key: "$" + op, Value: startOf}}}}, nil
		}

		return bson.D{{Key: key, Value: bson.D{{Key: "$" + op, Value: endOf}}}}, nil
	}
}

func datePart(part, column, operator string, value int) func() (bson.D, error) {
	return func() (bson.D, error) {
		op, err := dateOperator(operator, map[string]string{"$year": "WhereYear", "$month": "WhereMonth", "$dayOfMonth": "WhereDay"}[part])
		if err != nil {
			return nil, err
		}

		return bson.D{{Key: "$expr", Value: bson.D{{Key: "$" + op, Value: bson.A{
			bson.D{{Key: part, Value: "$" + codec.Key(column)}},
			int32(value),
		}}}}}, nil
	}
}

var timeOfDay = regexp.MustCompile(`^(?:[01][0-9]|2[0-3])(:[0-5][0-9](:[0-5][0-9])?)?$`)

func timeClause(column, operator, value string) func() (bson.D, error) {
	return func() (bson.D, error) {
		op, err := dateOperator(operator, "WhereTime")
		if err != nil {
			return nil, err
		}
		match := timeOfDay.FindStringSubmatch(value)
		if match == nil {
			return nil, fmt.Errorf("mongodb: invalid time format, expected HH:MM:SS, HH:MM or HH, got %q", value)
		}
		format := "%H"
		switch {
		case match[2] != "":
			format = "%H:%M:%S"
		case match[1] != "":
			format = "%H:%M"
		}

		return bson.D{{Key: "$expr", Value: bson.D{{Key: "$" + op, Value: bson.A{
			bson.D{{Key: "$dateToString", Value: bson.D{{Key: "date", Value: "$" + codec.Key(column)}, {Key: "format", Value: format}}}},
			value,
		}}}}}, nil
	}
}

// filter compiles the query's clauses. Clauses joined with and form
// groups, and or joins the groups, as SQL's precedence does: a and b or c
// is (a and b) or c. A query of one clause is that clause's document.
func (q *Query) filter() (bson.D, error) {
	if q.err != nil {
		return nil, q.err
	}
	var groups [][]bson.D
	for i, w := range q.wheres {
		doc, err := w.compile()
		if err != nil {
			return nil, err
		}
		if len(doc) == 0 {
			continue
		}
		if w.not {
			doc = bson.D{{Key: "$nor", Value: bson.A{doc}}}
		}
		if i == 0 || w.or || len(groups) == 0 {
			groups = append(groups, []bson.D{doc})
			continue
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], doc)
	}
	group := func(clauses []bson.D) bson.D {
		if len(clauses) == 1 {
			return clauses[0]
		}
		and := make(bson.A, len(clauses))
		for i, c := range clauses {
			and[i] = c
		}
		return bson.D{{Key: "$and", Value: and}}
	}
	switch len(groups) {
	case 0:
		return bson.D{}, nil
	case 1:
		return group(groups[0]), nil
	}
	or := make(bson.A, len(groups))
	for i, g := range groups {
		or[i] = group(g)
	}

	return bson.D{{Key: "$or", Value: or}}, nil
}

// projectionDoc returns the find projection of the selected columns.
func (q *Query) projectionDoc() bson.D {
	if q.projection != nil {
		return q.projection
	}
	if len(q.columns) == 0 {
		return nil
	}
	doc := bson.D{}
	for _, column := range q.columns {
		if column == "*" {
			return nil
		}
		doc = append(doc, bson.E{Key: codec.Key(column), Value: int32(1)})
	}

	return doc
}

// FindOptions are the options of a find command.
type FindOptions struct {
	Sort       bson.D
	Skip       int64
	Limit      int64
	Projection bson.D
	Hint       any
}

// MQL is the command a query runs, as Laravel MongoDB's toMql returns it.
type MQL struct {
	// Command is find, aggregate, distinct, or countDocuments.
	Command string
	// Filter is the find, distinct, or countDocuments filter.
	Filter bson.D
	// Options are the find options.
	Options FindOptions
	// Pipeline is the aggregate pipeline.
	Pipeline bson.A
	// Field is the field distinct returns.
	Field string
}

func (m MQL) document() bson.D {
	switch m.Command {
	case "aggregate":
		return bson.D{{Key: "aggregate", Value: m.Pipeline}}
	case "distinct":
		return bson.D{{Key: "distinct", Value: m.Field}, {Key: "filter", Value: m.Filter}}
	}
	doc := bson.D{{Key: m.Command, Value: m.Filter}}
	if m.Options.Sort != nil {
		doc = append(doc, bson.E{Key: "sort", Value: m.Options.Sort})
	}
	if m.Options.Skip > 0 {
		doc = append(doc, bson.E{Key: "skip", Value: m.Options.Skip})
	}
	if m.Options.Limit > 0 {
		doc = append(doc, bson.E{Key: "limit", Value: m.Options.Limit})
	}
	if m.Options.Projection != nil {
		doc = append(doc, bson.E{Key: "projection", Value: m.Options.Projection})
	}

	return doc
}

// ToMQL returns the command Get runs: a find, a distinct, or, for a
// grouped query, an aggregate.
func (q *Query) ToMQL() (MQL, error) {
	filter, err := q.filter()
	if err != nil {
		return MQL{}, err
	}
	if len(q.groups) > 0 {
		pipeline, err := q.groupPipeline(filter, "", "")
		return MQL{Command: "aggregate", Pipeline: pipeline}, err
	}
	if q.distinct {
		field := "_id"
		if len(q.columns) > 0 {
			field = codec.Key(q.columns[0])
		}
		return MQL{Command: "distinct", Filter: filter, Field: field}, nil
	}

	return MQL{Command: "find", Filter: filter, Options: FindOptions{
		Sort:       q.orders,
		Skip:       q.offset,
		Limit:      q.limit,
		Projection: q.projectionDoc(),
		Hint:       q.hint,
	}}, nil
}

// groupPipeline returns the aggregation that groups the query's documents
// by its groups and, when function isn't empty, folds column with it into
// a field named aggregate, as Laravel MongoDB writes it.
func (q *Query) groupPipeline(filter bson.D, function, column string) (bson.A, error) {
	pipeline := bson.A{}
	if len(filter) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: filter}})
	}
	group := bson.D{}
	var id any
	if len(q.groups) > 0 {
		keys := bson.D{}
		for _, g := range q.groups {
			key := codec.Key(g)
			keys = append(keys, bson.E{Key: key, Value: "$" + key})
		}
		id = keys
		for _, g := range q.groups {
			key := codec.Key(g)
			group = append(group, bson.E{Key: key, Value: bson.D{{Key: "$last", Value: "$" + key}}})
		}
		if function == "" {
			for _, c := range q.columns {
				key := codec.Key(c)
				if key == "_id" || slicesContainsKey(group, key) {
					continue
				}
				group = append(group, bson.E{Key: strings.ReplaceAll(key, ".", "_"), Value: bson.D{{Key: "$last", Value: "$" + key}}})
			}
		}
	}
	var set bson.D
	if function != "" {
		key := codec.Key(column)
		if before, after, ok := strings.Cut(column, ".*."); ok {
			pipeline = append(pipeline, bson.D{{Key: "$unwind", Value: "$" + before}})
			key = before + "." + after
		}
		switch {
		case function == "count" && (column == "*" || column == ""):
			group = append(group, bson.E{Key: "aggregate", Value: bson.D{{Key: "$sum", Value: int32(1)}}})
		case function == "count":
			group = append(group, bson.E{Key: "aggregate", Value: bson.D{{Key: "$addToSet", Value: "$" + key}}})
			set = bson.D{{Key: "aggregate", Value: bson.D{{Key: "$size", Value: "$aggregate"}}}}
		default:
			group = append(group, bson.E{Key: "aggregate", Value: bson.D{{Key: "$" + function, Value: "$" + key}}})
		}
	}
	pipeline = append(pipeline, bson.D{{Key: "$group", Value: append(bson.D{{Key: "_id", Value: id}}, group...)}})
	if set != nil {
		pipeline = append(pipeline, bson.D{{Key: "$set", Value: set}})
	}
	if len(q.orders) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$sort", Value: q.orders}})
	}
	if q.offset > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$skip", Value: q.offset}})
	}
	if q.limit > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$limit", Value: q.limit}})
	}
	if q.projection != nil {
		pipeline = append(pipeline, bson.D{{Key: "$project", Value: q.projection}})
	}

	return pipeline, nil
}

func slicesContainsKey(d bson.D, key string) bool {
	for _, e := range d {
		if e.Key == key {
			return true
		}
	}

	return false
}
