package mongodb

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// Values holds field values for inserts and updates, as db.Values does for
// SQL tables.
type Values = db.Values

// Query builds a MongoDB query on a collection, with the fluent API of
// Laravel's query builder. Each method returns a new Query, so a Query may
// be shared and extended safely. Column names follow Laravel MongoDB: id
// is _id, a path ending in .id ends in ._id, and a string of 24 hex digits
// compared with an _id is an ObjectID.
type Query struct {
	conn       *Connection
	connName   string
	collection string

	wheres     []where
	columns    []string
	projection bson.D
	orders     bson.D
	limit      int64
	offset     int64
	groups     []string
	distinct   bool
	hint       any
	err        error
}

// where is one clause of a query's filter.
type where struct {
	or      bool
	not     bool
	compile func() (bson.D, error)
}

func (q *Query) clone() *Query {
	c := *q
	c.wheres = append([]where(nil), q.wheres...)
	c.columns = append([]string(nil), q.columns...)
	c.orders = append(bson.D(nil), q.orders...)
	c.groups = append([]string(nil), q.groups...)

	return &c
}

func (q *Query) fail(err error) *Query {
	c := q.clone()
	if c.err == nil {
		c.err = err
	}

	return c
}

// Connection runs the query on the named connection.
func (q *Query) Connection(name string) *Query {
	c := q.clone()
	c.conn, c.connName = nil, name

	return c
}

// On runs the query on conn.
func (q *Query) On(conn *Connection) *Query {
	c := q.clone()
	c.conn = conn

	return c
}

// CollectionName returns the name of the query's collection.
func (q *Query) CollectionName() string { return q.collection }

// From returns the query on another collection, as Laravel's from does.
func (q *Query) From(collection string) *Query {
	c := q.clone()
	c.collection = collection

	return c
}

func (q *Query) connection(ctx context.Context) (*Connection, error) {
	if q.err != nil {
		return nil, q.err
	}
	if q.conn != nil {
		return q.conn, q.conn.err
	}
	conn, err := ConnectionFrom(ctx, q.connName)
	if err != nil {
		return nil, err
	}

	return conn, conn.err
}

func (q *Query) add(or, not bool, compile func() (bson.D, error)) *Query {
	c := q.clone()
	c.wheres = append(c.wheres, where{or: or, not: not, compile: compile})

	return c
}

// Where adds a comparison of column with value. The operator is one of
// =, !=, <>, <, <=, >, >=, like, not like, ilike, regexp, not regexp,
// regex, not regex, exists, type, mod, size, all, elemmatch, near,
// nearsphere, geowithin, geointersects, or any of them with a leading $:
//
//	q.Where("votes", ">", 100).Where("name", "like", "T%").Where("nickname", "exists", true)
func (q *Query) Where(column, operator string, value any) *Query {
	return q.add(false, false, basic(column, operator, value))
}

// OrWhere adds a comparison joined with or.
func (q *Query) OrWhere(column, operator string, value any) *Query {
	return q.add(true, false, basic(column, operator, value))
}

// WhereEq keeps the documents whose column equals value.
func (q *Query) WhereEq(column string, value any) *Query { return q.Where(column, "=", value) }

// WhereNe keeps the documents whose column doesn't equal value.
func (q *Query) WhereNe(column string, value any) *Query { return q.Where(column, "!=", value) }

// WhereGt keeps the documents whose column is greater than value.
func (q *Query) WhereGt(column string, value any) *Query { return q.Where(column, ">", value) }

// WhereGe keeps the documents whose column is at least value.
func (q *Query) WhereGe(column string, value any) *Query { return q.Where(column, ">=", value) }

// WhereLt keeps the documents whose column is less than value.
func (q *Query) WhereLt(column string, value any) *Query { return q.Where(column, "<", value) }

// WhereLe keeps the documents whose column is at most value.
func (q *Query) WhereLe(column string, value any) *Query { return q.Where(column, "<=", value) }

// OrWhereEq is WhereEq joined with or.
func (q *Query) OrWhereEq(column string, value any) *Query { return q.OrWhere(column, "=", value) }

// OrWhereNe is WhereNe joined with or.
func (q *Query) OrWhereNe(column string, value any) *Query { return q.OrWhere(column, "!=", value) }

// OrWhereGt is WhereGt joined with or.
func (q *Query) OrWhereGt(column string, value any) *Query { return q.OrWhere(column, ">", value) }

// OrWhereGe is WhereGe joined with or.
func (q *Query) OrWhereGe(column string, value any) *Query { return q.OrWhere(column, ">=", value) }

// OrWhereLt is WhereLt joined with or.
func (q *Query) OrWhereLt(column string, value any) *Query { return q.OrWhere(column, "<", value) }

// OrWhereLe is WhereLe joined with or.
func (q *Query) OrWhereLe(column string, value any) *Query { return q.OrWhere(column, "<=", value) }

// WhereGroup adds the clauses that group adds to a fresh query, in
// parentheses:
//
//	q.WhereEq("active", true).WhereGroup(func(q *mongodb.Query) *mongodb.Query {
//		return q.WhereGt("votes", 100).OrWhereEq("role", "admin")
//	})
func (q *Query) WhereGroup(group func(q *Query) *Query) *Query {
	return q.add(false, false, nested(group))
}

