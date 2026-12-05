package memory_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
	"github.com/reusserdesign/laravel-go-mongodb/internal/driver"
	"github.com/reusserdesign/laravel-go-mongodb/internal/memory"
)

// conformance runs each test on the in-memory backend and, when
// LARAVEL_GO_MONGODB_TEST_URI is set, on that server too, so the two agree.
func backends(t *testing.T) map[string]func(t *testing.T) (backend.Backend, backend.Namespace) {
	out := map[string]func(t *testing.T) (backend.Backend, backend.Namespace){
		"memory": func(t *testing.T) (backend.Backend, backend.Namespace) {
			return memory.New(), backend.Namespace{Database: "test", Collection: "things"}
		},
	}
	if uri := os.Getenv("LARAVEL_GO_MONGODB_TEST_URI"); uri != "" {
		out["server"] = func(t *testing.T) (backend.Backend, backend.Namespace) {
			b := make([]byte, 6)
			_, _ = rand.Read(b)
			be := driver.New(uri)
			ns := backend.Namespace{Database: "laravel_go_test_" + hex.EncodeToString(b), Collection: "things"}
			t.Cleanup(func() {
				_ = be.DropDatabase(context.Background(), ns.Database)
				_ = be.Close(context.Background())
			})
			return be, ns
		}
	}

	return out
}

func each(t *testing.T, test func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace)) {
	for name, open := range backends(t) {
		t.Run(name, func(t *testing.T) {
			be, ns := open(t)
			test(t, t.Context(), be, ns)
		})
	}
}

func mustInsert(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace, docs ...bson.D) {
	t.Helper()
	if err := be.Insert(ctx, ns, docs); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, raws []bson.Raw) string {
	t.Helper()
	var out []string
	for _, raw := range raws {
		out = append(out, raw.Lookup("name").StringValue())
	}

	return strings.Join(out, ",")
}

func find(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace, filter bson.D) string {
	t.Helper()
	raws, err := be.Find(ctx, ns, filter, backend.Find{Sort: bson.D{{Key: "name", Value: 1}}})
	if err != nil {
		t.Fatalf("find %v: %v", filter, err)
	}

	return names(t, raws)
}

func seed(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
	t.Helper()
	mustInsert(t, ctx, be, ns,
		bson.D{{Key: "name", Value: "a"}, {Key: "n", Value: 1}, {Key: "tags", Value: bson.A{"x", "y"}}, {Key: "items", Value: bson.A{bson.D{{Key: "sku", Value: "m"}, {Key: "qty", Value: 2}}}}},
		bson.D{{Key: "name", Value: "b"}, {Key: "n", Value: 2.5}, {Key: "tags", Value: bson.A{"y"}}, {Key: "nested", Value: bson.D{{Key: "k", Value: "v"}}}},
		bson.D{{Key: "name", Value: "c"}, {Key: "n", Value: int64(10)}, {Key: "nothing", Value: nil}},
		bson.D{{Key: "name", Value: "d"}, {Key: "n", Value: "10"}},
	)
}

