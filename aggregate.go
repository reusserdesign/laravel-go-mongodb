package mongodb

import (
	"context"

	"go.laravel.com/db"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Aggregation builds an aggregation pipeline on a query's collection, as
// Laravel MongoDB's aggregation builder does. The query's clauses become a
// leading $match stage.
type Aggregation struct {
	query  *Query
	stages bson.A
}

// Aggregate starts an aggregation pipeline with stages:
//
//	totals, err := mongodb.Table("orders").WhereEq("status", "paid").
//		Aggregate().
//		Group(bson.D{{"_id", "$customer_id"}, {"total", bson.D{{"$sum", "$amount"}}}}).
//		Sort(bson.D{{"total", -1}}).
//		Get[bson.M](ctx)
func (q *Query) Aggregate(stages ...bson.D) *Aggregation {
	a := &Aggregation{query: q}
	for _, s := range stages {
		a.stages = append(a.stages, s)
	}

	return a
}

func (a *Aggregation) with(stage bson.D) *Aggregation {
	stages := append(append(bson.A(nil), a.stages...), stage)

	return &Aggregation{query: a.query, stages: stages}
}

// Stage adds a stage, such as bson.D{{"$bucket", ...}}.
func (a *Aggregation) Stage(stage bson.D) *Aggregation { return a.with(stage) }

// Match adds a $match stage.
func (a *Aggregation) Match(filter bson.D) *Aggregation {
	return a.with(bson.D{{Key: "$match", Value: filter}})
}

// Project adds a $project stage.
func (a *Aggregation) Project(projection bson.D) *Aggregation {
	return a.with(bson.D{{Key: "$project", Value: projection}})
}

// Group adds a $group stage; group holds its _id and accumulators.
func (a *Aggregation) Group(group bson.D) *Aggregation {
	return a.with(bson.D{{Key: "$group", Value: group}})
}

// Sort adds a $sort stage.
func (a *Aggregation) Sort(sort bson.D) *Aggregation {
	return a.with(bson.D{{Key: "$sort", Value: sort}})
}

// Limit adds a $limit stage.
func (a *Aggregation) Limit(n int) *Aggregation {
	return a.with(bson.D{{Key: "$limit", Value: int64(n)}})
}

// Skip adds a $skip stage.
func (a *Aggregation) Skip(n int) *Aggregation {
	return a.with(bson.D{{Key: "$skip", Value: int64(n)}})
}

// Unwind adds an $unwind stage for the array at path, such as $tags.
func (a *Aggregation) Unwind(path string) *Aggregation {
	return a.with(bson.D{{Key: "$unwind", Value: path}})
}

// Lookup adds a $lookup stage joining the documents of from whose
// foreignField equals localField, into the array as.
func (a *Aggregation) Lookup(from, localField, foreignField, as string) *Aggregation {
	return a.with(bson.D{{Key: "$lookup", Value: bson.D{
		{Key: "from", Value: from},
		{Key: "localField", Value: localField},
		{Key: "foreignField", Value: foreignField},
		{Key: "as", Value: as},
	}}})
}

// AddFields adds an $addFields stage.
func (a *Aggregation) AddFields(fields bson.D) *Aggregation {
	return a.with(bson.D{{Key: "$addFields", Value: fields}})
}

// Count adds a $count stage writing the number of documents into field.
func (a *Aggregation) Count(field string) *Aggregation {
	return a.with(bson.D{{Key: "$count", Value: field}})
}

// Pipeline returns the stages, after the $match of the query's clauses.
func (a *Aggregation) Pipeline() (bson.A, error) {
	filter, err := a.query.filter()
	if err != nil {
		return nil, err
	}
	pipeline := bson.A{}
	if len(filter) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: filter}})
	}

	return append(pipeline, a.stages...), nil
}

func (a *Aggregation) raw(ctx context.Context) ([]bson.Raw, error) {
	conn, err := a.query.connection(ctx)
	if err != nil {
		return nil, err
	}
	pipeline, err := a.Pipeline()
	if err != nil {
		return nil, err
	}

	return conn.backend.Aggregate(ctx, conn.namespace(a.query.collection), pipeline)
}

// Get runs the pipeline and decodes each document into T.
func (a *Aggregation) Get[T any](ctx context.Context) ([]T, error) {
	raws, err := a.raw(ctx)
	if err != nil {
		return nil, err
	}

	return decodeAll[T](raws)
}

// First returns the first document of the pipeline, or a *db.NotFoundError.
func (a *Aggregation) First[T any](ctx context.Context) (T, error) {
	var zero T
	found, err := a.with(bson.D{{Key: "$limit", Value: int64(1)}}).Get[T](ctx)
	if err != nil {
		return zero, err
	}
	if len(found) == 0 {
		return zero, &db.NotFoundError{Table: a.query.collection}
	}

	return found[0], nil
}
