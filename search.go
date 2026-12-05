package mongodb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/search"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// SearchIndexName is the Atlas Search index the search engine creates and
// queries on each collection, as Laravel MongoDB's Scout engine names it.
const SearchIndexName = "scout"

// VectorIndexName is the Atlas Vector Search index the engine creates for
// models that Laravel embeds.
const VectorIndexName = "scout_vector"

// searchWait is how long SyncIndex waits for Atlas to build an index.
const searchWait = 5 * time.Minute

// SearchEngine is the mongodb search engine, after Laravel MongoDB's Scout
// engine: each index is a collection of the search connection's database
// holding each model's searchable fields under _id, its key, searched with
// Atlas Search. Searches without terms filter with a plain query, so they
// run on any MongoDB. A SearchEngine is safe for concurrent use.
type SearchEngine struct {
	m   *Mongo
	cfg SearchConfig
	// poll is how often SyncIndex checks whether an index is ready.
	poll time.Duration
}

// SearchEngine returns the package's search engine, which
// SEARCH_ENGINE=mongodb selects.
func (m *Mongo) SearchEngine() *SearchEngine {
	return &SearchEngine{m: m, cfg: m.Config().Search, poll: time.Second}
}

func (e *SearchEngine) collection(name string) (*Query, error) {
	conn, err := e.m.Connection(e.cfg.Connection)
	if err != nil {
		return nil, err
	}

	return conn.Table(name), nil
}

// documentValue returns a document's value as the index stores it.
func documentValue(v any) any {
	switch t := v.(type) {
	case db.Vector:
		if t == nil {
			return nil
		}
		out := make(bson.A, len(t))
		for i, f := range t {
			out[i] = float64(f)
		}
		return out
	case time.Time:
		return dateTime(t)
	}

	return v
}

// Upsert stores each document under its key, deleting a document without
// values, as the Scout engine's bulk write does.
func (e *SearchEngine) Upsert(ctx context.Context, index *search.Index, documents []search.Document) error {
	q, err := e.collection(index.Name)
	if err != nil {
		return err
	}
	ns := q.conn.namespace(q.collection)
	for _, doc := range documents {
		filter := bson.D{{Key: "_id", Value: doc.Key}}
		if len(doc.Values) == 0 {
			if _, err := q.conn.backend.Delete(ctx, ns, filter, false); err != nil {
				return err
			}
			continue
		}
		set := bson.D{}
		for _, column := range slices.Sorted(maps.Keys(doc.Values)) {
			if column == "_id" {
				continue
			}
			set = append(set, bson.E{Key: column, Value: documentValue(doc.Values[column])})
		}
		if _, err := q.conn.backend.Update(ctx, ns, filter, bson.D{{Key: "$set", Value: set}}, false, true); err != nil {
			return err
		}
	}

	return nil
}

// Delete deletes the documents with keys.
func (e *SearchEngine) Delete(ctx context.Context, index *search.Index, keys []any) error {
	if len(keys) == 0 {
		return nil
	}
	q, err := e.collection(index.Name)
	if err != nil {
		return err
	}
	_, err = q.conn.backend.Delete(ctx, q.conn.namespace(q.collection), bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: keys}}}}, true)

	return err
}

// column returns the document field a filter or order names: _id for the
// model's key.
func column(index *search.Index, name string) string {
	if name == index.Key.Column {
		return "_id"
	}

	return name
}

// matchFilters returns the MQL filter of the search's filters.
func matchFilters(index *search.Index, filters []search.Filter) bson.D {
	ops := map[search.Op]string{
		search.Equal: "$eq", search.NotEqual: "$ne", search.Less: "$lt", search.LessOrEqual: "$lte",
		search.Greater: "$gt", search.GreaterOrEqual: "$gte",
	}
	match := bson.D{}
	for _, f := range filters {
		key := column(index, f.Column)
		switch f.Op {
		case search.In:
			match = append(match, bson.E{Key: key, Value: bson.D{{Key: "$in", Value: bson.A(f.Values)}}})
		case search.NotIn:
			match = append(match, bson.E{Key: key, Value: bson.D{{Key: "$nin", Value: bson.A(f.Values)}}})
		default:
			match = append(match, bson.E{Key: key, Value: bson.D{{Key: ops[f.Op], Value: documentValue(f.Value)}}})
		}
	}
	if len(match) == 0 {
		return match
	}
	all := make(bson.A, len(match))
	for i, e := range match {
		all[i] = bson.D{e}
	}

	return bson.D{{Key: "$and", Value: all}}
}

