package mongodb_test

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
)

// extJSON returns v as relaxed extended JSON, which the tests compare.
func extJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := bson.MarshalExtJSON(bson.D{{Key: "v", Value: v}}, false, false)
	if err != nil {
		t.Fatalf("marshal %v: %v", v, err)
	}
	s := strings.TrimPrefix(string(data), `{"v":`)

	return strings.TrimSuffix(s, "}")
}

func assertFilter(t *testing.T, q *mongodb.Query, want string) {
	t.Helper()
	mql, err := q.ToMQL()
	if err != nil {
		t.Fatalf("ToMQL: %v", err)
	}
	if got := extJSON(t, mql.Filter); got != want {
		t.Errorf("filter\n got %s\nwant %s", got, want)
	}
}

func TestWheresCompileToFilters(t *testing.T) {
	oid := bson.NewObjectID()
	tests := []struct {
		name  string
		query *mongodb.Query
		want  string
	}{
		{"empty", mongodb.Table("users"), `{}`},
		{"equality", mongodb.Table("users").WhereEq("name", "John"), `{"name":"John"}`},
		{"operator", mongodb.Table("users").Where("votes", ">", 100), `{"votes":{"$gt":100}}`},
		{"dollar operator", mongodb.Table("users").Where("votes", "$lte", 5), `{"votes":{"$lte":5}}`},
		{"two ands", mongodb.Table("users").WhereEq("a", 1).WhereNe("b", 2), `{"$and":[{"a":1},{"b":{"$ne":2}}]}`},
		{"or", mongodb.Table("users").WhereEq("a", 1).OrWhereEq("b", 2), `{"$or":[{"a":1},{"b":2}]}`},
		{"and binds tighter than or", mongodb.Table("users").WhereEq("a", 1).WhereEq("b", 2).OrWhereEq("c", 3),
			`{"$or":[{"$and":[{"a":1},{"b":2}]},{"c":3}]}`},
		{"group", mongodb.Table("users").WhereEq("active", true).WhereGroup(func(q *mongodb.Query) *mongodb.Query {
			return q.WhereGt("votes", 100).OrWhereEq("role", "admin")
		}), `{"$and":[{"active":true},{"$or":[{"votes":{"$gt":100}},{"role":"admin"}]}]}`},
		{"not", mongodb.Table("users").WhereNot(func(q *mongodb.Query) *mongodb.Query { return q.WhereEq("banned", true) }),
			`{"$nor":[{"banned":true}]}`},
		{"in", mongodb.Table("users").WhereIn("role", []string{"admin", "editor"}), `{"role":{"$in":["admin","editor"]}}`},
		{"not in", mongodb.Table("users").WhereNotIn("age", []int{1, 2}), `{"age":{"$nin":[1,2]}}`},
		{"null", mongodb.Table("users").WhereNull("deleted_at"), `{"deleted_at":null}`},
		{"not null", mongodb.Table("users").WhereNotNull("email"), `{"email":{"$ne":null}}`},
		{"exists", mongodb.Table("users").Where("nickname", "exists", true), `{"nickname":{"$exists":true}}`},
		{"not exists", mongodb.Table("users").WhereNotExists("nickname"), `{"nickname":{"$exists":false}}`},
		{"between", mongodb.Table("users").WhereBetween("age", 18, 65), `{"age":{"$gte":18,"$lte":65}}`},
		{"not between", mongodb.Table("users").WhereNotBetween("age", 18, 65), `{"$or":[{"age":{"$lt":18}},{"age":{"$gt":65}}]}`},
		{"like", mongodb.Table("users").Where("name", "like", "t%"), `{"name":{"$regularExpression":{"pattern":"^t.*$","options":"i"}}}`},
		{"like underscore and escapes", mongodb.Table("users").WhereLike("code", `a_b\%c`, true), `{"code":{"$regularExpression":{"pattern":"^a.b%c$","options":""}}}`},
		{"like quotes regex characters", mongodb.Table("users").WhereLike("email", "%.com", false), `{"email":{"$regularExpression":{"pattern":"^.*\\.com$","options":"i"}}}`},
		{"not like", mongodb.Table("users").Where("name", "not like", "t%"), `{"name":{"$not":{"$regularExpression":{"pattern":"^t.*$","options":"i"}}}}`},
		{"regex string", mongodb.Table("users").Where("name", "regex", "/^jo/i"), `{"name":{"$regularExpression":{"pattern":"^jo","options":"i"}}}`},
		{"not regexp", mongodb.Table("users").Where("name", "not regexp", "#x#"), `{"name":{"$not":{"$regularExpression":{"pattern":"x","options":""}}}}`},
		{"id alias casts ObjectIDs", mongodb.Table("users").WhereEq("id", oid.Hex()), `{"_id":{"$oid":"` + oid.Hex() + `"}}`},
		{"embedded id", mongodb.Table("users").WhereEq("address.id", oid.Hex()), `{"address._id":{"$oid":"` + oid.Hex() + `"}}`},
		{"in ids", mongodb.Table("users").WhereIn("_id", []string{oid.Hex(), "plain"}), `{"_id":{"$in":[{"$oid":"` + oid.Hex() + `"},"plain"]}}`},
		{"equality with an operator value is literal", mongodb.Table("users").WhereEq("meta", bson.D{{Key: "$ne", Value: 1}}), `{"meta":{"$eq":{"$ne":1}}}`},
		{"size", mongodb.Table("users").Where("tags", "size", 3), `{"tags":{"$size":3}}`},
		{"all", mongodb.Table("users").Where("tags", "all", []string{"a", "b"}), `{"tags":{"$all":["a","b"]}}`},
		{"elemMatch", mongodb.Table("users").Where("items", "elemMatch", bson.D{{Key: "qty", Value: bson.D{{Key: "$gt", Value: 1}}}}), `{"items":{"$elemMatch":{"qty":{"$gt":1}}}}`},
		{"mod", mongodb.Table("users").Where("n", "mod", []int{10, 0}), `{"n":{"$mod":[10,0]}}`},
		{"raw", mongodb.Table("users").WhereRaw(bson.D{{Key: "age", Value: bson.D{{Key: "$gt", Value: 1}}}}), `{"age":{"$gt":1}}`},
		{"year", mongodb.Table("users").WhereYear("born", "=", 1990), `{"$expr":{"$eq":[{"$year":"$born"},1990]}}`},
		{"month", mongodb.Table("users").WhereMonth("born", ">", 6), `{"$expr":{"$gt":[{"$month":"$born"},6]}}`},
		{"day", mongodb.Table("users").WhereDay("born", "<=", 3), `{"$expr":{"$lte":[{"$dayOfMonth":"$born"},3]}}`},
		{"time", mongodb.Table("users").WhereTime("at", ">=", "10:30"), `{"$expr":{"$gte":[{"$dateToString":{"date":"$at","format":"%H:%M"}},"10:30"]}}`},
		{"date", mongodb.Table("users").WhereDate("at", "=", "2026-12-04"),
			`{"at":{"$gte":{"$date":"2026-12-04T00:00:00Z"},"$lte":{"$date":"2026-12-04T23:59:59.999Z"}}}`},
		{"date before", mongodb.Table("users").WhereDate("at", "<", time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)),
			`{"at":{"$lt":{"$date":"2026-12-04T00:00:00Z"}}}`},
		{"time values", mongodb.Table("users").WhereGt("at", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), `{"at":{"$gt":{"$date":"2026-01-02T03:04:05Z"}}}`},
		{"struct values encode as documents", mongodb.Table("users").WhereEq("address", struct{ ZipCode string }{"53202"}), `{"address":{"zip_code":"53202"}}`},
		{"when", mongodb.Table("users").When(false, func(q *mongodb.Query) *mongodb.Query { return q.WhereEq("x", 1) }), `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertFilter(t, tt.query, tt.want)
		})
	}
}

func TestWhereRefusesBadInput(t *testing.T) {
	tests := map[string]*mongodb.Query{
		"unknown operator":         mongodb.Table("users").Where("a", "~~", 1),
		"regex without delimiters": mongodb.Table("users").Where("a", "regex", "abc"),
		"regex without an end":     mongodb.Table("users").Where("a", "regex", "/abc"),
		"operator on _id":          mongodb.Table("users").WhereEq("_id", bson.D{{Key: "$ne", Value: nil}}),
		"date operator":            mongodb.Table("users").WhereDate("a", "like", "2026-01-01"),
		"time format":              mongodb.Table("users").WhereTime("a", "=", "25:00"),
		"in without a slice":       mongodb.Table("users").WhereIn("a", 1),
	}
	for name, q := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := q.ToMQL(); err == nil {
				t.Fatal("got no error")
			}
		})
	}
}

func TestFindOptionsCompile(t *testing.T) {
	q := mongodb.Table("users").Select("name", "id").OrderByDesc("votes").OrderBy("name").Skip(10).Limit(5)
	mql, err := q.ToMQL()
	if err != nil {
		t.Fatal(err)
	}
	if mql.Command != "find" {
		t.Fatalf("command %s", mql.Command)
	}
	if got := extJSON(t, mql.Options.Sort); got != `{"votes":-1,"name":1}` {
		t.Errorf("sort %s", got)
	}
	if got := extJSON(t, mql.Options.Projection); got != `{"name":1,"_id":1}` {
		t.Errorf("projection %s", got)
	}
	if mql.Options.Skip != 10 || mql.Options.Limit != 5 {
		t.Errorf("skip %d limit %d", mql.Options.Skip, mql.Options.Limit)
	}
	if got := mongodb.Table("users").OrderBy("natural").OrderByDesc("natural").String(); !strings.Contains(got, `"$natural":-1`) {
		t.Errorf("natural order %s", got)
	}
}

func TestGroupByCompilesToAPipeline(t *testing.T) {
	mql, err := mongodb.Table("orders").WhereEq("paid", true).GroupBy("customer").Select("total").OrderBy("customer").ToMQL()
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"$match":{"paid":true}},{"$group":{"_id":{"customer":"$customer"},"customer":{"$last":"$customer"},"total":{"$last":"$total"}}},{"$sort":{"customer":1}}]`
	if mql.Command != "aggregate" || extJSON(t, mql.Pipeline) != want {
		t.Errorf("got %s %s", mql.Command, extJSON(t, mql.Pipeline))
	}
}

func TestDistinctCompiles(t *testing.T) {
	mql, err := mongodb.Table("users").Distinct("country").WhereEq("active", true).ToMQL()
	if err != nil {
		t.Fatal(err)
	}
	if mql.Command != "distinct" || mql.Field != "country" || extJSON(t, mql.Filter) != `{"active":true}` {
		t.Errorf("got %+v", mql)
	}
}

func TestAtlasStages(t *testing.T) {
	stage := mongodb.SearchStage(bson.D{{Key: "text", Value: bson.D{{Key: "query", Value: "coffee"}, {Key: "path", Value: "title"}}}},
		mongodb.SearchOptions{Index: "posts", Count: bson.D{{Key: "type", Value: "total"}}})
	if got := extJSON(t, stage); got != `{"$search":{"index":"posts","text":{"query":"coffee","path":"title"},"count":{"type":"total"}}}` {
		t.Errorf("search stage %s", got)
	}
	vector := mongodb.VectorSearch{Index: "vectors", Path: "embedding", QueryVector: []float64{0.5, 1}, Limit: 3}.Stage()
	if got := extJSON(t, vector); got != `{"$vectorSearch":{"index":"vectors","limit":3,"path":"embedding","exact":false,"numCandidates":30,"queryVector":[0.5,1.0]}}` {
		t.Errorf("vector stage %s", got)
	}
	exact := mongodb.VectorSearch{Index: "v", Path: "e", Query: "hot drinks", Model: "voyage-3", Exact: true, Filter: bson.D{{Key: "lang", Value: "en"}}}.Stage()
	if got := extJSON(t, exact); got != `{"$vectorSearch":{"index":"v","limit":10,"path":"e","model":"voyage-3","exact":true,"filter":{"lang":"en"},"query":"hot drinks"}}` {
		t.Errorf("exact stage %s", got)
	}
}

func TestAggregationPipelineStartsWithTheWheres(t *testing.T) {
	pipeline, err := mongodb.Table("orders").WhereEq("status", "paid").Aggregate().
		Group(bson.D{{Key: "_id", Value: "$customer"}, {Key: "total", Value: bson.D{{Key: "$sum", Value: "$amount"}}}}).
		Sort(bson.D{{Key: "total", Value: -1}}).Limit(3).Unwind("$x").Skip(1).Count("n").
		Lookup("customers", "_id", "_id", "customer").Project(bson.D{{Key: "n", Value: 1}}).AddFields(bson.D{{Key: "k", Value: 1}}).
		Pipeline()
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"$match":{"status":"paid"}},{"$group":{"_id":"$customer","total":{"$sum":"$amount"}}},{"$sort":{"total":-1}},{"$limit":3},{"$unwind":"$x"},{"$skip":1},{"$count":"n"},{"$lookup":{"from":"customers","localField":"_id","foreignField":"_id","as":"customer"}},{"$project":{"n":1}},{"$addFields":{"k":1}}]`
	if got := extJSON(t, pipeline); got != want {
		t.Errorf("pipeline\n got %s\nwant %s", got, want)
	}
}
