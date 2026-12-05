package document

import (
	"context"
	"iter"
	"reflect"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

type trashed int

const (
	withoutTrashed trashed = iota
	withTrashed
	onlyTrashed
)

// Builder queries a model's collection. It has the methods of
// mongodb.Query, returns models, loads relationships named by With, and
// leaves soft deleted models out unless WithTrashed or OnlyTrashed says
// otherwise. Each method returns a new Builder.
type Builder[T any] struct {
	q       *mongodb.Query
	eager   []string
	trashed trashed
	err     error
}

// Query starts a query on T's collection.
func Query[T any]() *Builder[T] {
	m, err := metaOf[T]()
	if err != nil {
		return &Builder[T]{q: mongodb.Table(""), err: err}
	}

	return &Builder[T]{q: m.query()}
}

func (b *Builder[T]) with(q *mongodb.Query) *Builder[T] {
	c := *b
	c.q = q
	c.eager = append([]string(nil), b.eager...)

	return &c
}

func (b *Builder[T]) inner(group func(*Builder[T]) *Builder[T]) func(*mongodb.Query) *mongodb.Query {
	return func(q *mongodb.Query) *mongodb.Query {
		return group(&Builder[T]{q: q}).q
	}
}

// Base returns the mongodb.Query the builder runs, with its soft delete
// scope, for the query builder's other methods, such as Distinct or
// Aggregate.
func (b *Builder[T]) Base() *mongodb.Query {
	q := b.q
	m, err := metaOf[T]()
	if err != nil {
		return q
	}
	if m.softDeletes() {
		switch b.trashed {
		case withoutTrashed:
			q = q.WhereNull(m.deletedAt.Key)
		case onlyTrashed:
			q = q.WhereNotNull(m.deletedAt.Key)
		}
	}

	return q
}

// Connection runs the query on the named connection.
func (b *Builder[T]) Connection(name string) *Builder[T] { return b.with(b.q.Connection(name)) }

// Where adds a comparison; see mongodb.Query.Where.
func (b *Builder[T]) Where(column, operator string, value any) *Builder[T] {
	return b.with(b.q.Where(column, operator, value))
}

// OrWhere adds a comparison joined with or.
func (b *Builder[T]) OrWhere(column, operator string, value any) *Builder[T] {
	return b.with(b.q.OrWhere(column, operator, value))
}

// WhereEq keeps the models whose column equals value.
func (b *Builder[T]) WhereEq(column string, value any) *Builder[T] {
	return b.with(b.q.WhereEq(column, value))
}

// WhereNe keeps the models whose column doesn't equal value.
func (b *Builder[T]) WhereNe(column string, value any) *Builder[T] {
	return b.with(b.q.WhereNe(column, value))
}

// WhereGt keeps the models whose column is greater than value.
func (b *Builder[T]) WhereGt(column string, value any) *Builder[T] {
	return b.with(b.q.WhereGt(column, value))
}

// WhereGe keeps the models whose column is at least value.
func (b *Builder[T]) WhereGe(column string, value any) *Builder[T] {
	return b.with(b.q.WhereGe(column, value))
}

// WhereLt keeps the models whose column is less than value.
func (b *Builder[T]) WhereLt(column string, value any) *Builder[T] {
	return b.with(b.q.WhereLt(column, value))
}

// WhereLe keeps the models whose column is at most value.
func (b *Builder[T]) WhereLe(column string, value any) *Builder[T] {
	return b.with(b.q.WhereLe(column, value))
}

// OrWhereEq is WhereEq joined with or.
func (b *Builder[T]) OrWhereEq(column string, value any) *Builder[T] {
	return b.with(b.q.OrWhereEq(column, value))
}

// OrWhereNe is WhereNe joined with or.
func (b *Builder[T]) OrWhereNe(column string, value any) *Builder[T] {
	return b.with(b.q.OrWhereNe(column, value))
}

// OrWhereGt is WhereGt joined with or.
func (b *Builder[T]) OrWhereGt(column string, value any) *Builder[T] {
	return b.with(b.q.OrWhereGt(column, value))
}

// OrWhereLt is WhereLt joined with or.
func (b *Builder[T]) OrWhereLt(column string, value any) *Builder[T] {
	return b.with(b.q.OrWhereLt(column, value))
}

// WhereGroup adds the group's clauses in parentheses.
func (b *Builder[T]) WhereGroup(group func(*Builder[T]) *Builder[T]) *Builder[T] {
	return b.with(b.q.WhereGroup(b.inner(group)))
}

// OrWhereGroup is WhereGroup joined with or.
func (b *Builder[T]) OrWhereGroup(group func(*Builder[T]) *Builder[T]) *Builder[T] {
	return b.with(b.q.OrWhereGroup(b.inner(group)))
}

// WhereNot keeps the models the group's clauses don't match.
func (b *Builder[T]) WhereNot(group func(*Builder[T]) *Builder[T]) *Builder[T] {
	return b.with(b.q.WhereNot(b.inner(group)))
}

// WhereIn keeps the models whose column equals one of values.
func (b *Builder[T]) WhereIn(column string, values any) *Builder[T] {
	return b.with(b.q.WhereIn(column, values))
}

// WhereNotIn keeps the models whose column equals none of values.
func (b *Builder[T]) WhereNotIn(column string, values any) *Builder[T] {
	return b.with(b.q.WhereNotIn(column, values))
}

// OrWhereIn is WhereIn joined with or.
func (b *Builder[T]) OrWhereIn(column string, values any) *Builder[T] {
	return b.with(b.q.OrWhereIn(column, values))
}

// WhereNull keeps the models whose column is null or missing.
func (b *Builder[T]) WhereNull(column string) *Builder[T] { return b.with(b.q.WhereNull(column)) }

// WhereNotNull keeps the models whose column holds a value.
func (b *Builder[T]) WhereNotNull(column string) *Builder[T] {
	return b.with(b.q.WhereNotNull(column))
}

// OrWhereNull is WhereNull joined with or.
func (b *Builder[T]) OrWhereNull(column string) *Builder[T] { return b.with(b.q.OrWhereNull(column)) }

// WhereExists keeps the models whose document holds column.
func (b *Builder[T]) WhereExists(column string) *Builder[T] {
	return b.with(b.q.WhereExists(column))
}

// WhereNotExists keeps the models whose document doesn't hold column.
func (b *Builder[T]) WhereNotExists(column string) *Builder[T] {
	return b.with(b.q.WhereNotExists(column))
}

// WhereBetween keeps the models whose column is from low to high.
func (b *Builder[T]) WhereBetween(column string, low, high any) *Builder[T] {
	return b.with(b.q.WhereBetween(column, low, high))
}

// WhereNotBetween keeps the models whose column is outside low and high.
func (b *Builder[T]) WhereNotBetween(column string, low, high any) *Builder[T] {
	return b.with(b.q.WhereNotBetween(column, low, high))
}

// WhereLike keeps the models whose column matches the SQL pattern.
func (b *Builder[T]) WhereLike(column, pattern string, caseSensitive bool) *Builder[T] {
	return b.with(b.q.WhereLike(column, pattern, caseSensitive))
}

// WhereNotLike keeps the models whose column doesn't match the pattern.
func (b *Builder[T]) WhereNotLike(column, pattern string, caseSensitive bool) *Builder[T] {
	return b.with(b.q.WhereNotLike(column, pattern, caseSensitive))
}

// WhereRegex keeps the models whose column matches the expression.
func (b *Builder[T]) WhereRegex(column, pattern, options string) *Builder[T] {
	return b.with(b.q.WhereRegex(column, pattern, options))
}

// WhereDate compares the day of column with value.
func (b *Builder[T]) WhereDate(column, operator string, value any) *Builder[T] {
	return b.with(b.q.WhereDate(column, operator, value))
}

// WhereYear compares the year of column with year.
func (b *Builder[T]) WhereYear(column, operator string, year int) *Builder[T] {
	return b.with(b.q.WhereYear(column, operator, year))
}

// WhereMonth compares the month of column with month.
func (b *Builder[T]) WhereMonth(column, operator string, month int) *Builder[T] {
	return b.with(b.q.WhereMonth(column, operator, month))
}

// WhereDay compares the day of the month of column with day.
func (b *Builder[T]) WhereDay(column, operator string, day int) *Builder[T] {
	return b.with(b.q.WhereDay(column, operator, day))
}

// WhereTime compares the time of day of column with value.
func (b *Builder[T]) WhereTime(column, operator, value string) *Builder[T] {
	return b.with(b.q.WhereTime(column, operator, value))
}

// WhereRaw adds a MongoDB query document.
func (b *Builder[T]) WhereRaw(filter bson.D) *Builder[T] { return b.with(b.q.WhereRaw(filter)) }

// Scope applies a reusable function of builders.
func (b *Builder[T]) Scope(scope func(*Builder[T]) *Builder[T]) *Builder[T] { return scope(b) }

// When applies fn when condition is true.
func (b *Builder[T]) When(condition bool, fn func(*Builder[T]) *Builder[T]) *Builder[T] {
	if !condition {
		return b
	}

	return fn(b)
}

// Select keeps only columns in the models it reads, with _id.
func (b *Builder[T]) Select(columns ...string) *Builder[T] { return b.with(b.q.Select(columns...)) }

// Project sets the find projection.
func (b *Builder[T]) Project(projection bson.D) *Builder[T] {
	return b.with(b.q.Project(projection))
}

// OrderBy sorts by column, ascending.
func (b *Builder[T]) OrderBy(column string) *Builder[T] { return b.with(b.q.OrderBy(column)) }

// OrderByDesc sorts by column, descending.
func (b *Builder[T]) OrderByDesc(column string) *Builder[T] { return b.with(b.q.OrderByDesc(column)) }

// Latest sorts newest first by column, or by created_at when empty.
func (b *Builder[T]) Latest(column string) *Builder[T] { return b.with(b.q.Latest(column)) }

// Oldest sorts oldest first by column, or by created_at when empty.
func (b *Builder[T]) Oldest(column string) *Builder[T] { return b.with(b.q.Oldest(column)) }

// Reorder removes every sort.
func (b *Builder[T]) Reorder() *Builder[T] { return b.with(b.q.Reorder()) }

// Limit keeps at most n models.
func (b *Builder[T]) Limit(n int) *Builder[T] { return b.with(b.q.Limit(n)) }

// Take is Limit.
func (b *Builder[T]) Take(n int) *Builder[T] { return b.Limit(n) }

// Offset skips the first n models.
func (b *Builder[T]) Offset(n int) *Builder[T] { return b.with(b.q.Offset(n)) }

// Skip is Offset.
func (b *Builder[T]) Skip(n int) *Builder[T] { return b.Offset(n) }

// ForPage limits the query to a page.
func (b *Builder[T]) ForPage(page, perPage int) *Builder[T] {
	return b.with(b.q.ForPage(page, perPage))
}

// Hint makes the server use an index.
func (b *Builder[T]) Hint(index any) *Builder[T] { return b.with(b.q.Hint(index)) }

// With loads the named relationships of every model the query returns.
func (b *Builder[T]) With(relations ...string) *Builder[T] {
	c := b.with(b.q)
	c.eager = append(c.eager, relations...)

	return c
}

// WithTrashed includes soft deleted models.
func (b *Builder[T]) WithTrashed() *Builder[T] {
	c := b.with(b.q)
	c.trashed = withTrashed

	return c
}

// OnlyTrashed keeps only soft deleted models.
func (b *Builder[T]) OnlyTrashed() *Builder[T] {
	c := b.with(b.q)
	c.trashed = onlyTrashed

	return c
}

// hydrate decodes raws into models, brings them up to their schema
// version, and loads the builder's relationships.
func (b *Builder[T]) hydrate(ctx context.Context, raws []bson.Raw) ([]T, error) {
	m, err := metaOf[T]()
	if err != nil {
		return nil, err
	}
	models := make([]T, len(raws))
	for i, raw := range raws {
		if err := codec.Decode(raw, &models[i]); err != nil {
			return nil, err
		}
		m.migrate(reflect.ValueOf(&models[i]).Elem())
	}
	if len(b.eager) > 0 && len(models) > 0 {
		if err := loadRelations(ctx, m, reflect.ValueOf(models), raws, b.eager); err != nil {
			return nil, err
		}
	}

	return models, nil
}

// Get returns the matching models.
func (b *Builder[T]) Get(ctx context.Context) ([]T, error) {
	if b.err != nil {
		return nil, b.err
	}
	raws, err := b.Base().Get[bson.Raw](ctx)
	if err != nil {
		return nil, err
	}

	return b.hydrate(ctx, raws)
}

// First returns the first matching model, or a *db.NotFoundError.
func (b *Builder[T]) First(ctx context.Context) (T, error) {
	var zero T
	found, err := b.Limit(1).Get(ctx)
	if err != nil {
		return zero, err
	}
	if len(found) == 0 {
		m, _ := metaOf[T]()
		return zero, &db.NotFoundError{Table: m.collection}
	}

	return found[0], nil
}

// Find returns the model whose ID is id.
func (b *Builder[T]) Find(ctx context.Context, id any) (T, error) {
	return b.WhereEq("_id", id).First(ctx)
}

// FindMany returns the models whose IDs are among ids, a slice.
func (b *Builder[T]) FindMany(ctx context.Context, ids any) ([]T, error) {
	return b.WhereIn("_id", ids).Get(ctx)
}

// Sole returns the only matching model.
func (b *Builder[T]) Sole(ctx context.Context) (T, error) {
	var zero T
	if b.err != nil {
		return zero, b.err
	}
	raw, err := b.Base().Sole[bson.Raw](ctx)
	if err != nil {
		return zero, err
	}
	found, err := b.hydrate(ctx, []bson.Raw{raw})
	if err != nil {
		return zero, err
	}

	return found[0], nil
}

// Count returns the number of matching models.
func (b *Builder[T]) Count(ctx context.Context) (int, error) {
	if b.err != nil {
		return 0, b.err
	}

	return b.Base().Count(ctx)
}

// Exists reports whether any model matches.
func (b *Builder[T]) Exists(ctx context.Context) (bool, error) {
	if b.err != nil {
		return false, b.err
	}

	return b.Base().Exists(ctx)
}

// Pluck returns column of each matching model.
func (b *Builder[T]) Pluck[V any](ctx context.Context, column string) ([]V, error) {
	if b.err != nil {
		return nil, b.err
	}

	return b.Base().Pluck[V](ctx, column)
}

// Value returns column of the first matching model.
func (b *Builder[T]) Value[V any](ctx context.Context, column string) (V, error) {
	if b.err != nil {
		var zero V
		return zero, b.err
	}

	return b.Base().Value[V](ctx, column)
}

// Sum returns the sum of column over the matching models.
func (b *Builder[T]) Sum[V any](ctx context.Context, column string) (V, error) {
	return b.Base().Sum[V](ctx, column)
}

// Avg returns the average of column over the matching models.
func (b *Builder[T]) Avg[V any](ctx context.Context, column string) (V, error) {
	return b.Base().Avg[V](ctx, column)
}

// Min returns the least value of column.
func (b *Builder[T]) Min[V any](ctx context.Context, column string) (V, error) {
	return b.Base().Min[V](ctx, column)
}

// Max returns the greatest value of column.
func (b *Builder[T]) Max[V any](ctx context.Context, column string) (V, error) {
	return b.Base().Max[V](ctx, column)
}

// Paginate returns a page of models and the total count.
func (b *Builder[T]) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	if b.err != nil {
		return nil, b.err
	}
	total, err := b.Base().Count(ctx)
	if err != nil {
		return nil, err
	}
	items := []T{}
	if offset := page.Offset(); offset < total {
		if items, err = b.Offset(offset).Limit(max(page.Size, 1)).Get(ctx); err != nil {
			return nil, err
		}
	}

	return pagination.New(items, total, page), nil
}