// compound returns the Atlas Search compound operator of a text search:
// fuzzy text matches boosted five times and wildcard prefix matches
// should match, as the Scout engine writes them, and the filters filter
// without scoring.
func compound(index *search.Index, request search.Request) bson.D {
	var path any = bson.D{{Key: "wildcard", Value: "*"}}
	if text := index.Text(); len(text) > 0 {
		paths := bson.A{}
		for _, f := range text {
			paths = append(paths, f.Column)
		}
		path = paths
	}
	c := bson.D{}
	if request.Terms != "" {
		c = append(c,
			bson.E{Key: "should", Value: bson.A{
				bson.D{{Key: "text", Value: bson.D{
					{Key: "query", Value: request.Terms},
					{Key: "path", Value: path},
					{Key: "fuzzy", Value: bson.D{{Key: "maxEdits", Value: int32(2)}}},
					{Key: "score", Value: bson.D{{Key: "boost", Value: bson.D{{Key: "value", Value: int32(5)}}}}},
				}}},
				bson.D{{Key: "wildcard", Value: bson.D{
					{Key: "query", Value: request.Terms + "*"},
					{Key: "path", Value: path},
					{Key: "allowAnalyzedField", Value: true},
				}}},
			}},
			bson.E{Key: "minimumShouldMatch", Value: int32(1)},
		)
	}
	var filter, mustNot bson.A
	ranges := map[search.Op]string{search.Less: "lt", search.LessOrEqual: "lte", search.Greater: "gt", search.GreaterOrEqual: "gte"}
	for _, f := range request.Filters {
		key := column(index, f.Column)
		switch f.Op {
		case search.Equal:
			filter = append(filter, bson.D{{Key: "equals", Value: bson.D{{Key: "path", Value: key}, {Key: "value", Value: documentValue(f.Value)}}}})
		case search.NotEqual:
			mustNot = append(mustNot, bson.D{{Key: "equals", Value: bson.D{{Key: "path", Value: key}, {Key: "value", Value: documentValue(f.Value)}}}})
		case search.In:
			filter = append(filter, bson.D{{Key: "in", Value: bson.D{{Key: "path", Value: key}, {Key: "value", Value: bson.A(f.Values)}}}})
		case search.NotIn:
			mustNot = append(mustNot, bson.D{{Key: "in", Value: bson.D{{Key: "path", Value: key}, {Key: "value", Value: bson.A(f.Values)}}}})
		default:
			filter = append(filter, bson.D{{Key: "range", Value: bson.D{{Key: "path", Value: key}, {Key: ranges[f.Op], Value: documentValue(f.Value)}}}})
		}
	}
	if filter != nil {
		c = append(c, bson.E{Key: "filter", Value: filter})
	}
	if mustNot != nil {
		c = append(c, bson.E{Key: "mustNot", Value: mustNot})
	}

	return c
}

func orders(index *search.Index, request search.Request) bson.D {
	sort := bson.D{}
	for _, o := range request.Orders {
		dir := int32(1)
		if o.Desc {
			dir = -1
		}
		sort = append(sort, bson.E{Key: column(index, o.Column), Value: dir})
	}

	return sort
}

func paging(pipeline bson.A, request search.Request) bson.A {
	if request.Offset > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$skip", Value: int64(request.Offset)}})
	}
	if request.Limit > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$limit", Value: int64(request.Limit)}})
	}

	return pipeline
}

