package mongodb

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// Decode decodes the document raw into dst, a pointer to a struct, a map,
// or a bson.D, mapping struct fields as the query builder does: each
// field's key is its snake-case name unless a bson or db tag names it, ID
// is _id, and ObjectIDs decode into string fields as hex.
func Decode(raw bson.Raw, dst any) error {
	return codec.Decode(raw, dst)
}

// Encode returns v, a struct, a map, or a bson.D, as the document the query
// builder writes for it.
func Encode(v any) (bson.D, error) {
	return codec.Encode(v)
}

func decodeAll[T any](raws []bson.Raw) ([]T, error) {
	out := make([]T, len(raws))
	for i, raw := range raws {
		if err := codec.Decode(raw, &out[i]); err != nil {
			return nil, err
		}
	}

	return out, nil
}

// raw runs the query and returns its documents undecoded.
func (q *Query) raw(ctx context.Context) ([]bson.Raw, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return nil, err
	}
	mql, err := q.ToMQL()
	if err != nil {
		return nil, err
	}
	ns := conn.namespace(q.collection)
	switch mql.Command {
	case "aggregate":
		return conn.backend.Aggregate(ctx, ns, mql.Pipeline)
	case "distinct":
		values, err := conn.backend.Distinct(ctx, ns, mql.Field, mql.Filter)
		if err != nil {
			return nil, err
		}
		docs := make([]bson.Raw, len(values))
		for i, v := range values {
			doc, err := bson.Marshal(bson.D{{Key: mql.Field, Value: v}})
			if err != nil {
				return nil, err
			}
			docs[i] = doc
		}
		return docs, nil
	}

	return conn.backend.Find(ctx, ns, mql.Filter, backend.Find(mql.Options))
}

// Get runs the query and decodes each document into T, a struct, a map, or
// a bson.D. A distinct query decodes each distinct value. When nothing
// matches, Get returns an empty slice.
func (q *Query) Get[T any](ctx context.Context) ([]T, error) {
	if q.distinct && len(q.groups) == 0 {
		field := "_id"
		if len(q.columns) > 0 {
			field = q.columns[0]
		}
		return q.Pluck[T](ctx, field)
	}
	raws, err := q.raw(ctx)
	if err != nil {
		return nil, err
	}

	return decodeAll[T](raws)
}

// First returns the first matching document, or a *db.NotFoundError,
// which responds with a 404, when none matches.
func (q *Query) First[T any](ctx context.Context) (T, error) {
	var zero T
	found, err := q.Limit(1).Get[T](ctx)
	if err != nil {
		return zero, err
	}
	if len(found) == 0 {
		return zero, &db.NotFoundError{Table: q.collection}
	}

	return found[0], nil
}

// Find returns the document whose _id is id. A string of 24 hex digits
// finds an ObjectID.
func (q *Query) Find[T any](ctx context.Context, id any) (T, error) {
	return q.WhereEq("_id", id).First[T](ctx)
}

// Sole returns the only matching document. It returns a *db.NotFoundError
// when none matches, and an error when more than one does.
func (q *Query) Sole[T any](ctx context.Context) (T, error) {
	var zero T
	found, err := q.Limit(2).Get[T](ctx)
	if err != nil {
		return zero, err
	}
	switch len(found) {
	case 0:
		return zero, &db.NotFoundError{Table: q.collection}
	case 1:
		return found[0], nil
	}

	return zero, fmt.Errorf("mongodb: more than one document in %s matched the query", q.collection)
}

// Value returns column of the first matching document.
func (q *Query) Value[V any](ctx context.Context, column string) (V, error) {
	var zero V
	values, err := q.Limit(1).Pluck[V](ctx, column)
	if err != nil {
		return zero, err
	}
	if len(values) == 0 {
		return zero, &db.NotFoundError{Table: q.collection}
	}

	return values[0], nil
}

