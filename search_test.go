package mongodb_test

import (
	"errors"
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/search"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
	"github.com/reusserdesign/laravel-go-mongodb/schema"
)

func postsIndex() *search.Index {
	return &search.Index{
		Name: "posts",
		Key:  search.Field{Column: "id", Kind: search.Int},
		Fields: []search.Field{
			{Column: "title", Kind: search.String, Match: search.FullText, Weight: 1},
			{Column: "slug", Kind: search.String, Match: search.Prefix, Weight: 1},
			{Column: "status", Kind: search.String, Filter: true},
			{Column: "votes", Kind: search.Int, Filter: true, Sort: true},
			{Column: "published", Kind: search.Bool, Filter: true},
		},
	}
}

func TestSearchPipelineForTerms(t *testing.T) {
	engine := mongodb.New().SearchEngine()
	pipeline, err := engine.SearchPipeline(postsIndex(), search.Request{
		Terms: "coffee",
		Filters: []search.Filter{
			{Column: "status", Op: search.Equal, Value: "live"},
			{Column: "votes", Op: search.GreaterOrEqual, Value: int64(3)},
			{Column: "id", Op: search.NotIn, Values: []any{int64(9)}},
			{Column: "status", Op: search.NotEqual, Value: "spam"},
			{Column: "votes", Op: search.In, Values: []any{int64(3), int64(4)}},
		},
		Orders:  []search.Order{{Column: "votes", Desc: true}},
		Offset:  10,
		Limit:   5,
		Count:   true,
		Options: map[string]any{"highlight": bson.D{{Key: "path", Value: "title"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"$search":{"index":"scout","compound":{"should":[{"text":{"query":"coffee","path":["title","slug"],"fuzzy":{"maxEdits":2},"score":{"boost":{"value":5}}}},{"wildcard":{"query":"coffee*","path":["title","slug"],"allowAnalyzedField":true}}],"minimumShouldMatch":1,"filter":[{"equals":{"path":"status","value":"live"}},{"range":{"path":"votes","gte":3}},{"in":{"path":"votes","value":[3,4]}}],"mustNot":[{"in":{"path":"_id","value":[9]}},{"equals":{"path":"status","value":"spam"}}]},"count":{"type":"total"},"sort":{"votes":-1},"highlight":{"path":"title"}}},{"$addFields":{"__count":"$$SEARCH_META.count.total"}},{"$skip":10},{"$limit":5}]`
	if got := extJSON(t, pipeline); got != want {
		t.Errorf("pipeline\n got %s\nwant %s", got, want)
	}

	noText := &search.Index{Name: "x", Key: search.Field{Column: "id"}}
	pipeline, _ = engine.SearchPipeline(noText, search.Request{Terms: "a", Limit: 1})
	if got := extJSON(t, pipeline); got != `[{"$search":{"index":"scout","compound":{"should":[{"text":{"query":"a","path":{"wildcard":"*"},"fuzzy":{"maxEdits":2},"score":{"boost":{"value":5}}}},{"wildcard":{"query":"a*","path":{"wildcard":"*"},"allowAnalyzedField":true}}],"minimumShouldMatch":1}}},{"$limit":1}]` {
		t.Errorf("wildcard path pipeline %s", got)
	}
}

func TestSearchPipelineForSemanticSearch(t *testing.T) {
	engine := mongodb.New().SearchEngine()
	least := 0.5
	pipeline, err := engine.SearchPipeline(postsIndex(), search.Request{
		Terms:         "hot drinks",
		Mode:          search.SemanticSearch,
		Vector:        db.Vector{0.5, 1},
		MinSimilarity: &least,
		Filters:       []search.Filter{{Column: "published", Op: search.Equal, Value: true}},
		Limit:         3,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"$vectorSearch":{"index":"scout_vector","path":"embedding","queryVector":[0.5,1.0],"numCandidates":100,"limit":3,"filter":{"$and":[{"published":{"$eq":true}}]}}},{"$addFields":{"__score":{"$meta":"vectorSearchScore"}}},{"$match":{"__score":{"$gte":0.75}}},{"$limit":3}]`
	if got := extJSON(t, pipeline); got != want {
		t.Errorf("pipeline\n got %s\nwant %s", got, want)
	}
	if _, err := engine.SearchPipeline(postsIndex(), search.Request{Terms: "x", Mode: search.SemanticSearch}); err == nil {
		t.Error("a semantic search without a vector compiled")
	}
	if _, err := engine.SearchPipeline(postsIndex(), search.Request{Terms: "x", Mode: search.HybridSearch}); err == nil {
		t.Error("a hybrid search compiled")
	}
}

func TestSearchEngineStoresAndFilters(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	engine := mongodb.From(ctx).SearchEngine()
	index := postsIndex()

	err := engine.Upsert(ctx, index, []search.Document{
		{Key: int64(1), Values: map[string]any{"id": int64(1), "title": "Coffee", "status": "live", "votes": int64(5), "published": true}},
		{Key: int64(2), Values: map[string]any{"id": int64(2), "title": "Tea", "status": "live", "votes": int64(2), "published": true}},
		{Key: int64(3), Values: map[string]any{"id": int64(3), "title": "Cocoa", "status": "draft", "votes": int64(9), "published": false}},
		{Key: int64(4), Values: map[string]any{"id": int64(4), "embedding": db.Vector{1, 0}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Upsert(ctx, index, []search.Document{{Key: int64(4)}}); err != nil {
		t.Fatal(err)
	}
	stored, err := mongodb.Table("posts").Find[bson.M](ctx, int64(1))
	if err != nil || stored["title"] != "Coffee" || stored["id"] != int64(1) {
		t.Errorf("stored %v, %v", stored, err)
	}

	hits, err := engine.Search(ctx, index, search.Request{
		Filters: []search.Filter{{Column: "status", Op: search.Equal, Value: "live"}},
		Orders:  []search.Order{{Column: "votes", Desc: true}},
		Limit:   10,
		Count:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hits.Keys, []string{"1", "2"}) || hits.Total != 2 {
		t.Errorf("hits %v total %d", hits.Keys, hits.Total)
	}
	if results, ok := hits.Raw["results"].([]bson.M); !ok || len(results) != 2 {
		t.Errorf("raw %v", hits.Raw)
	}
	page, err := engine.Search(ctx, index, search.Request{Orders: []search.Order{{Column: "id"}}, Offset: 1, Limit: 1, Count: true})
	if err != nil || !slices.Equal(page.Keys, []string{"2"}) || page.Total != 3 {
		t.Errorf("page %v %d %v", page.Keys, page.Total, err)
	}

	if err := engine.Delete(ctx, index, []any{int64(3)}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Delete(ctx, index, nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("posts").Count(ctx); n != 2 {
		t.Errorf("%d documents after delete", n)
	}
	if err := engine.Flush(ctx, index); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("posts").Count(ctx); n != 0 {
		t.Errorf("%d documents after flush", n)
	}
	existed, err := engine.DeleteIndex(ctx, "posts")
	if err != nil || !existed {
		t.Errorf("delete index %v %v", existed, err)
	}
	if existed, _ := engine.DeleteIndex(ctx, "posts"); existed {
		t.Error("a missing index existed")
	}
}

func TestSearchEngineIndexes(t *testing.T) {
	if mongodbtest.URI() != "" {
		t.Skip("search indexes need Atlas")
	}
	client := newApp(t, func(cfg *mongodb.Config) {
		cfg.Search.IndexDefinitions = map[string]bson.D{
			"custom": {{Key: "mappings", Value: bson.D{{Key: "dynamic", Value: true}}}},
			"broken": {{Key: "analyzer", Value: "lucene.english"}},
		}
	})
	ctx := client.Context()
	engine := mongodb.From(ctx).SearchEngine()
	index := postsIndex()
	index.Dimensions = 2
	if err := engine.SyncIndex(ctx, index); err != nil {
		t.Fatal(err)
	}
	if err := engine.SyncIndex(ctx, index); err != nil {
		t.Fatalf("syncing again: %v", err)
	}
	indexes, err := schema.SearchIndexes(ctx, "posts")
	if err != nil || len(indexes) != 2 {
		t.Fatalf("indexes %v, %v", indexes, err)
	}
	definition, err := engine.IndexDefinition(index)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"mappings":{"dynamic":false,"fields":{"title":{"type":"string"},"slug":[{"type":"string"},{"type":"autocomplete"}],"status":{"type":"token"},"votes":{"type":"number"},"published":{"type":"boolean"}}}}`
	if got := extJSON(t, definition); got != want {
		t.Errorf("definition\n got %s\nwant %s", got, want)
	}
	if def, _ := engine.IndexDefinition(&search.Index{Name: "custom"}); extJSON(t, def) != `{"mappings":{"dynamic":true}}` {
		t.Errorf("custom definition %s", extJSON(t, def))
	}
	if _, err := engine.IndexDefinition(&search.Index{Name: "broken"}); err == nil {
		t.Error("a definition without mappings was accepted")
	}
	if def, _ := engine.IndexDefinition(&search.Index{Name: "bare", Key: search.Field{Column: "id"}}); extJSON(t, def) != `{"mappings":{"dynamic":true}}` {
		t.Errorf("bare definition %s", extJSON(t, def))
	}
	_, err = engine.Search(ctx, index, search.Request{Terms: "coffee", Limit: 10})
	if !errors.Is(err, mongodb.ErrUnsupported) {
		t.Errorf("a text search in memory: %v", err)
	}
}