// SearchPipeline returns the aggregation pipeline that Search runs for
// request: a $search stage for terms, a $vectorSearch stage for a semantic
// search, or a $match for a search that only filters.
func (e *SearchEngine) SearchPipeline(index *search.Index, request search.Request) (bson.A, error) {
	switch request.Mode {
	case search.HybridSearch:
		return nil, errors.New("mongodb: the search engine runs text and semantic searches, not hybrid ones")
	case search.SemanticSearch:
		if request.Vector == nil {
			return nil, errors.New("mongodb: a semantic search needs the terms' embedding: give the model an embedder, as Laravel's search guide says")
		}
		limit := request.Offset + max(request.Limit, 1)
		stage := bson.D{
			{Key: "index", Value: VectorIndexName},
			{Key: "path", Value: search.EmbeddingColumn},
			{Key: "queryVector", Value: documentValue(request.Vector)},
			{Key: "numCandidates", Value: int64(max(limit*10, 100))},
			{Key: "limit", Value: int64(limit)},
		}
		if filter := matchFilters(index, request.Filters); len(filter) > 0 {
			stage = append(stage, bson.E{Key: "filter", Value: filter})
		}
		pipeline := bson.A{
			bson.D{{Key: "$vectorSearch", Value: stage}},
			bson.D{{Key: "$addFields", Value: bson.D{{Key: "__score", Value: bson.D{{Key: "$meta", Value: "vectorSearchScore"}}}}}},
		}
		if request.MinSimilarity != nil {
			// Atlas scores cosine similarity as (1 + cosine) / 2.
			pipeline = append(pipeline, bson.D{{Key: "$match", Value: bson.D{{Key: "__score", Value: bson.D{{Key: "$gte", Value: (1 + *request.MinSimilarity) / 2}}}}}})
		}
		return paging(pipeline, request), nil
	}
	if request.Terms == "" {
		pipeline := bson.A{bson.D{{Key: "$match", Value: matchFilters(index, request.Filters)}}}
		if sort := orders(index, request); len(sort) > 0 {
			pipeline = append(pipeline, bson.D{{Key: "$sort", Value: sort}})
		}
		return paging(pipeline, request), nil
	}
	stage := bson.D{
		{Key: "index", Value: SearchIndexName},
		{Key: "compound", Value: compound(index, request)},
	}
	if request.Count {
		stage = append(stage, bson.E{Key: "count", Value: bson.D{{Key: "type", Value: "total"}}})
	}
	if sort := orders(index, request); len(sort) > 0 {
		stage = append(stage, bson.E{Key: "sort", Value: sort})
	}
	for _, key := range slices.Sorted(maps.Keys(request.Options)) {
		stage = setKey(stage, key, request.Options[key])
	}
	pipeline := bson.A{bson.D{{Key: "$search", Value: stage}}}
	if request.Count {
		pipeline = append(pipeline, bson.D{{Key: "$addFields", Value: bson.D{{Key: "__count", Value: "$$SEARCH_META.count.total"}}}})
	}

	return paging(pipeline, request), nil
}

func setKey(d bson.D, key string, value any) bson.D {
	for i, e := range d {
		if e.Key == key {
			d[i].Value = value
			return d
		}
	}

	return append(d, bson.E{Key: key, Value: value})
}

// Search returns the keys of the documents that match request.
func (e *SearchEngine) Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error) {
	q, err := e.collection(index.Name)
	if err != nil {
		return search.Hits{}, err
	}
	pipeline, err := e.SearchPipeline(index, request)
	if err != nil {
		return search.Hits{}, err
	}
	docs, err := q.conn.backend.Aggregate(ctx, q.conn.namespace(q.collection), pipeline)
	if err != nil {
		return search.Hits{}, err
	}
	hits := search.Hits{Keys: make([]string, 0, len(docs)), Raw: map[string]any{}}
	results := make([]bson.M, 0, len(docs))
	for _, doc := range docs {
		var id any
		raw := doc.Lookup("_id")
		if err := bson.UnmarshalValue(raw.Type, raw.Value, &id); err != nil {
			return search.Hits{}, err
		}
		hits.Keys = append(hits.Keys, keyText(id))
		var m bson.M
		if err := bson.Unmarshal(doc, &m); err != nil {
			return search.Hits{}, err
		}
		results = append(results, m)
	}
	hits.Raw["results"] = results
	if request.Count {
		hits.Total = len(docs) + request.Offset
		if request.Terms == "" && request.Mode == search.TextSearch {
			counted := q.WhereRaw(matchFilters(index, request.Filters))
			n, err := counted.Count(ctx)
			if err != nil {
				return search.Hits{}, err
			}
			hits.Total = n
		} else if len(docs) > 0 {
			if total, ok := docs[0].Lookup("__count").AsInt64OK(); ok {
				hits.Total = int(total)
			}
		}
	}

	return hits, nil
}

func keyText(id any) string {
	switch k := id.(type) {
	case bson.ObjectID:
		return k.Hex()
	case string:
		return k
	}

	return fmt.Sprint(id)
}

// Flush deletes every document of the index.
func (e *SearchEngine) Flush(ctx context.Context, index *search.Index) error {
	q, err := e.collection(index.Name)
	if err != nil {
		return err
	}

	return q.Truncate(ctx)
}

// searchType returns the Atlas Search field mapping of a tagged field.
func searchType(f search.Field) any {
	switch f.Kind {
	case search.Int, search.Float:
		return bson.D{{Key: "type", Value: "number"}}
	case search.Bool:
		return bson.D{{Key: "type", Value: "boolean"}}
	}
	types := bson.A{}
	if f.Match != search.NoMatch {
		types = append(types, bson.D{{Key: "type", Value: "string"}})
	}
	if f.Match == search.Prefix {
		types = append(types, bson.D{{Key: "type", Value: "autocomplete"}})
	}
	if f.Filter || f.Sort || f.Match == search.NoMatch {
		types = append(types, bson.D{{Key: "type", Value: "token"}})
	}
	if len(types) == 1 {
		return types[0]
	}

	return types
}