// SimplePaginate returns a page of models without counting them.
func (b *Builder[T]) SimplePaginate(ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	items, err := b.Offset(page.Offset()).Limit(max(page.Size, 1) + 1).Get(ctx)
	if err != nil {
		return nil, err
	}

	return pagination.NewSimple(items, page), nil
}

// ChunkByID returns the matching models in slices of size, in _id order.
func (b *Builder[T]) ChunkByID(ctx context.Context, size int) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		if b.err != nil {
			yield(nil, b.err)
			return
		}
		for raws, err := range b.Base().ChunkByID[bson.Raw](ctx, size) {
			if err != nil {
				yield(nil, err)
				return
			}
			models, err := b.hydrate(ctx, raws)
			if !yield(models, err) || err != nil {
				return
			}
		}
	}
}

// Cursor returns the matching models one at a time.
func (b *Builder[T]) Cursor(ctx context.Context) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for models, err := range b.ChunkByID(ctx, 1000) {
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, m := range models {
				if !yield(m, nil) {
					return
				}
			}
		}
	}
}

// Aggregate starts an aggregation pipeline on the matching models.
func (b *Builder[T]) Aggregate(stages ...bson.D) *mongodb.Aggregation {
	return b.Base().Aggregate(stages...)
}

// Search runs an Atlas Search query and returns the matching models.
func (b *Builder[T]) Search(ctx context.Context, operator bson.D, options ...mongodb.SearchOptions) ([]T, error) {
	if b.err != nil {
		return nil, b.err
	}
	raws, err := b.Base().Search[bson.Raw](ctx, operator, options...)
	if err != nil {
		return nil, err
	}

	return b.hydrate(ctx, raws)
}