// OrWhereGroup is WhereGroup joined with or.
func (q *Query) OrWhereGroup(group func(q *Query) *Query) *Query {
	return q.add(true, false, nested(group))
}

// WhereNot keeps the documents that the group's clauses don't match.
func (q *Query) WhereNot(group func(q *Query) *Query) *Query {
	return q.add(false, true, nested(group))
}

// OrWhereNot is WhereNot joined with or.
func (q *Query) OrWhereNot(group func(q *Query) *Query) *Query {
	return q.add(true, true, nested(group))
}

// Scope applies scope, a reusable function of queries, to the query.
func (q *Query) Scope(scope func(q *Query) *Query) *Query {
	return scope(q)
}

// When applies fn when condition is true.
func (q *Query) When(condition bool, fn func(q *Query) *Query) *Query {
	if !condition {
		return q
	}

	return fn(q)
}

// WhereIn keeps the documents whose column equals one of values, a slice.
func (q *Query) WhereIn(column string, values any) *Query {
	return q.add(false, false, in(column, "$in", values))
}

// WhereNotIn keeps the documents whose column equals none of values.
func (q *Query) WhereNotIn(column string, values any) *Query {
	return q.add(false, false, in(column, "$nin", values))
}

// OrWhereIn is WhereIn joined with or.
func (q *Query) OrWhereIn(column string, values any) *Query {
	return q.add(true, false, in(column, "$in", values))
}

// OrWhereNotIn is WhereNotIn joined with or.
func (q *Query) OrWhereNotIn(column string, values any) *Query {
	return q.add(true, false, in(column, "$nin", values))
}

// WhereNull keeps the documents whose column is null or missing.
func (q *Query) WhereNull(column string) *Query {
	return q.add(false, false, fixed(column, nil))
}

// WhereNotNull keeps the documents whose column holds a value.
func (q *Query) WhereNotNull(column string) *Query {
	return q.add(false, false, fixed(column, bson.D{{Key: "$ne", Value: nil}}))
}

// OrWhereNull is WhereNull joined with or.
func (q *Query) OrWhereNull(column string) *Query {
	return q.add(true, false, fixed(column, nil))
}

// OrWhereNotNull is WhereNotNull joined with or.
func (q *Query) OrWhereNotNull(column string) *Query {
	return q.add(true, false, fixed(column, bson.D{{Key: "$ne", Value: nil}}))
}

// WhereExists keeps the documents that hold column, even as null.
func (q *Query) WhereExists(column string) *Query {
	return q.add(false, false, fixed(column, bson.D{{Key: "$exists", Value: true}}))
}

// WhereNotExists keeps the documents that don't hold column.
func (q *Query) WhereNotExists(column string) *Query {
	return q.add(false, false, fixed(column, bson.D{{Key: "$exists", Value: false}}))
}

// WhereBetween keeps the documents whose column is from low to high,
// inclusive.
func (q *Query) WhereBetween(column string, low, high any) *Query {
	return q.add(false, false, between(column, low, high, false))
}

// WhereNotBetween keeps the documents whose column is below low or above
// high.
func (q *Query) WhereNotBetween(column string, low, high any) *Query {
	return q.add(false, false, between(column, low, high, true))
}

// OrWhereBetween is WhereBetween joined with or.
func (q *Query) OrWhereBetween(column string, low, high any) *Query {
	return q.add(true, false, between(column, low, high, false))
}

// WhereLike keeps the documents whose column matches the SQL pattern, in
// which % matches any text and _ any one character. Matching ignores case
// unless caseSensitive is true.
func (q *Query) WhereLike(column, pattern string, caseSensitive bool) *Query {
	return q.add(false, false, like(column, pattern, caseSensitive, false))
}

// WhereNotLike keeps the documents whose column doesn't match the pattern.
func (q *Query) WhereNotLike(column, pattern string, caseSensitive bool) *Query {
	return q.add(false, false, like(column, pattern, caseSensitive, true))
}

// OrWhereLike is WhereLike joined with or.
func (q *Query) OrWhereLike(column, pattern string, caseSensitive bool) *Query {
	return q.add(true, false, like(column, pattern, caseSensitive, false))
}

// WhereRegex keeps the documents whose column matches the regular
// expression, with options such as i.
func (q *Query) WhereRegex(column, pattern, options string) *Query {
	return q.add(false, false, fixed(column, bson.Regex{Pattern: pattern, Options: options}))
}

// WhereDate keeps the documents whose column, a date, falls on value's day
// in UTC, compared with operator. value is a time.Time or a string such as
// 2026-12-04.
func (q *Query) WhereDate(column, operator string, value any) *Query {
	return q.add(false, false, dateClause(column, operator, value))
}

// WhereYear compares the year of column, a date, with year.
func (q *Query) WhereYear(column, operator string, year int) *Query {
	return q.add(false, false, datePart("$year", column, operator, year))
}

