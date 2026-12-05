package mongodbtest_test

import (
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
)

func TestEachConnectionGetsItsOwnDatabase(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{mongodb.New(func(cfg *mongodb.Config) {
			cfg.Connections["archive"] = mongodb.ConnectionConfig{}
		}, mongodbtest.Database(t))},
	})
	ctx := client.Context()
	if err := mongodb.Table("events").Insert(ctx, bson.M{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("events").Connection("archive").Count(ctx); n != 0 {
		t.Errorf("the archive sees %d events of the default connection", n)
	}
}

func TestMemoryKeepsNothingBetweenTests(t *testing.T) {
	for range 2 {
		ctx := mongodbtest.Context(t)
		if n, _ := mongodb.Table("events").Count(ctx); n != 0 {
			t.Fatalf("a fresh connection sees %d events", n)
		}
		if err := mongodb.Table("events").Insert(ctx, bson.M{"n": 1}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryConfiguresEveryConnection(t *testing.T) {
	cfg := mongodb.Config{Connections: map[string]mongodb.ConnectionConfig{"a": {}, "b": {URI: "mongodb://example.com/x"}}}
	mongodbtest.Memory()(&cfg)
	for name, conn := range cfg.Connections {
		if conn.Backend == nil {
			t.Errorf("%s has no in-memory backend", name)
		}
	}
	conn := mongodbtest.Connect(t)
	if _, err := conn.Client(); err == nil && mongodbtest.URI() == "" {
		t.Error("an in-memory connection has a driver client")
	}
}