// VectorSearch runs an Atlas Vector Search query and returns the matching
// models.
func (b *Builder[T]) VectorSearch(ctx context.Context, search mongodb.VectorSearch) ([]T, error) {
	if b.err != nil {
		return nil, b.err
	}
	raws, err := b.Base().VectorSearch[bson.Raw](ctx, search)
	if err != nil {
		return nil, err
	}

	return b.hydrate(ctx, raws)
}

// Update updates every matching model with values, setting updated_at,
// and returns how many changed. Keys that start with $ are operators.
func (b *Builder[T]) Update(ctx context.Context, values mongodb.Values) (int64, error) {
	m, err := metaOf[T]()
	if err != nil {
		return 0, err
	}

	return b.Base().Update(ctx, m.touch(ctx, values))
}

// touch returns values with updated_at set, when the model has the field.
func (m *meta) touch(ctx context.Context, values mongodb.Values) mongodb.Values {
	if m.updatedAt == nil {
		return values
	}
	if _, ok := values[m.updatedAt.Key]; ok {
		return values
	}
	out := make(mongodb.Values, len(values)+1)
	for k, v := range values {
		out[k] = v
	}
	out[m.updatedAt.Key] = stampTime(ctx)

	return out
}

// Increment adds by to column of every matching model.
func (b *Builder[T]) Increment[N mongodb.Number](ctx context.Context, column string, by N) (int64, error) {
	m, err := metaOf[T]()
	if err != nil {
		return 0, err
	}

	return b.Base().Increment(ctx, column, by, m.touch(ctx, mongodb.Values{}))
}