// IndexDefinition returns the Atlas Search index definition of index: the
// one Config.Search.IndexDefinitions holds for its name, or mappings of its
// tagged fields.
func (e *SearchEngine) IndexDefinition(index *search.Index) (bson.D, error) {
	if definition, ok := e.cfg.IndexDefinitions[index.Name]; ok {
		for _, el := range definition {
			if el.Key == "mappings" {
				return definition, nil
			}
		}
		return nil, fmt.Errorf("mongodb: the search index definition of %s needs a mappings key; see https://www.mongodb.com/docs/manual/reference/command/createSearchIndexes/#search-index-definition-syntax", index.Name)
	}
	fields := bson.D{}
	for _, f := range index.Fields {
		if f.Column == index.Key.Column {
			continue
		}
		fields = append(fields, bson.E{Key: f.Column, Value: searchType(f)})
	}
	if len(fields) == 0 {
		return bson.D{{Key: "mappings", Value: bson.D{{Key: "dynamic", Value: true}}}}, nil
	}

	return bson.D{{Key: "mappings", Value: bson.D{{Key: "dynamic", Value: false}, {Key: "fields", Value: fields}}}}, nil
}

// SyncIndex creates the index's collection and its Atlas Search index, or
// updates the index's definition, then waits up to five minutes for Atlas
// to build it, as the Scout engine's createIndex does. A model that
// Laravel embeds gets a Vector Search index of its embeddings too.
func (e *SearchEngine) SyncIndex(ctx context.Context, index *search.Index) error {
	q, err := e.collection(index.Name)
	if err != nil {
		return err
	}
	be, ns := q.conn.backend, q.conn.namespace(q.collection)
	if err := be.CreateCollection(ctx, ns, nil); err != nil && backend.Code(err) != 48 {
		return err
	}
	definition, err := e.IndexDefinition(index)
	if err != nil {
		return err
	}
	if err := upsertSearchIndex(ctx, be, ns, SearchIndexName, "search", definition); err != nil {
		return err
	}
	names := []string{SearchIndexName}
	if index.Dimensions > 0 {
		fields := bson.A{bson.D{
			{Key: "type", Value: "vector"},
			{Key: "path", Value: search.EmbeddingColumn},
			{Key: "numDimensions", Value: int32(index.Dimensions)},
			{Key: "similarity", Value: "cosine"},
		}}
		for _, f := range index.Fields {
			if f.Filter {
				fields = append(fields, bson.D{{Key: "type", Value: "filter"}, {Key: "path", Value: column(index, f.Column)}})
			}
		}
		if err := upsertSearchIndex(ctx, be, ns, VectorIndexName, "vectorSearch", bson.D{{Key: "fields", Value: fields}}); err != nil {
			return err
		}
		names = append(names, VectorIndexName)
	}

	return e.wait(ctx, be, ns, names)
}

func upsertSearchIndex(ctx context.Context, be backend.Backend, ns backend.Namespace, name, kind string, definition bson.D) error {
	existing, err := be.ListSearchIndexes(ctx, ns)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(existing, func(ix backend.SearchIndexInfo) bool { return ix.Name == name }) {
		return be.UpdateSearchIndex(ctx, ns, name, definition)
	}

	return be.CreateSearchIndex(ctx, ns, name, kind, definition)
}

func (e *SearchEngine) wait(ctx context.Context, be backend.Backend, ns backend.Namespace, names []string) error {
	ctx, cancel := context.WithTimeout(ctx, searchWait)
	defer cancel()
	for {
		indexes, err := be.ListSearchIndexes(ctx, ns)
		if err != nil {
			return err
		}
		ready := 0
		for _, ix := range indexes {
			if slices.Contains(names, ix.Name) && ix.Status == "READY" {
				ready++
			}
		}
		if ready == len(names) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("mongodb: the Atlas Search index of %s wasn't ready within %s: %w", ns.Collection, searchWait, ctx.Err())
		case <-time.After(e.poll):
		}
	}
}

// DeleteIndex drops the index's collection, with its search indexes.
func (e *SearchEngine) DeleteIndex(ctx context.Context, name string) (bool, error) {
	q, err := e.collection(name)
	if err != nil {
		return false, err
	}
	be, ns := q.conn.backend, q.conn.namespace(q.collection)
	infos, err := be.ListCollections(ctx, ns.Database)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(infos, func(info backend.CollectionInfo) bool { return info.Name == name }) {
		return false, nil
	}

	return true, be.DropCollection(ctx, ns)
}

var _ search.Engine = (*SearchEngine)(nil)