func TestQueryOperators(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		seed(t, ctx, be, ns)
		tests := []struct {
			filter bson.D
			want   string
		}{
			{bson.D{{Key: "n", Value: bson.D{{Key: "$gt", Value: 1}}}}, "b,c"},
			{bson.D{{Key: "n", Value: bson.D{{Key: "$gte", Value: 2.5}, {Key: "$lt", Value: 11}}}}, "b,c"},
			{bson.D{{Key: "n", Value: 10}}, "c"},
			{bson.D{{Key: "n", Value: bson.D{{Key: "$type", Value: "string"}}}}, "d"},
			{bson.D{{Key: "n", Value: bson.D{{Key: "$type", Value: bson.A{"double", "long"}}}}}, "b,c"},
			{bson.D{{Key: "tags", Value: "y"}}, "a,b"},
			{bson.D{{Key: "tags", Value: bson.A{"y"}}}, "b"},
			{bson.D{{Key: "tags", Value: bson.D{{Key: "$size", Value: 2}}}}, "a"},
			{bson.D{{Key: "tags", Value: bson.D{{Key: "$all", Value: bson.A{"x", "y"}}}}}, "a"},
			{bson.D{{Key: "tags", Value: bson.D{{Key: "$nin", Value: bson.A{"x"}}}}}, "b,c,d"},
			{bson.D{{Key: "items", Value: bson.D{{Key: "$elemMatch", Value: bson.D{{Key: "qty", Value: bson.D{{Key: "$gt", Value: 1}}}}}}}}, "a"},
			{bson.D{{Key: "items.sku", Value: "m"}}, "a"},
			{bson.D{{Key: "items.0.qty", Value: 2}}, "a"},
			{bson.D{{Key: "nested.k", Value: "v"}}, "b"},
			{bson.D{{Key: "nothing", Value: nil}}, "a,b,c,d"},
			{bson.D{{Key: "nothing", Value: bson.D{{Key: "$exists", Value: true}}}}, "c"},
			{bson.D{{Key: "nested", Value: bson.D{{Key: "$ne", Value: nil}}}}, "b"},
			{bson.D{{Key: "n", Value: bson.D{{Key: "$mod", Value: bson.A{5, 0}}}}}, "c"},
			{bson.D{{Key: "name", Value: bson.D{{Key: "$regex", Value: "^[AB]"}, {Key: "$options", Value: "i"}}}}, "a,b"},
			{bson.D{{Key: "name", Value: bson.D{{Key: "$not", Value: bson.Regex{Pattern: "^[ab]"}}}}}, "c,d"},
			{bson.D{{Key: "n", Value: bson.D{{Key: "$not", Value: bson.D{{Key: "$gt", Value: 2}}}}}}, "a,d"},
			{bson.D{{Key: "$or", Value: bson.A{bson.D{{Key: "name", Value: "a"}}, bson.D{{Key: "name", Value: "d"}}}}}, "a,d"},
			{bson.D{{Key: "$nor", Value: bson.A{bson.D{{Key: "name", Value: "a"}}, bson.D{{Key: "name", Value: "d"}}}}}, "b,c"},
			{bson.D{{Key: "$and", Value: bson.A{bson.D{{Key: "tags", Value: "y"}}, bson.D{{Key: "n", Value: bson.D{{Key: "$lt", Value: 2}}}}}}}, "a"},
			{bson.D{{Key: "$expr", Value: bson.D{{Key: "$gt", Value: bson.A{bson.D{{Key: "$size", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$tags", bson.A{}}}}}}, 1}}}}}, "a"},
		}
		for _, tt := range tests {
			if got := find(t, ctx, be, ns, tt.filter); got != tt.want {
				t.Errorf("%v: got %q, want %q", tt.filter, got, tt.want)
			}
		}
	})
}

func TestFindOptions(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		seed(t, ctx, be, ns)
		raws, err := be.Find(ctx, ns, bson.D{}, backend.Find{
			Sort: bson.D{{Key: "name", Value: -1}}, Skip: 1, Limit: 2,
			Projection: bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 0}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if names(t, raws) != "c,b" {
			t.Errorf("got %s", names(t, raws))
		}
		if _, err := raws[0].LookupErr("_id"); err == nil {
			t.Error("_id wasn't excluded")
		}
		raws, _ = be.Find(ctx, ns, bson.D{{Key: "name", Value: "a"}}, backend.Find{Projection: bson.D{{Key: "tags", Value: 0}}})
		if _, err := raws[0].LookupErr("tags"); err == nil {
			t.Error("tags weren't excluded")
		}
		count, err := be.Count(ctx, ns, bson.D{{Key: "tags", Value: "y"}})
		if err != nil || count != 2 {
			t.Errorf("count %d %v", count, err)
		}
		values, err := be.Distinct(ctx, ns, "tags", bson.D{})
		if err != nil || len(values) != 2 {
			t.Errorf("distinct %v %v", values, err)
		}
	})
}

func one(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace, filter bson.D) bson.M {
	t.Helper()
	raws, err := be.Find(ctx, ns, filter, backend.Find{Limit: 1})
	if err != nil || len(raws) == 0 {
		t.Fatalf("one %v: %v", filter, err)
	}
	var m bson.M
	if err := bson.Unmarshal(raws[0], &m); err != nil {
		t.Fatal(err)
	}

	return m
}

func TestUpdateOperators(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		mustInsert(t, ctx, be, ns, bson.D{
			{Key: "name", Value: "a"}, {Key: "n", Value: int32(1)}, {Key: "f", Value: 2.0}, {Key: "tags", Value: bson.A{"x", "y", "z"}},
			{Key: "items", Value: bson.A{bson.D{{Key: "_id", Value: 1}, {Key: "qty", Value: 1}}, bson.D{{Key: "_id", Value: 2}, {Key: "qty", Value: 5}}}},
			{Key: "old", Value: "value"},
		})
		filter := bson.D{{Key: "name", Value: "a"}}
		update := func(u any) {
			t.Helper()
			if _, err := be.Update(ctx, ns, filter, u, false, false); err != nil {
				t.Fatalf("update %v: %v", u, err)
			}
		}
		update(bson.D{
			{Key: "$inc", Value: bson.D{{Key: "n", Value: int32(2)}, {Key: "fresh", Value: int32(1)}}},
			{Key: "$mul", Value: bson.D{{Key: "f", Value: 1.5}}},
			{Key: "$min", Value: bson.D{{Key: "low", Value: 3}}},
			{Key: "$max", Value: bson.D{{Key: "high", Value: int32(2)}}},
			{Key: "$rename", Value: bson.D{{Key: "old", Value: "new"}}},
			{Key: "$set", Value: bson.D{{Key: "deep.er.field", Value: true}}},
			{Key: "$pop", Value: bson.D{{Key: "tags", Value: -1}}},
		})
		update(bson.D{
			{Key: "$push", Value: bson.D{{Key: "tags", Value: bson.D{{Key: "$each", Value: bson.A{"w", "v"}}, {Key: "$slice", Value: -3}}}}},
			{Key: "$addToSet", Value: bson.D{{Key: "set", Value: bson.D{{Key: "$each", Value: bson.A{1, 1, 2}}}}}},
			{Key: "$pull", Value: bson.D{{Key: "items", Value: bson.D{{Key: "qty", Value: bson.D{{Key: "$gte", Value: 5}}}}}}},
			{Key: "$unset", Value: bson.D{{Key: "deep.er", Value: ""}}},
			{Key: "$currentDate", Value: bson.D{{Key: "touched", Value: true}}},
		})
		got := one(t, ctx, be, ns, filter)
		if got["n"] != int32(3) || got["f"] != 3.0 || got["fresh"] != int32(1) || got["low"] != int32(3) || got["high"] != int32(2) || got["new"] != "value" || got["old"] != nil {
			t.Errorf("after the first update %v", got)
		}
		if tags := got["tags"].(bson.A); len(tags) != 3 || tags[0] != "z" || tags[2] != "v" {
			t.Errorf("tags %v", got["tags"])
		}
		if set := got["set"].(bson.A); len(set) != 2 {
			t.Errorf("set %v", got["set"])
		}
		if items := got["items"].(bson.A); len(items) != 1 {
			t.Errorf("items %v", got["items"])
		}
		if deep, ok := got["deep"].(bson.D); !ok || len(deep) != 0 {
			t.Errorf("deep %v", got["deep"])
		}
		if _, ok := got["touched"].(bson.DateTime); !ok {
			t.Errorf("touched %T", got["touched"])
		}

		update(bson.D{{Key: "$push", Value: bson.D{{Key: "items", Value: bson.D{{Key: "_id", Value: 3}, {Key: "qty", Value: 7}}}}}})
		if _, err := be.Update(ctx, ns, bson.D{{Key: "name", Value: "a"}, {Key: "items._id", Value: 3}}, bson.D{{Key: "$set", Value: bson.D{{Key: "items.$.qty", Value: 8}}}}, false, false); err != nil {
			t.Fatal(err)
		}
		got = one(t, ctx, be, ns, filter)
		if items := got["items"].(bson.A); items[1].(bson.D)[1].Value != int32(8) {
			t.Errorf("positional update %v", items)
		}

		if _, err := be.Update(ctx, ns, filter, bson.D{{Key: "$inc", Value: bson.D{{Key: "name", Value: 1}}}}, false, false); err == nil {
			t.Error("$inc on a string succeeded")
		}
		if _, err := be.Update(ctx, ns, filter, bson.D{{Key: "$push", Value: bson.D{{Key: "name", Value: 1}}}}, false, false); err == nil {
			t.Error("$push on a string succeeded")
		}
		if _, err := be.Update(ctx, ns, filter, bson.D{{Key: "$set", Value: bson.D{{Key: "_id", Value: 1}}}}, false, false); err == nil {
			t.Error("changing _id succeeded")
		}
	})
}

func TestUpsertsAndPipelines(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		result, err := be.Update(ctx, ns, bson.D{{Key: "_id", Value: "k"}, {Key: "kind", Value: bson.D{{Key: "$eq", Value: "x"}}}},
			bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}, {Key: "$setOnInsert", Value: bson.D{{Key: "created", Value: true}}}}, false, true)
		if err != nil || result.Upserted != 1 || result.UpsertedID != "k" {
			t.Fatalf("upsert %+v %v", result, err)
		}
		got := one(t, ctx, be, ns, bson.D{{Key: "_id", Value: "k"}})
		if got["kind"] != "x" || got["created"] != true || got["v"] != int32(1) {
			t.Errorf("upserted %v", got)
		}
		result, err = be.Update(ctx, ns, bson.D{{Key: "_id", Value: "k"}}, bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}, {Key: "$setOnInsert", Value: bson.D{{Key: "created", Value: false}}}}, false, true)
		if err != nil || result.Matched != 1 || result.Modified != 0 {
			t.Errorf("unchanged update %+v %v", result, err)
		}

		pipeline := bson.A{bson.D{{Key: "$set", Value: bson.D{
			{Key: "v", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: bson.D{{Key: "$eq", Value: bson.A{"$kind", "x"}}}},
				{Key: "then", Value: bson.D{{Key: "$add", Value: bson.A{"$v", 10}}}},
				{Key: "else", Value: "$v"},
			}}}},
			{Key: "missing", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$nope", "fallback"}}}},
		}}}}
		if _, err := be.Update(ctx, ns, bson.D{{Key: "_id", Value: "k"}}, pipeline, false, false); err != nil {
			t.Fatal(err)
		}
		got = one(t, ctx, be, ns, bson.D{{Key: "_id", Value: "k"}})
		if got["v"] != int32(11) || got["missing"] != "fallback" {
			t.Errorf("pipeline update %v", got)
		}

		doc, err := be.FindOneAndUpdate(ctx, ns, bson.D{{Key: "_id", Value: "k"}}, bson.D{{Key: "$inc", Value: bson.D{{Key: "v", Value: 1}}}}, backend.FindAndModify{ReturnAfter: true, Projection: bson.D{{Key: "v", Value: 1}}})
		if err != nil || doc.Lookup("v").AsInt64() != 12 {
			t.Errorf("find and modify %v %v", doc, err)
		}
		if _, err := doc.LookupErr("kind"); err == nil {
			t.Error("the projection wasn't applied")
		}
		before, err := be.FindOneAndUpdate(ctx, ns, bson.D{{Key: "_id", Value: "k"}}, bson.D{{Key: "$inc", Value: bson.D{{Key: "v", Value: 1}}}}, backend.FindAndModify{})
		if err != nil || before.Lookup("v").AsInt64() != 12 {
			t.Errorf("before %v %v", before, err)
		}
		none, err := be.FindOneAndUpdate(ctx, ns, bson.D{{Key: "_id", Value: "none"}}, bson.D{{Key: "$set", Value: bson.D{{Key: "a", Value: 1}}}}, backend.FindAndModify{})
		if err != nil || none != nil {
			t.Errorf("no match %v %v", none, err)
		}

		replaced, err := be.Replace(ctx, ns, bson.D{{Key: "_id", Value: "k"}}, bson.D{{Key: "only", Value: true}}, false)
		if err != nil || replaced.Modified != 1 {
			t.Errorf("replace %+v %v", replaced, err)
		}
		got = one(t, ctx, be, ns, bson.D{{Key: "_id", Value: "k"}})
		if len(got) != 2 || got["only"] != true {
			t.Errorf("replaced %v", got)
		}
		if result, err := be.Replace(ctx, ns, bson.D{{Key: "_id", Value: "new"}}, bson.D{{Key: "a", Value: 1}}, true); err != nil || result.Upserted != 1 {
			t.Errorf("replace upsert %+v %v", result, err)
		}
		if result, _ := be.Replace(ctx, ns, bson.D{{Key: "_id", Value: "gone"}}, bson.D{{Key: "a", Value: 1}}, false); result.Matched != 0 {
			t.Error("replaced a missing document")
		}
		if n, err := be.Delete(ctx, ns, bson.D{}, false); err != nil || n != 1 {
			t.Errorf("delete one %d %v", n, err)
		}
		if n, err := be.Delete(ctx, ns, bson.D{}, true); err != nil || n != 1 {
			t.Errorf("delete many %d %v", n, err)
		}
	})
}