// Delete deletes every matching model, or soft deletes them when the
// model has a DeletedAt field.
func (b *Builder[T]) Delete(ctx context.Context) (int64, error) {
	m, err := metaOf[T]()
	if err != nil {
		return 0, err
	}
	if m.softDeletes() {
		return b.Base().Update(ctx, m.touch(ctx, mongodb.Values{m.deletedAt.Key: stampTime(ctx)}))
	}

	return b.Base().Delete(ctx)
}

// Decrement subtracts by from column of every matching model.
func (b *Builder[T]) Decrement[N mongodb.Number](ctx context.Context, column string, by N) (int64, error) {
	return b.Increment(ctx, column, -by)
}

// ForceDelete deletes every matching model, soft deleted or not.
func (b *Builder[T]) ForceDelete(ctx context.Context) (int64, error) {
	return b.WithTrashed().Base().Delete(ctx)
}

// Restore restores every matching soft deleted model.
func (b *Builder[T]) Restore(ctx context.Context) (int64, error) {
	m, err := metaOf[T]()
	if err != nil {
		return 0, err
	}
	if !m.softDeletes() {
		return 0, nil
	}

	return b.OnlyTrashed().Base().Update(ctx, m.touch(ctx, mongodb.Values{m.deletedAt.Key: nil}))
}
