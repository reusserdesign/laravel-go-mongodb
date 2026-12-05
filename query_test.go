package mongodb_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
)

type user struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Age       int       `json:"age"`
	Title     string    `json:"title"`
	Tags      []string  `json:"tags"`
	Address   *address  `json:"address"`
	Birthday  time.Time `json:"birthday"`
	CreatedAt time.Time `json:"created_at"`
}

type address struct {
	City    string `json:"city"`
	ZipCode string `json:"zip_code"`
}

func seedUsers(t *testing.T, ctx context.Context) {
	t.Helper()
	err := mongodb.Table("users").Insert(ctx,
		user{Name: "John Doe", Age: 35, Title: "admin", Tags: []string{"a", "b"}, Address: &address{City: "Milwaukee"}, Birthday: time.Date(1990, 3, 4, 10, 30, 0, 0, time.UTC)},
		user{Name: "Jane Doe", Age: 33, Title: "admin", Tags: []string{"b"}, Birthday: time.Date(1992, 7, 8, 18, 0, 0, 0, time.UTC)},
		user{Name: "Harry Hoe", Age: 13, Title: "user", Birthday: time.Date(2012, 3, 9, 8, 0, 0, 0, time.UTC)},
		user{Name: "Robert Roe", Age: 37, Title: "user"},
		user{Name: "Mark Moe", Age: 23, Title: "user"},
		bson.D{{Key: "name", Value: "Error"}, {Key: "age", Value: nil}, {Key: "title", Value: nil}},
		bson.M{"name": "Tommy Toe", "age": 33, "title": "user"},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func names(users []user) []string {
	out := make([]string, len(users))
	for i, u := range users {
		out[i] = u.Name
	}
	slices.Sort(out)

	return out
}

func TestGetDecodesStructsAndMaps(t *testing.T) {
	ctx := mongodbtest.Context(t)
	seedUsers(t, ctx)

	users, err := mongodb.Table("users").WhereEq("title", "admin").OrderBy("age").Get[user](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Name != "Jane Doe" || users[1].Address == nil || users[1].Address.City != "Milwaukee" {
		t.Fatalf("got %+v", users)
	}
	if len(users[0].ID) != 24 {
		t.Errorf("the ID decodes as the ObjectID's hex, got %q", users[0].ID)
	}
	if !users[1].Birthday.Equal(time.Date(1990, 3, 4, 10, 30, 0, 0, time.UTC)) {
		t.Errorf("birthday %v", users[1].Birthday)
	}

	maps, err := mongodb.Table("users").WhereEq("name", "Tommy Toe").Get[bson.M](ctx)
	if err != nil || len(maps) != 1 || maps[0]["title"] != "user" {
		t.Fatalf("got %v, %v", maps, err)
	}
	if _, ok := maps[0]["_id"].(bson.ObjectID); !ok {
		t.Errorf("_id is %T", maps[0]["_id"])
	}

	none, err := mongodb.Table("users").WhereEq("name", "nobody").Get[user](ctx)
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("got %v, %v; want an empty slice", none, err)
	}
}

func TestFiltersMatchDocuments(t *testing.T) {
	ctx := mongodbtest.Context(t)
	seedUsers(t, ctx)
	users := mongodb.Table("users")

	tests := []struct {
		name  string
		query *mongodb.Query
		want  []string
	}{
		{"gt", users.WhereGt("age", 34), []string{"John Doe", "Robert Roe"}},
		{"or", users.WhereEq("age", 13).OrWhereEq("age", 23), []string{"Harry Hoe", "Mark Moe"}},
		{"in", users.WhereIn("age", []int{13, 23}), []string{"Harry Hoe", "Mark Moe"}},
		{"not in", users.WhereNotIn("title", []string{"user"}).WhereNotNull("title"), []string{"Jane Doe", "John Doe"}},
		{"null matches null", users.WhereNull("age"), []string{"Error"}},
		{"between", users.WhereBetween("age", 30, 35), []string{"Jane Doe", "John Doe", "Tommy Toe"}},
		{"not between", users.WhereNotBetween("age", 20, 35), []string{"Harry Hoe", "Robert Roe"}},
		{"like", users.Where("name", "like", "%doe"), []string{"Jane Doe", "John Doe"}},
		{"like case sensitive", users.WhereLike("name", "%doe", true), nil},
		{"not like", users.WhereNotLike("name", "%oe", false), []string{"Error"}},
		{"regex", users.WhereRegex("name", "^j", "i"), []string{"Jane Doe", "John Doe"}},
		{"array contains", users.WhereEq("tags", "b"), []string{"Jane Doe", "John Doe"}},
		{"size", users.Where("tags", "size", 2), []string{"John Doe"}},
		{"all", users.Where("tags", "all", []string{"a", "b"}), []string{"John Doe"}},
		{"nested", users.WhereEq("address.city", "Milwaukee"), []string{"John Doe"}},
		{"not exists", users.WhereNotExists("email"), []string{"Error", "Tommy Toe"}},
		{"exists", users.WhereExists("email").WhereLt("age", 20), []string{"Harry Hoe"}},
		{"group", users.WhereEq("title", "user").WhereGroup(func(q *mongodb.Query) *mongodb.Query {
			return q.WhereLt("age", 20).OrWhereGt("age", 36)
		}), []string{"Harry Hoe", "Robert Roe"}},
		{"not", users.WhereNot(func(q *mongodb.Query) *mongodb.Query { return q.WhereEq("title", "user") }).WhereNotNull("title"), []string{"Jane Doe", "John Doe"}},
		{"year", users.WhereYear("birthday", "=", 1990), []string{"John Doe"}},
		{"month", users.WhereMonth("birthday", "=", 3), []string{"Harry Hoe", "John Doe"}},
		{"day", users.WhereDay("birthday", ">", 7), []string{"Harry Hoe", "Jane Doe"}},
		{"time", users.WhereTime("birthday", "=", "10:30"), []string{"John Doe"}},
		{"date", users.WhereDate("birthday", "=", "1992-07-08"), []string{"Jane Doe"}},
		{"date after", users.WhereDate("birthday", ">", "1992-07-08"), []string{"Harry Hoe"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found, err := tt.query.Get[user](ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := names(found); !slices.Equal(got, tt.want) && !(len(got) == 0 && len(tt.want) == 0) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReads(t *testing.T) {
	ctx := mongodbtest.Context(t)
	seedUsers(t, ctx)
	users := mongodb.Table("users")

	first, err := users.OrderByDesc("age").First[user](ctx)
	if err != nil || first.Name != "Robert Roe" {
		t.Fatalf("first %v, %v", first.Name, err)
	}
	found, err := users.Find[user](ctx, first.ID)
	if err != nil || found.Name != "Robert Roe" {
		t.Fatalf("find by hex %v, %v", found.Name, err)
	}
	_, err = users.WhereEq("name", "nobody").First[user](ctx)
	var notFound *db.NotFoundError
	if !errors.As(err, &notFound) || notFound.StatusCode() != 404 {
		t.Fatalf("first of none: %v", err)
	}
	if _, err := users.WhereEq("title", "admin").Sole[user](ctx); err == nil {
		t.Error("sole of two succeeded")
	}
	sole, err := users.WhereEq("age", 13).Sole[user](ctx)
	if err != nil || sole.Name != "Harry Hoe" {
		t.Errorf("sole %v, %v", sole.Name, err)
	}

	name, err := users.WhereEq("age", 23).Value[string](ctx, "name")
	if err != nil || name != "Mark Moe" {
		t.Errorf("value %q, %v", name, err)
	}
	ages, err := users.WhereEq("title", "admin").OrderBy("age").Pluck[int](ctx, "age")
	if err != nil || !slices.Equal(ages, []int{33, 35}) {
		t.Errorf("pluck %v, %v", ages, err)
	}
	cities, err := users.WhereEq("name", "John Doe").Pluck[string](ctx, "address.city")
	if err != nil || !slices.Equal(cities, []string{"Milwaukee"}) {
		t.Errorf("pluck nested %v, %v", cities, err)
	}
	titles, err := users.Distinct("title").WhereNotNull("title").Get[string](ctx)
	slices.Sort(titles)
	if err != nil || !slices.Equal(titles, []string{"admin", "user"}) {
		t.Errorf("distinct %v, %v", titles, err)
	}

	count, err := users.Count(ctx)
	if err != nil || count != 7 {
		t.Errorf("count %d, %v", count, err)
	}
	limited, err := users.Limit(3).Count(ctx)
	if err != nil || limited != 3 {
		t.Errorf("limited count %d, %v", limited, err)
	}
	groups, err := users.GroupBy("title").Count(ctx)
	if err != nil || groups != 3 {
		t.Errorf("group count %d, %v", groups, err)
	}
	exists, err := users.WhereEq("age", 13).Exists(ctx)
	if err != nil || !exists {
		t.Errorf("exists %v, %v", exists, err)
	}
	missing, err := users.WhereEq("age", 99).DoesntExist(ctx)
	if err != nil || !missing {
		t.Errorf("doesn't exist %v, %v", missing, err)
	}

	sum, err := users.WhereEq("title", "admin").Sum[int](ctx, "age")
	if err != nil || sum != 68 {
		t.Errorf("sum %d, %v", sum, err)
	}
	avg, err := users.WhereEq("title", "admin").Avg[float64](ctx, "age")
	if err != nil || avg != 34 {
		t.Errorf("avg %v, %v", avg, err)
	}
	least, err := users.Min[int](ctx, "age")
	if err != nil || least != 13 {
		t.Errorf("min %d, %v", least, err)
	}
	most, err := users.Max[int](ctx, "age")
	if err != nil || most != 37 {
		t.Errorf("max %d, %v", most, err)
	}
	distinctAges, err := users.CountDistinct(ctx, "age")
	if err != nil || distinctAges != 6 {
		t.Errorf("count distinct %d, %v", distinctAges, err)
	}
	none, err := users.WhereEq("age", 99).Sum[int](ctx, "age")
	if err != nil || none != 0 {
		t.Errorf("sum of none %d, %v", none, err)
	}

	type byTitle struct {
		ID        bson.M `bson:"_id"`
		Title     string
		Aggregate int
	}
	perTitle, err := users.WhereNotNull("title").GroupBy("title").OrderBy("title").AggregateByGroup[byTitle](ctx, "sum", "age")
	if err != nil || len(perTitle) != 2 || perTitle[0].Title != "admin" || perTitle[0].Aggregate != 68 || perTitle[1].Aggregate != 106 {
		t.Errorf("by group %+v, %v", perTitle, err)
	}
	if _, err := users.GroupBy("title").Sum[int](ctx, "age"); err == nil {
		t.Error("sum of a grouped query succeeded")
	}
}

func TestSumOfArrayElements(t *testing.T) {
	ctx := mongodbtest.Context(t)
	err := mongodb.Table("orders").Insert(ctx,
		bson.M{"items": bson.A{bson.M{"price": 2}, bson.M{"price": 3}}},
		bson.M{"items": bson.A{bson.M{"price": 5}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	total, err := mongodb.Table("orders").Sum[int](ctx, "items.*.price")
	if err != nil || total != 10 {
		t.Errorf("sum %d, %v", total, err)
	}
}

func TestPaginationAndChunks(t *testing.T) {
	ctx := mongodbtest.Context(t)
	for i := range 25 {
		if err := mongodb.Table("items").Insert(ctx, bson.M{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	items := mongodb.Table("items").OrderBy("n")

	page, err := items.Paginate[bson.M](ctx, pagination.Page{Number: 3, Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total() != 25 || len(page.Items()) != 5 || page.Items()[0]["n"] != int32(20) {
		t.Errorf("page total %d items %v", page.Total(), page.Items())
	}
	simple, err := items.SimplePaginate[bson.M](ctx, pagination.Page{Number: 1, Size: 10})
	if err != nil || !simple.HasMorePages() || len(simple.Items()) != 10 {
		t.Errorf("simple %v, %v", simple, err)
	}

	var sizes []int
	for chunk, err := range items.Chunk[bson.M](ctx, 10) {
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(chunk))
	}
	if !slices.Equal(sizes, []int{10, 10, 5}) {
		t.Errorf("chunks %v", sizes)
	}
	sizes = nil
	for chunk, err := range mongodb.Table("items").WhereGe("n", 5).ChunkByID[bson.M](ctx, 7) {
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(chunk))
	}
	if !slices.Equal(sizes, []int{7, 7, 6}) {
		t.Errorf("chunks by id %v", sizes)
	}
	seen := 0
	for _, err := range mongodb.Table("items").Cursor[bson.M](ctx) {
		if err != nil {
			t.Fatal(err)
		}
		seen++
	}
	if seen != 25 {
		t.Errorf("cursor saw %d", seen)
	}
}

func TestWrites(t *testing.T) {
	ctx := mongodbtest.Context(t)
	users := mongodb.Table("users")

	id, err := users.InsertGetID(ctx, bson.M{"name": "John", "votes": 1, "tags": bson.A{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	oid, ok := id.(bson.ObjectID)
	if !ok {
		t.Fatalf("id is %T", id)
	}
	john := users.WhereEq("_id", oid.Hex())

	n, err := john.Update(ctx, mongodb.Values{"name": "Johnny", "$push": bson.M{"tags": "b"}})
	if err != nil || n != 1 {
		t.Fatalf("update %d, %v", n, err)
	}
	if _, err := john.Increment(ctx, "votes", 5, mongodb.Values{"bumped": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Decrement(ctx, "votes", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Push(ctx, "tags", []string{"c", "d"}); err != nil {
		t.Fatal(err)
	}
	if _, err := john.PushUnique(ctx, "tags", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Pull(ctx, "tags", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Pull(ctx, "tags", []string{"d"}); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Unset(ctx, "bumped"); err != nil {
		t.Fatal(err)
	}
	if _, err := john.IncrementEach(ctx, map[string]any{"votes": 10, "views": 2}, mongodb.Values{"seen": "yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := john.DecrementEach(ctx, map[string]any{"views": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Multiply(ctx, "votes", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := john.Divide(ctx, "votes", 4); err != nil {
		t.Fatal(err)
	}
	doc, err := john.First[bson.M](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if doc["name"] != "Johnny" || doc["votes"] != float64(7) || doc["views"] != int32(1) || doc["seen"] != "yes" {
		t.Errorf("document %v", doc)
	}
	if tags, _ := doc["tags"].(bson.A); !slices.Equal(tags, bson.A{"a", "c"}) {
		t.Errorf("tags %v", doc["tags"])
	}
	if _, ok := doc["bumped"]; ok {
		t.Error("bumped wasn't unset")
	}
	if _, err := john.IncrementEach(ctx, map[string]any{"votes": 1}, mongodb.Values{"bad": "$votes"}); err == nil {
		t.Error("an extra field path was accepted")
	}

	if err := users.Insert(ctx, bson.M{"name": "Nil", "votes": nil}); err != nil {
		t.Fatal(err)
	}
	changed, err := users.WhereEq("name", "Nil").Increment(ctx, "votes", 1)
	if err != nil || changed != 0 {
		t.Errorf("increment of null changed %d, %v", changed, err)
	}

	upserted, err := users.Upsert(ctx, []mongodb.Values{
		{"email": "a@example.com", "name": "A", "plan": "pro"},
		{"email": "b@example.com", "name": "B", "plan": "free"},
	}, []string{"email"}, "name")
	if err != nil || upserted != 2 {
		t.Fatalf("upsert %d, %v", upserted, err)
	}
	upserted, err = users.Upsert(ctx, []mongodb.Values{{"email": "a@example.com", "name": "A2", "plan": "free"}}, []string{"email"}, "name")
	if err != nil || upserted != 1 {
		t.Fatalf("second upsert %d, %v", upserted, err)
	}
	a, err := users.WhereEq("email", "a@example.com").First[bson.M](ctx)
	if err != nil || a["name"] != "A2" || a["plan"] != "pro" {
		t.Errorf("upserted %v, %v", a, err)
	}

	if err := users.UpdateOrInsert(ctx, mongodb.Values{"email": "c@example.com"}, mongodb.Values{"name": "C"}); err != nil {
		t.Fatal(err)
	}
	if err := users.UpdateOrInsert(ctx, mongodb.Values{"email": "c@example.com"}, mongodb.Values{"name": "C2"}); err != nil {
		t.Fatal(err)
	}
	cs, err := users.WhereEq("email", "c@example.com").Pluck[string](ctx, "name")
	if err != nil || !slices.Equal(cs, []string{"C2"}) {
		t.Errorf("update or insert %v, %v", cs, err)
	}

	deleted, err := users.WhereNotNull("email").Limit(1).Delete(ctx)
	if err != nil || deleted != 1 {
		t.Errorf("delete one %d, %v", deleted, err)
	}
	deleted, err = users.WhereNotNull("email").Delete(ctx)
	if err != nil || deleted != 2 {
		t.Errorf("delete %d, %v", deleted, err)
	}
	if err := users.Truncate(ctx); err != nil {
		t.Fatal(err)
	}
	if count, _ := users.Count(ctx); count != 0 {
		t.Errorf("%d left after truncate", count)
	}
	if err := users.Insert(ctx); err != nil {
		t.Errorf("inserting nothing: %v", err)
	}
	if _, err := users.GroupBy("x").Delete(ctx); err == nil {
		t.Error("a grouped delete succeeded")
	}
}

func TestInsertManyFromASlice(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := mongodb.Table("users").Insert(ctx, []user{{Name: "A"}, {Name: "B"}}); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("users").Count(ctx); n != 2 {
		t.Errorf("count %d", n)
	}
}

func TestAggregationRuns(t *testing.T) {
	ctx := mongodbtest.Context(t)
	seedUsers(t, ctx)
	type total struct {
		Title string `bson:"_id"`
		Total int
		Count int
	}
	totals, err := mongodb.Table("users").WhereNotNull("title").Aggregate().
		Group(bson.D{{Key: "_id", Value: "$title"}, {Key: "total", Value: bson.D{{Key: "$sum", Value: "$age"}}}, {Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}}}).
		Sort(bson.D{{Key: "total", Value: -1}}).
		Get[total](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 2 || totals[0].Title != "user" || totals[0].Total != 106 || totals[0].Count != 4 {
		t.Errorf("totals %+v", totals)
	}
	first, err := mongodb.Table("users").Aggregate().Unwind("$tags").Count("tags").First[bson.M](ctx)
	if err != nil || first["tags"] != int32(3) {
		t.Errorf("first %v, %v", first, err)
	}
}

func TestQueriesNeedAConnection(t *testing.T) {
	_, err := mongodb.Table("users").Count(t.Context())
	if err == nil {
		t.Fatal("a query without a connection ran")
	}
}

func TestAtlasSearchNeedsAServer(t *testing.T) {
	if mongodbtest.URI() != "" {
		t.Skip("the server may run Atlas Search")
	}
	ctx := mongodbtest.Context(t)
	_, err := mongodb.Table("posts").Search[bson.M](ctx, bson.D{{Key: "text", Value: bson.D{{Key: "query", Value: "x"}, {Key: "path", Value: "title"}}}})
	if !errors.Is(err, mongodb.ErrUnsupported) || !mongodb.IsSearchNotSupported(err) {
		t.Errorf("search: %v", err)
	}
	_, err = mongodb.Table("posts").VectorSearch[bson.M](ctx, mongodb.VectorSearch{Index: "v", Path: "e", QueryVector: []float64{1}})
	if !errors.Is(err, mongodb.ErrUnsupported) {
		t.Errorf("vector search: %v", err)
	}
	if _, err := mongodb.Table("posts").VectorSearch[bson.M](ctx, mongodb.VectorSearch{Index: "v"}); err == nil {
		t.Error("a vector search without a path ran")
	}
	if _, err := mongodb.Table("posts").Autocomplete(ctx, "title", "co", mongodb.AutocompleteOptions{Fuzzy: true}); !errors.Is(err, mongodb.ErrUnsupported) {
		t.Errorf("autocomplete: %v", err)
	}
	if err := mongodb.Table("posts").Raw(ctx, nil); err == nil {
		t.Error("raw ran in memory")
	}
}
