package mongodb

import (
	"context"
	"errors"
	"reflect"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// SearchOptions are the options of an Atlas Search $search stage. Unset
// options are left out.
type SearchOptions struct {
	// Index is the search index, default unless set.
	Index              string
	Highlight          bson.D
	Concurrent         *bool
	Count              bson.D
	SearchAfter        string
	SearchBefore       string
	ScoreDetails       *bool
	Sort               bson.D
	ReturnStoredSource *bool
	Tracking           bson.D
}

// SearchStage returns the $search stage of operator, such as
// bson.D{{"text", bson.D{{"query", "coffee"}, {"path", "title"}}}}, with
// options.
func SearchStage(operator bson.D, options SearchOptions) bson.D {
	search := bson.D{}
	if options.Index != "" {
		search = append(search, bson.E{Key: "index", Value: options.Index})
	}
	search = append(search, operator...)
	add := func(key string, v any, set bool) {
		if set {
			search = append(search, bson.E{Key: key, Value: v})
		}
	}
	add("highlight", options.Highlight, options.Highlight != nil)
	add("concurrent", deref(options.Concurrent), options.Concurrent != nil)
	add("count", options.Count, options.Count != nil)
	add("searchAfter", options.SearchAfter, options.SearchAfter != "")
	add("searchBefore", options.SearchBefore, options.SearchBefore != "")
	add("scoreDetails", deref(options.ScoreDetails), options.ScoreDetails != nil)
	add("sort", options.Sort, options.Sort != nil)
	add("returnStoredSource", deref(options.ReturnStoredSource), options.ReturnStoredSource != nil)
	add("tracking", options.Tracking, options.Tracking != nil)

	return bson.D{{Key: "$search", Value: search}}
}

func deref(b *bool) bool {
	return b != nil && *b
}

// atlasPipeline returns the pipeline of an Atlas stage, which must come
// first, followed by the query's clauses, sort, skip, and limit.
func (q *Query) atlasPipeline(stage bson.D, extra ...bson.D) (bson.A, error) {
	filter, err := q.filter()
	if err != nil {
		return nil, err
	}
	pipeline := bson.A{stage}
	for _, e := range extra {
		pipeline = append(pipeline, e)
	}
	if len(filter) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: filter}})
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
	if projection := q.projectionDoc(); projection != nil {
		pipeline = append(pipeline, bson.D{{Key: "$project", Value: projection}})
	}

	return pipeline, nil
}

func (q *Query) runAtlas(ctx context.Context, pipeline bson.A) ([]bson.Raw, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return nil, err
	}

	return conn.backend.Aggregate(ctx, conn.namespace(q.collection), pipeline)
}

// Search runs an Atlas Search query, as Laravel MongoDB's search does, and
// decodes each match into T, most relevant first. The query's clauses
// filter the matches after the $search stage:
//
//	posts, err := mongodb.Table("posts").Search[Post](ctx, bson.D{
//		{"text", bson.D{{"query", "coffee"}, {"path", "title"}, {"fuzzy", bson.D{}}}},
//	})
func (q *Query) Search[T any](ctx context.Context, operator bson.D, options ...SearchOptions) ([]T, error) {
	var opts SearchOptions
	if len(options) > 0 {
		opts = options[0]
	}
	pipeline, err := q.atlasPipeline(SearchStage(operator, opts))
	if err != nil {
		return nil, err
	}
	raws, err := q.runAtlas(ctx, pipeline)
	if err != nil {
		return nil, err
	}

	return decodeAll[T](raws)
}

// VectorSearch is an Atlas Vector Search query.
type VectorSearch struct {
	// Index is the vector search index.
	Index string
	// Path is the field holding the embeddings.
	Path string
	// QueryVector is the embedding to compare with.
	QueryVector []float64
	// Limit is the number of matches, 10 unless set.
	Limit int
	// Exact runs an exact nearest neighbor search rather than an
	// approximate one.
	Exact bool
	// Filter keeps the documents it matches, on indexed filter fields.
	Filter bson.D
	// NumCandidates is how many candidates an approximate search
	// considers, 10 times Limit unless set.
	NumCandidates int
	// Query and Model ask Atlas to embed text itself, in place of
	// QueryVector.
	Query string
	Model string
}