// Pluck returns column of each matching document, decoded into V; a
// document without the column gives V's zero value. On a distinct query,
// Pluck returns each distinct value once.
func (q *Query) Pluck[V any](ctx context.Context, column string) ([]V, error) {
	key := codec.Key(column)
	if q.distinct && len(q.groups) == 0 {
		conn, err := q.connection(ctx)
		if err != nil {
			return nil, err
		}
		filter, err := q.filter()
		if err != nil {
			return nil, err
		}
		values, err := conn.backend.Distinct(ctx, conn.namespace(q.collection), key, filter)
		if err != nil {
			return nil, err
		}
		out := make([]V, len(values))
		for i, v := range values {
			if err := codec.DecodeValue(v, reflect.ValueOf(&out[i]).Elem()); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	selected := q
	if q.projection == nil && len(q.groups) == 0 {
		selected = q.Select(column)
	}
	raws, err := selected.raw(ctx)
	if err != nil {
		return nil, err
	}
	if len(q.groups) > 0 {
		key = strings.ReplaceAll(key, ".", "_")
	}
	out := make([]V, len(raws))
	for i, raw := range raws {
		v, err := raw.LookupErr(strings.Split(key, ".")...)
		if err != nil {
			continue
		}
		if err := codec.DecodeValue(v, reflect.ValueOf(&out[i]).Elem()); err != nil {
			return nil, err
		}
	}

	return out, nil
}

// Exists reports whether any document matches.
func (q *Query) Exists(ctx context.Context) (bool, error) {
	raws, err := q.Project(bson.D{{Key: "_id", Value: int32(1)}}).Limit(1).raw(ctx)

	return len(raws) > 0, err
}

// DoesntExist reports whether no document matches.
func (q *Query) DoesntExist(ctx context.Context) (bool, error) {
	exists, err := q.Exists(ctx)

	return !exists, err
}

// Count returns the number of matching documents, or of groups for a
// grouped query.
func (q *Query) Count(ctx context.Context) (int, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return 0, err
	}
	filter, err := q.filter()
	if err != nil {
		return 0, err
	}
	ns := conn.namespace(q.collection)
	if len(q.groups) > 0 || q.distinct {
		var pipeline bson.A
		if q.distinct {
			grouped := q.clone()
			grouped.groups = []string{"_id"}
			if len(q.columns) > 0 {
				grouped.groups = []string{q.columns[0]}
			}
			grouped.orders, grouped.limit, grouped.offset = nil, 0, 0
			pipeline, err = grouped.groupPipeline(filter, "", "")
		} else {
			grouped := q.clone()
			grouped.orders, grouped.limit, grouped.offset = nil, 0, 0
			pipeline, err = grouped.groupPipeline(filter, "", "")
		}
		if err != nil {
			return 0, err
		}
		pipeline = append(pipeline, bson.D{{Key: "$count", Value: "aggregate"}})
		raws, err := conn.backend.Aggregate(ctx, ns, pipeline)
		if err != nil || len(raws) == 0 {
			return 0, err
		}
		return int(raws[0].Lookup("aggregate").AsInt64()), nil
	}
	if q.limit > 0 || q.offset > 0 {
		pipeline := bson.A{bson.D{{Key: "$match", Value: filter}}}
		if q.offset > 0 {
			pipeline = append(pipeline, bson.D{{Key: "$skip", Value: q.offset}})
		}
		if q.limit > 0 {
			pipeline = append(pipeline, bson.D{{Key: "$limit", Value: q.limit}})
		}
		pipeline = append(pipeline, bson.D{{Key: "$count", Value: "aggregate"}})
		raws, err := conn.backend.Aggregate(ctx, ns, pipeline)
		if err != nil || len(raws) == 0 {
			return 0, err
		}
		return int(raws[0].Lookup("aggregate").AsInt64()), nil
	}
	n, err := conn.backend.Count(ctx, ns, filter)

	return int(n), err
}

// Sum returns the sum of column over the matching documents. A column such
// as items.*.price sums a field of each element of an array.
func (q *Query) Sum[V any](ctx context.Context, column string) (V, error) {
	return aggregateValue[V](ctx, q, "sum", column)
}

// Avg returns the average of column over the matching documents.
func (q *Query) Avg[V any](ctx context.Context, column string) (V, error) {
	return aggregateValue[V](ctx, q, "avg", column)
}

// Min returns the least value of column among the matching documents.
func (q *Query) Min[V any](ctx context.Context, column string) (V, error) {
	return aggregateValue[V](ctx, q, "min", column)
}

// Max returns the greatest value of column among the matching documents.
func (q *Query) Max[V any](ctx context.Context, column string) (V, error) {
	return aggregateValue[V](ctx, q, "max", column)
}

// CountDistinct returns the number of distinct values of column.
func (q *Query) CountDistinct(ctx context.Context, column string) (int, error) {
	return aggregateValue[int](ctx, q, "count", column)
}

// AggregateByGroup returns one document per group of a grouped query, with
// function (sum, avg, min, max, or count) of column in its aggregate field.
func (q *Query) AggregateByGroup[T any](ctx context.Context, function, column string) ([]T, error) {
	raws, err := q.aggregateRaw(ctx, function, column)
	if err != nil {
		return nil, err
	}

	return decodeAll[T](raws)
}

func (q *Query) aggregateRaw(ctx context.Context, function, column string) ([]bson.Raw, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return nil, err
	}
	filter, err := q.filter()
	if err != nil {
		return nil, err
	}
	pipeline, err := q.groupPipeline(filter, function, column)
	if err != nil {
		return nil, err
	}

	return conn.backend.Aggregate(ctx, conn.namespace(q.collection), pipeline)
}