func TestAggregation(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		seed(t, ctx, be, ns)
		owners := backend.Namespace{Database: ns.Database, Collection: "owners"}
		mustInsert(t, ctx, be, owners, bson.D{{Key: "_id", Value: "a"}, {Key: "owner", Value: "Ada"}})
		raws, err := be.Aggregate(ctx, ns, bson.A{
			bson.D{{Key: "$match", Value: bson.D{{Key: "n", Value: bson.D{{Key: "$type", Value: "number"}}}}}},
			bson.D{{Key: "$unwind", Value: bson.D{{Key: "path", Value: "$tags"}, {Key: "preserveNullAndEmptyArrays", Value: true}}}},
			bson.D{{Key: "$group", Value: bson.D{
				{Key: "_id", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$tags", "none"}}}},
				{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
				{Key: "total", Value: bson.D{{Key: "$sum", Value: "$n"}}},
				{Key: "avg", Value: bson.D{{Key: "$avg", Value: "$n"}}},
				{Key: "names", Value: bson.D{{Key: "$push", Value: "$name"}}},
				{Key: "first", Value: bson.D{{Key: "$first", Value: "$name"}}},
				{Key: "max", Value: bson.D{{Key: "$max", Value: "$n"}}},
			}}},
			bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
			bson.D{{Key: "$project", Value: bson.D{{Key: "count", Value: 1}, {Key: "total", Value: 1}, {Key: "avg", Value: 1}, {Key: "max", Value: 1}, {Key: "label", Value: bson.D{{Key: "$concat", Value: bson.A{"tag-", "$_id"}}}}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(raws) != 3 {
			t.Fatalf("groups %v", raws)
		}
		y := raws[2]
		if y.Lookup("_id").StringValue() != "y" || y.Lookup("count").AsInt64() != 2 || y.Lookup("total").AsFloat64() != 3.5 || y.Lookup("label").StringValue() != "tag-y" {
			t.Errorf("y group %v", y)
		}
		none := raws[0]
		if none.Lookup("_id").StringValue() != "none" || none.Lookup("max").AsInt64() != 10 {
			t.Errorf("none group %v", none)
		}

		raws, err = be.Aggregate(ctx, ns, bson.A{
			bson.D{{Key: "$match", Value: bson.D{{Key: "name", Value: "a"}}}},
			bson.D{{Key: "$lookup", Value: bson.D{{Key: "from", Value: "owners"}, {Key: "localField", Value: "name"}, {Key: "foreignField", Value: "_id"}, {Key: "as", Value: "owners"}}}},
			bson.D{{Key: "$replaceRoot", Value: bson.D{{Key: "newRoot", Value: bson.D{{Key: "owner", Value: bson.D{{Key: "$arrayElemAt", Value: bson.A{"$owners.owner", 0}}}}}}}}},
		})
		if err != nil || len(raws) != 1 || raws[0].Lookup("owner").StringValue() != "Ada" {
			t.Errorf("lookup %v %v", raws, err)
		}
		raws, err = be.Aggregate(ctx, ns, bson.A{
			bson.D{{Key: "$sort", Value: bson.D{{Key: "name", Value: 1}}}},
			bson.D{{Key: "$skip", Value: 1}},
			bson.D{{Key: "$limit", Value: 2}},
			bson.D{{Key: "$addFields", Value: bson.D{{Key: "upper", Value: bson.D{{Key: "$toString", Value: "$name"}}}}}},
			bson.D{{Key: "$unset", Value: bson.A{"tags", "items"}}},
			bson.D{{Key: "$count", Value: "n"}},
		})
		if err != nil || raws[0].Lookup("n").AsInt64() != 2 {
			t.Errorf("count %v %v", raws, err)
		}
		if raws, _ := be.Aggregate(ctx, backend.Namespace{Database: ns.Database, Collection: "missing"}, bson.A{bson.D{{Key: "$count", Value: "n"}}}); len(raws) != 0 {
			t.Errorf("count of nothing %v", raws)
		}
	})
}

func TestIndexesAndCollections(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		mustInsert(t, ctx, be, ns, bson.D{{Key: "email", Value: "a"}}, bson.D{{Key: "email", Value: "a"}})
		err := be.CreateIndex(ctx, ns, bson.D{{Key: "key", Value: bson.D{{Key: "email", Value: 1}}}, {Key: "name", Value: "email_1"}, {Key: "unique", Value: true}})
		if !backend.IsDuplicateKey(err) {
			t.Errorf("a unique index over duplicates: %v", err)
		}
		if _, err := be.Delete(ctx, ns, bson.D{}, false); err != nil {
			t.Fatal(err)
		}
		if err := be.CreateIndex(ctx, ns, bson.D{{Key: "key", Value: bson.D{{Key: "email", Value: 1}}}, {Key: "name", Value: "email_1"}, {Key: "unique", Value: true}}); err != nil {
			t.Fatal(err)
		}
		if err := be.CreateIndex(ctx, ns, bson.D{{Key: "key", Value: bson.D{{Key: "email", Value: 1}}}, {Key: "name", Value: "email_1"}, {Key: "unique", Value: true}}); err != nil {
			t.Errorf("creating the same index again: %v", err)
		}
		if err := be.CreateIndex(ctx, ns, bson.D{{Key: "key", Value: bson.D{{Key: "other", Value: 1}}}, {Key: "name", Value: "email_1"}}); backend.Code(err) != 86 {
			t.Errorf("a conflicting index name: %v", err)
		}
		if _, err := be.Update(ctx, ns, bson.D{}, bson.D{{Key: "$set", Value: bson.D{{Key: "x", Value: 1}}}}, false, false); err != nil {
			t.Fatal(err)
		}
		err = be.Insert(ctx, ns, []bson.D{{{Key: "email", Value: "a"}}})
		if !backend.IsDuplicateKey(err) || backend.Code(err) != backend.DuplicateKeyCode {
			t.Errorf("duplicate insert: %v", err)
		}
		if err := be.DropIndex(ctx, ns, "nope"); backend.Code(err) != 27 {
			t.Errorf("drop a missing index: %v", err)
		}
		if err := be.DropIndex(ctx, ns, "email_1"); err != nil {
			t.Fatal(err)
		}
		indexes, err := be.ListIndexes(ctx, ns)
		if err != nil || len(indexes) != 1 || indexes[0].Name != "_id_" {
			t.Errorf("indexes %v %v", indexes, err)
		}
		if missing, err := be.ListIndexes(ctx, backend.Namespace{Database: ns.Database, Collection: "nope"}); err != nil || len(missing) != 0 {
			t.Errorf("indexes of a missing collection %v %v", missing, err)
		}

		other := backend.Namespace{Database: ns.Database, Collection: "renamed"}
		if err := be.RenameCollection(ctx, ns, other); err != nil {
			t.Fatal(err)
		}
		if err := be.RenameCollection(ctx, ns, other); backend.Code(err) != 26 {
			t.Errorf("renaming a missing collection: %v", err)
		}
		if err := be.CreateCollection(ctx, ns, nil); err != nil {
			t.Fatal(err)
		}
		if err := be.CreateCollection(ctx, ns, nil); err != nil {
			t.Errorf("creating a collection again: %v", err)
		}
		if err := be.CreateCollection(ctx, ns, bson.D{{Key: "capped", Value: true}, {Key: "size", Value: 4096}}); backend.Code(err) != 48 {
			t.Errorf("creating a collection with other options: %v", err)
		}
		if err := be.RenameCollection(ctx, other, ns); backend.Code(err) != 48 {
			t.Errorf("renaming onto a collection: %v", err)
		}
		if err := be.ModifyCollection(ctx, ns, bson.D{{Key: "validator", Value: bson.D{{Key: "a", Value: bson.D{{Key: "$exists", Value: true}}}}}}); err != nil {
			t.Fatal(err)
		}
		infos, err := be.ListCollections(ctx, ns.Database)
		if err != nil || len(infos) != 2 {
			t.Errorf("collections %v %v", infos, err)
		}
		if err := be.DropCollection(ctx, other); err != nil {
			t.Fatal(err)
		}
		if err := be.DropCollection(ctx, other); err != nil {
			t.Errorf("dropping a missing collection: %v", err)
		}
		if err := be.Ping(ctx); err != nil {
			t.Error(err)
		}
	})
}

func TestTransactionsRollBack(t *testing.T) {
	each(t, func(t *testing.T, ctx context.Context, be backend.Backend, ns backend.Namespace) {
		if err := be.CreateCollection(ctx, ns, nil); err != nil {
			t.Fatal(err)
		}
		failed := errors.New("failed")
		err := be.Transaction(ctx, func(ctx context.Context) error {
			if err := be.Insert(ctx, ns, []bson.D{{{Key: "a", Value: 1}}}); err != nil {
				return err
			}
			return be.Transaction(ctx, func(context.Context) error { return failed })
		})
		if backend.Code(err) == 20 {
			t.Skip("the server isn't a replica set")
		}
		if !errors.Is(err, failed) {
			t.Fatalf("transaction %v", err)
		}
		if n, _ := be.Count(ctx, ns, bson.D{}); n != 0 {
			t.Errorf("%d documents after the rollback", n)
		}
	})
}

func TestMemoryOnly(t *testing.T) {
	ctx := t.Context()
	be := memory.New()
	ns := backend.Namespace{Database: "d", Collection: "c"}
	if _, ok := be.Collection(ns); ok {
		t.Error("memory has a driver collection")
	}
	for _, stage := range []string{"$search", "$vectorSearch", "$geoNear", "$bucketAuto"} {
		_, err := be.Aggregate(ctx, ns, bson.A{bson.D{{Key: stage, Value: bson.D{}}}})
		if !errors.Is(err, backend.ErrUnsupported) || !backend.IsSearchNotSupported(err) {
			t.Errorf("%s: %v", stage, err)
		}
	}
	if err := be.Insert(ctx, ns, []bson.D{{{Key: "a", Value: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Find(ctx, ns, bson.D{{Key: "$where", Value: "1"}}, backend.Find{}); !errors.Is(err, backend.ErrUnsupported) {
		t.Errorf("$where: %v", err)
	}
	if err := be.CreateSearchIndex(ctx, ns, "default", "", bson.D{{Key: "mappings", Value: bson.D{}}}); err != nil {
		t.Fatal(err)
	}
	if err := be.CreateSearchIndex(ctx, ns, "default", "search", bson.D{}); backend.Code(err) != 68 {
		t.Errorf("a duplicate search index: %v", err)
	}
	if err := be.UpdateSearchIndex(ctx, ns, "nope", bson.D{}); err == nil {
		t.Error("updated a missing search index")
	}
	if err := be.DropSearchIndex(ctx, ns, "nope"); err == nil {
		t.Error("dropped a missing search index")
	}
	if err := be.DropDatabase(ctx, "d"); err != nil {
		t.Fatal(err)
	}
	if infos, _ := be.ListCollections(ctx, "d"); len(infos) != 0 {
		t.Error("the database survived")
	}
	if err := be.Close(ctx); err != nil {
		t.Error(err)
	}
}