// Stage returns the $vectorSearch stage.
func (v VectorSearch) Stage() bson.D {
	limit := v.Limit
	if limit <= 0 {
		limit = 10
	}
	stage := bson.D{
		{Key: "index", Value: v.Index},
		{Key: "limit", Value: int64(limit)},
		{Key: "path", Value: v.Path},
	}
	if v.Model != "" {
		stage = append(stage, bson.E{Key: "model", Value: v.Model})
	}
	stage = append(stage, bson.E{Key: "exact", Value: v.Exact})
	if v.Filter != nil {
		stage = append(stage, bson.E{Key: "filter", Value: v.Filter})
	}
	if !v.Exact {
		candidates := v.NumCandidates
		if candidates <= 0 {
			candidates = limit * 10
		}
		stage = append(stage, bson.E{Key: "numCandidates", Value: int64(candidates)})
	}
	if v.QueryVector != nil {
		stage = append(stage, bson.E{Key: "queryVector", Value: v.QueryVector})
	}
	if v.Query != "" {
		stage = append(stage, bson.E{Key: "query", Value: v.Query})
	}

	return bson.D{{Key: "$vectorSearch", Value: stage}}
}

// VectorSearch runs an Atlas Vector Search query, as Laravel MongoDB's
// vectorSearch does, adding each match's score as vectorSearchScore.
func (q *Query) VectorSearch[T any](ctx context.Context, search VectorSearch) ([]T, error) {
	if search.Index == "" || search.Path == "" {
		return nil, errors.New("mongodb: VectorSearch needs an Index and a Path")
	}
	if search.QueryVector == nil && search.Query == "" {
		return nil, errors.New("mongodb: VectorSearch needs a QueryVector, or a Query for Atlas to embed")
	}
	pipeline, err := q.atlasPipeline(search.Stage(), bson.D{{Key: "$addFields", Value: bson.D{
		{Key: "vectorSearchScore", Value: bson.D{{Key: "$meta", Value: "vectorSearchScore"}}},
	}}})
	if err != nil {
		return nil, err
	}
	raws, err := q.runAtlas(ctx, pipeline)
	if err != nil {
		return nil, err
	}

	return decodeAll[T](raws)
}

// AutocompleteOptions are the options of [Query.Autocomplete].
type AutocompleteOptions struct {
	// Index is the search index, default unless set.
	Index string
	// Fuzzy matches terms within MaxEdits edits, 2 unless set.
	Fuzzy    bool
	MaxEdits int
	// TokenOrder is any or sequential, any unless set.
	TokenOrder string
}

// Autocomplete returns the values of path that start with query, from an
// Atlas Search autocomplete index, as Laravel MongoDB's autocomplete does.
func (q *Query) Autocomplete(ctx context.Context, path, query string, options ...AutocompleteOptions) ([]string, error) {
	var opts AutocompleteOptions
	if len(options) > 0 {
		opts = options[0]
	}
	if opts.TokenOrder == "" {
		opts.TokenOrder = "any"
	}
	autocomplete := bson.D{
		{Key: "path", Value: path},
		{Key: "query", Value: query},
		{Key: "tokenOrder", Value: opts.TokenOrder},
	}
	if opts.Fuzzy {
		edits := opts.MaxEdits
		if edits <= 0 {
			edits = 2
		}
		autocomplete = append(autocomplete, bson.E{Key: "fuzzy", Value: bson.D{{Key: "maxEdits", Value: int32(edits)}}})
	}
	pipeline, err := q.atlasPipeline(SearchStage(bson.D{{Key: "autocomplete", Value: autocomplete}}, SearchOptions{Index: opts.Index}))
	if err != nil {
		return nil, err
	}
	raws, err := q.runAtlas(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(raws))
	key := codec.Key(path)
	for _, raw := range raws {
		v, err := raw.LookupErr(key)
		if err != nil {
			continue
		}
		var s string
		if err := codec.DecodeValue(v, reflect.ValueOf(&s).Elem()); err == nil {
			out = append(out, s)
		}
	}

	return out, nil
}