func aggregateValue[V any](ctx context.Context, q *Query, function, column string) (V, error) {
	var zero V
	if len(q.groups) > 0 {
		return zero, errors.New("mongodb: a grouped query returns one aggregate per group: use AggregateByGroup")
	}
	unbounded := q.clone()
	unbounded.orders = nil
	raws, err := unbounded.aggregateRaw(ctx, function, column)
	if err != nil || len(raws) == 0 {
		return zero, err
	}
	v, err := raws[0].LookupErr("aggregate")
	if err != nil {
		return zero, nil
	}
	err = codec.DecodeValue(v, reflect.ValueOf(&zero).Elem())

	return zero, err
}

// Chunk returns the matching documents in slices of size, reading one
// slice at a time with Skip and Limit. Sort the query so its pages are
// stable; ChunkByID needs no sort.
func (q *Query) Chunk[T any](ctx context.Context, size int) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		if size < 1 {
			yield(nil, errors.New("mongodb: Chunk needs a size of at least 1"))
			return
		}
		for page := 0; ; page++ {
			items, err := q.Offset(int(q.offset) + page*size).Limit(size).Get[T](ctx)
			if err != nil {
				yield(nil, err)
				return
			}
			if len(items) == 0 || !yield(items, nil) || len(items) < size {
				return
			}
		}
	}
}

// ChunkByID returns the matching documents in slices of size, in _id
// order, reading each slice after the last _id of the one before, so
// writes between slices don't skip documents.
func (q *Query) ChunkByID[T any](ctx context.Context, size int) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		if size < 1 {
			yield(nil, errors.New("mongodb: ChunkByID needs a size of at least 1"))
			return
		}
		var last any
		for {
			page := q.Reorder().OrderBy("_id").Limit(size)
			if last != nil {
				page = page.WhereRaw(bson.D{{Key: "_id", Value: bson.D{{Key: "$gt", Value: last}}}})
			}
			raws, err := page.raw(ctx)
			if err != nil {
				yield(nil, err)
				return
			}
			if len(raws) == 0 {
				return
			}
			items, err := decodeAll[T](raws)
			if err != nil {
				yield(nil, err)
				return
			}
			var id any
			lastID := raws[len(raws)-1].Lookup("_id")
			if err := bson.UnmarshalValue(lastID.Type, lastID.Value, &id); err != nil {
				yield(nil, err)
				return
			}
			last = id
			if !yield(items, nil) || len(raws) < size {
				return
			}
		}
	}
}

// Cursor returns the matching documents one at a time, reading them a
// thousand at a time in _id order.
func (q *Query) Cursor[T any](ctx context.Context) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for items, err := range q.ChunkByID[T](ctx, 1000) {
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, item := range items {
				if !yield(item, nil) {
					return
				}
			}
		}
	}
}

// Paginate returns the page of matching documents and the total count.
func (q *Query) Paginate[T any](ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	unbounded := q.clone()
	unbounded.limit, unbounded.offset = 0, 0
	total, err := unbounded.Count(ctx)
	if err != nil {
		return nil, err
	}
	items := []T{}
	if offset := page.Offset(); offset < total {
		if items, err = unbounded.Offset(offset).Limit(max(page.Size, 1)).Get[T](ctx); err != nil {
			return nil, err
		}
	}

	return pagination.New(items, total, page), nil
}

// SimplePaginate returns the page of matching documents without counting
// them, reading one more to learn whether there is a next page.
func (q *Query) SimplePaginate[T any](ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	items, err := q.Offset(page.Offset()).Limit(max(page.Size, 1) + 1).Get[T](ctx)
	if err != nil {
		return nil, err
	}

	return pagination.NewSimple(items, page), nil
}