// WhereMonth compares the month of column, a date, with month.
func (q *Query) WhereMonth(column, operator string, month int) *Query {
	return q.add(false, false, datePart("$month", column, operator, month))
}

// WhereDay compares the day of the month of column, a date, with day.
func (q *Query) WhereDay(column, operator string, day int) *Query {
	return q.add(false, false, datePart("$dayOfMonth", column, operator, day))
}

// WhereTime compares the time of day of column, a date, with value,
// written HH, HH:MM, or HH:MM:SS.
func (q *Query) WhereTime(column, operator, value string) *Query {
	return q.add(false, false, timeClause(column, operator, value))
}

// WhereRaw adds filter, a MongoDB query document, as Laravel MongoDB's
// whereRaw(array) does. Never build filter from unvalidated input.
func (q *Query) WhereRaw(filter bson.D) *Query {
	return q.add(false, false, func() (bson.D, error) { return filter, nil })
}

// OrWhereRaw is WhereRaw joined with or.
func (q *Query) OrWhereRaw(filter bson.D) *Query {
	return q.add(true, false, func() (bson.D, error) { return filter, nil })
}

// Select keeps only columns in the documents the query returns, with _id.
func (q *Query) Select(columns ...string) *Query {
	c := q.clone()
	c.columns = append(c.columns[:0], columns...)

	return c
}

// AddSelect adds columns to those Select keeps.
func (q *Query) AddSelect(columns ...string) *Query {
	c := q.clone()
	c.columns = append(c.columns, columns...)

	return c
}

// Project sets the find projection, such as bson.D{{"title", 1}, {"comments", bson.D{{"$slice", 3}}}},
// as Laravel MongoDB's project does. It replaces Select's columns.
func (q *Query) Project(projection bson.D) *Query {
	c := q.clone()
	c.projection = projection

	return c
}

// Distinct makes Get and Pluck return each distinct value of the selected
// column once.
func (q *Query) Distinct(column ...string) *Query {
	c := q.clone()
	c.distinct = true
	if len(column) > 0 {
		c.columns = append([]string(nil), column[0])
	}

	return c
}

// GroupBy groups the documents by columns, so Get returns one document per
// group and aggregates return one value per group.
func (q *Query) GroupBy(columns ...string) *Query {
	c := q.clone()
	c.groups = append(c.groups, columns...)

	return c
}

// OrderBy sorts by column, ascending. The column natural sorts in the order
// documents are stored.
func (q *Query) OrderBy(column string) *Query { return q.order(column, 1) }

// OrderByDesc sorts by column, descending.
func (q *Query) OrderByDesc(column string) *Query { return q.order(column, -1) }

// OrderByDirection sorts by column in direction.
func (q *Query) OrderByDirection(column string, direction db.Direction) *Query {
	if direction == db.Desc {
		return q.OrderByDesc(column)
	}

	return q.OrderBy(column)
}

// Latest sorts by column, newest first, or by created_at when column is
// empty.
func (q *Query) Latest(column string) *Query {
	if column == "" {
		column = "created_at"
	}

	return q.OrderByDesc(column)
}

// Oldest sorts by column, oldest first, or by created_at when column is
// empty.
func (q *Query) Oldest(column string) *Query {
	if column == "" {
		column = "created_at"
	}

	return q.OrderBy(column)
}

// Reorder removes every sort.
func (q *Query) Reorder() *Query {
	c := q.clone()
	c.orders = nil

	return c
}

func (q *Query) order(column string, direction int32) *Query {
	c := q.clone()
	key := codec.Key(column)
	if column == "natural" {
		key = "$natural"
	}
	for i, e := range c.orders {
		if e.Key == key {
			c.orders = append(c.orders[:i:i], c.orders[i+1:]...)
			break
		}
	}
	c.orders = append(c.orders, bson.E{Key: key, Value: direction})

	return c
}

// Limit keeps at most n documents.
func (q *Query) Limit(n int) *Query {
	c := q.clone()
	c.limit = int64(max(n, 0))

	return c
}

// Take is Limit.
func (q *Query) Take(n int) *Query { return q.Limit(n) }

// Offset skips the first n documents.
func (q *Query) Offset(n int) *Query {
	c := q.clone()
	c.offset = int64(max(n, 0))

	return c
}

// Skip is Offset.
func (q *Query) Skip(n int) *Query { return q.Offset(n) }

// ForPage limits the query to the page of perPage documents numbered page,
// from 1.
func (q *Query) ForPage(page, perPage int) *Query {
	return q.Offset((max(page, 1) - 1) * perPage).Limit(perPage)
}

// Hint makes the server use index, its name or its key document.
func (q *Query) Hint(index any) *Query {
	c := q.clone()
	c.hint = index

	return c
}

// String returns the query's MQL, for debugging.
func (q *Query) String() string {
	mql, err := q.ToMQL()
	if err != nil {
		return "mongodb: " + err.Error()
	}
	text, err := bson.MarshalExtJSON(mql.document(), false, false)
	if err != nil {
		return fmt.Sprint(mql)
	}

	return string(text)
}

func operatorName(op string) string {
	op = strings.ToLower(strings.TrimSpace(op))

	return strings.TrimPrefix(op, "$")
}
