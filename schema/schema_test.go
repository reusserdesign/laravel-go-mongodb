package schema_test

import (
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
	"github.com/reusserdesign/laravel-go-mongodb/schema"
)

func indexNames(t *testing.T, indexes []schema.IndexInfo) []string {
	t.Helper()
	var names []string
	for _, ix := range indexes {
		names = append(names, ix.Name)
	}
	slices.Sort(names)

	return names
}

func TestCreateMakesTheCollectionAndItsIndexes(t *testing.T) {
	ctx := mongodbtest.Context(t)
	err := schema.Create(ctx, "users", func(c *schema.Blueprint) {
		c.Unique("email")
		c.Index("country", "created_at")
		c.IndexKeys(bson.D{{Key: "votes", Value: -1}}).Name("votes_desc")
		c.Sparse("nickname")
		c.SparseAndUnique("username")
		c.Expire("verification_sent_at", 3600)
		c.Geospatial("2dsphere", "location")
		c.Text("bio").Option("default_language", "english")
		c.Index("tenant").PartialFilter(bson.D{{Key: "tenant", Value: bson.D{{Key: "$exists", Value: true}}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	has, err := schema.HasCollection(ctx, "users")
	if err != nil || !has {
		t.Fatalf("has collection %v, %v", has, err)
	}
	if has, _ := schema.HasTable(ctx, "missing"); has {
		t.Error("a missing collection exists")
	}
	indexes, err := schema.Indexes(ctx, "users")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"_id_", "bio_text", "country_1_created_at_1", "email_1", "location_2dsphere", "nickname_1", "tenant_1", "username_1", "verification_sent_at_1", "votes_desc"}
	if got := indexNames(t, indexes); !slices.Equal(got, want) {
		t.Errorf("indexes\n got %v\nwant %v", got, want)
	}
	for _, ix := range indexes {
		switch ix.Name {
		case "_id_":
			if !ix.Primary {
				t.Error("_id_ isn't primary")
			}
		case "email_1", "username_1":
			if !ix.Unique {
				t.Errorf("%s isn't unique", ix.Name)
			}
		case "verification_sent_at_1":
			if ix.Type != "ttl" {
				t.Errorf("ttl type %q", ix.Type)
			}
		case "location_2dsphere":
			if ix.Type != "2dsphere" {
				t.Errorf("geo type %q", ix.Type)
			}
		case "bio_text":
			if ix.Type != "text" {
				t.Errorf("text type %q", ix.Type)
			}
		case "country_1_created_at_1":
			if !slices.Equal(ix.Columns, []string{"country", "created_at"}) {
				t.Errorf("columns %v", ix.Columns)
			}
		}
	}

	for _, check := range [][]string{{"email_1"}, {"email"}, {"country", "created_at"}} {
		if has, err := schema.HasIndex(ctx, "users", check...); err != nil || !has {
			t.Errorf("has index %v: %v, %v", check, has, err)
		}
	}
	if has, _ := schema.HasIndex(ctx, "users", "nope"); has {
		t.Error("a missing index exists")
	}
}

func TestUniqueIndexesRefuseDuplicates(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := schema.Create(ctx, "users", func(c *schema.Blueprint) { c.Unique("email") }); err != nil {
		t.Fatal(err)
	}
	users := mongodb.Table("users")
	if err := users.Insert(ctx, bson.M{"email": "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	err := users.Insert(ctx, bson.M{"email": "a@example.com"})
	if !mongodb.IsDuplicateKey(err) || mongodb.ErrorCode(err) != 11000 {
		t.Fatalf("duplicate insert: %v", err)
	}
	if err := schema.Create(ctx, "accounts", func(c *schema.Blueprint) { c.SparseAndUnique("username") }); err != nil {
		t.Fatal(err)
	}
	if err := mongodb.Table("accounts").Insert(ctx, bson.M{"a": 1}, bson.M{"a": 2}); err != nil {
		t.Errorf("a sparse unique index refused documents without the field: %v", err)
	}
}

func TestTableChangesAnExistingCollection(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := schema.Create(ctx, "posts", func(c *schema.Blueprint) {
		c.Index("slug")
		c.Index("author", "published_at")
	}); err != nil {
		t.Fatal(err)
	}
	if err := mongodb.Table("posts").Insert(ctx, bson.M{"title": "Hi", "draft": true}, bson.M{"name": "x"}); err != nil {
		t.Fatal(err)
	}
	err := schema.Table(ctx, "posts", func(c *schema.Blueprint) {
		c.DropIndex("slug")
		c.DropIndex("author", "published_at")
		c.DropIndexIfExists("missing")
		c.RenameColumn("title", "headline")
		c.DropColumn("draft")
	})
	if err != nil {
		t.Fatal(err)
	}
	indexes, err := schema.Indexes(ctx, "posts")
	if err != nil {
		t.Fatal(err)
	}
	if got := indexNames(t, indexes); !slices.Equal(got, []string{"_id_"}) {
		t.Errorf("indexes left %v", got)
	}
	has, err := schema.HasColumns(ctx, "posts", "headline", "id")
	if err != nil || !has {
		t.Errorf("headline %v, %v", has, err)
	}
	if has, _ := schema.HasColumn(ctx, "posts", "draft"); has {
		t.Error("draft wasn't dropped")
	}
	if has, _ := schema.HasColumn(ctx, "posts", "title"); has {
		t.Error("title wasn't renamed")
	}
	if err := schema.Alter(ctx, "posts", func(c *schema.Blueprint) { c.DropIndex("missing") }); err == nil {
		t.Error("dropping a missing index succeeded")
	}
}

func TestColumnsSampleTheDocuments(t *testing.T) {
	ctx := mongodbtest.Context(t)
	err := mongodb.Table("events").Insert(ctx,
		bson.M{"name": "a", "count": 1, "at": time.Now()},
		bson.M{"name": "b", "count": nil},
	)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := schema.Columns(ctx, "events")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range columns {
		got[c.Name] = c.Type
	}
	want := map[string]string{"id": "objectId", "name": "string", "count": "int, null", "at": "date"}
	for name, typ := range want {
		if got[name] != typ {
			t.Errorf("%s is %q, want %q (all %v)", name, got[name], typ, got)
		}
	}
	if columns[0].Name != "id" || columns[1].Name != "at" || columns[len(columns)-1].Name != "name" {
		t.Errorf("columns aren't sorted: %v", columns)
	}
}

func TestCollectionsRenameAndDrop(t *testing.T) {
	ctx := mongodbtest.Context(t)
	for _, name := range []string{"a", "b"} {
		if err := schema.Create(ctx, name, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Create(ctx, "logs", func(c *schema.Blueprint) {
		c.Capped(1<<20, 100)
		c.Options(bson.D{{Key: "collation", Value: bson.D{{Key: "locale", Value: "en"}, {Key: "strength", Value: 2}}}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := schema.Rename(ctx, "b", "c"); err != nil {
		t.Fatal(err)
	}
	collections, err := schema.Collections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range collections {
		names = append(names, c.Name)
		if c.Name == "logs" && c.Collation == "" {
			t.Error("logs has no collation")
		}
		if c.SchemaQualifiedName != c.Schema+"."+c.Name {
			t.Errorf("qualified name %s", c.SchemaQualifiedName)
		}
	}
	if !slices.Equal(names, []string{"a", "c", "logs"}) {
		t.Errorf("collections %v", names)
	}
	if err := schema.Drop(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := schema.DropIfExists(ctx, "a"); err != nil {
		t.Errorf("dropping a missing collection: %v", err)
	}
	if err := schema.DropAllTables(ctx); err != nil {
		t.Fatal(err)
	}
	if left, _ := schema.Tables(ctx); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if views, err := schema.Views(ctx); err != nil || len(views) != 0 {
		t.Errorf("views %v, %v", views, err)
	}
}

func TestJSONSchemaValidatesDocuments(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := schema.Create(ctx, "people", func(c *schema.Blueprint) {
		c.JSONSchema(bson.D{{Key: "bsonType", Value: "object"}, {Key: "required", Value: bson.A{"name"}}}, "strict", "error")
	}); err != nil {
		t.Fatal(err)
	}
	if mongodbtest.URI() == "" {
		return
	}
	if err := mongodb.Table("people").Insert(ctx, bson.M{"age": 3}); err == nil {
		t.Error("the server accepted a document without a name")
	}
}

func TestSearchIndexes(t *testing.T) {
	if mongodbtest.URI() != "" {
		t.Skip("search indexes need Atlas")
	}
	ctx := mongodbtest.Context(t)
	err := schema.Create(ctx, "posts", func(c *schema.Blueprint) {
		c.SearchIndex(bson.D{{Key: "mappings", Value: bson.D{{Key: "dynamic", Value: true}}}})
		c.VectorSearchIndex(bson.D{{Key: "fields", Value: bson.A{bson.D{
			{Key: "type", Value: "vector"}, {Key: "path", Value: "embedding"}, {Key: "numDimensions", Value: 3}, {Key: "similarity", Value: "cosine"},
		}}}}, "vector")
		c.SearchIndex(bson.D{{Key: "mappings", Value: bson.D{{Key: "fields", Value: bson.D{{Key: "title", Value: bson.D{{Key: "type", Value: "string"}}}}}}}}, "titles")
	})
	if err != nil {
		t.Fatal(err)
	}
	indexes, err := schema.Indexes(ctx, "posts")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]schema.IndexInfo{}
	for _, ix := range indexes {
		found[ix.Name] = ix
	}
	if ix := found["default"]; ix.Type != "search" || !slices.Equal(ix.Columns, []string{"dynamic"}) {
		t.Errorf("default %+v", ix)
	}
	if ix := found["vector"]; ix.Type != "vectorSearch" || !slices.Equal(ix.Columns, []string{"embedding"}) {
		t.Errorf("vector %+v", ix)
	}
	if ix := found["titles"]; !slices.Equal(ix.Columns, []string{"title"}) {
		t.Errorf("titles %+v", ix)
	}
	search, err := schema.SearchIndexes(ctx, "posts")
	if err != nil || len(search) != 3 || search[0].Status != "READY" {
		t.Errorf("search indexes %v, %v", search, err)
	}
	if err := schema.Table(ctx, "posts", func(c *schema.Blueprint) { c.DropSearchIndex("titles") }); err != nil {
		t.Fatal(err)
	}
	if search, _ := schema.SearchIndexes(ctx, "posts"); len(search) != 2 {
		t.Errorf("after drop %v", search)
	}
}

func TestGeospatialKind(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := schema.Create(ctx, "places", func(c *schema.Blueprint) { c.Geospatial("3d", "at") }); err == nil {
		t.Error("a 3d index was created")
	}
	if got := schema.IndexName(bson.D{{Key: "a", Value: 1}, {Key: "b", Value: -1}}); got != "a_1_b_-1" {
		t.Errorf("index name %s", got)
	}
}

func TestSchemaOnANamedConnection(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := schema.Create(mongodb.Using(ctx, "missing"), "x", nil); err == nil {
		t.Error("a missing connection worked")
	}
}
