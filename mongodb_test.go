package mongodb_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
	"github.com/reusserdesign/laravel-go-mongodb/schema"
)

func startup(env map[string]string, configure ...func(cfg *mongodb.Config)) error {
	app, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(env),
		Packages: []laravel.Package{mongodb.New(configure...)},
	})
	if err == nil {
		_ = app.Close()
	}

	return err
}

func TestConnectionsFromTheEnvironment(t *testing.T) {
	client := newApp(t, nil, laraveltest.Env(map[string]string{
		"MONGODB_URI": "mongodb://127.0.0.1:27017/shop",
	}))
	m := mongodb.From(client.Context())
	conn, err := m.Connection("")
	if err != nil || conn.Name() != "mongodb" {
		t.Fatalf("default %v, %v", conn, err)
	}
	if _, err := m.Connection("missing"); err == nil {
		t.Error("a missing connection was found")
	}
	if m.Config().Queue.Collection != "jobs" || m.Config().Cache.Collection != "cache" || m.Config().Session.Collection != "sessions" {
		t.Errorf("config %+v", m.Config())
	}

	got, err := mongodb.Connect("x", mongodb.ConnectionConfig{URI: "mongodb://127.0.0.1:27017/shop?retryWrites=true"})
	if err != nil || got.DatabaseName() != "shop" {
		t.Errorf("database from the URI %v, %v", got, err)
	}
	got, _ = mongodb.Connect("x", mongodb.ConnectionConfig{URI: "mongodb://127.0.0.1:27017/shop", Database: "other"})
	if got.DatabaseName() != "other" {
		t.Errorf("MONGODB_DATABASE didn't win: %s", got.DatabaseName())
	}
}

func TestStartupChecks(t *testing.T) {
	if err := startup(map[string]string{"MONGODB_URI": "mongodb://127.0.0.1:27017"}); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Errorf("a URI without a database: %v", err)
	}
	if err := startup(map[string]string{"MONGODB_CONNECTION": "archive"}); err == nil || !strings.Contains(err.Error(), "archive") {
		t.Errorf("a missing default connection: %v", err)
	}
	if err := startup(map[string]string{"MONGODB_CACHE_LOCK_LOTTERY": "5,2"}); err == nil {
		t.Error("a lottery with a chance above its total was accepted")
	}
	if err := startup(map[string]string{"MONGODB_CACHE_LOCK_LOTTERY": "nope"}); err == nil {
		t.Error("a malformed lottery was accepted")
	}
	if err := startup(nil, func(cfg *mongodb.Config) {
		cfg.Connections["archive"] = mongodb.ConnectionConfig{URI: "mongodb://127.0.0.1/archive"}
		cfg.Default = "archive"
	}); err != nil {
		t.Errorf("a named default connection: %v", err)
	}
	if err := startup(nil); err != nil {
		t.Errorf("an application without MONGODB_URI should start: %v", err)
	}
}

func TestAConnectionWithoutAURIFailsOnUse(t *testing.T) {
	conn, err := mongodb.Connect("empty", mongodb.ConnectionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := mongodb.WithConnection(t.Context(), conn)
	if _, err := mongodb.Table("x").Count(ctx); err == nil || !strings.Contains(err.Error(), "MONGODB_URI") {
		t.Errorf("count: %v", err)
	}
	if _, err := conn.Client(); err == nil {
		t.Error("a client without a URI")
	}
}

func TestNamedConnections(t *testing.T) {
	client := newApp(t, func(cfg *mongodb.Config) {
		cfg.Connections["archive"] = mongodb.ConnectionConfig{}
	})
	ctx := client.Context()
	if err := mongodb.Table("events").Connection("archive").Insert(ctx, bson.M{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("events").Count(ctx); n != 0 {
		t.Errorf("the default connection holds %d archived events", n)
	}
	if n, _ := mongodb.Table("events").Count(mongodb.Using(ctx, "archive")); n != 1 {
		t.Errorf("the archive holds %d events", n)
	}
	archive, _ := mongodb.ConnectionFrom(ctx, "archive")
	if n, _ := archive.Table("events").Count(ctx); n != 1 {
		t.Errorf("Connection.Table sees %d events", n)
	}
	if n, _ := mongodb.Collection("events").On(archive).Count(ctx); n != 1 {
		t.Errorf("On sees %d events", n)
	}
	if err := archive.Ping(ctx); err != nil {
		t.Errorf("ping: %v", err)
	}
}

func TestTransactions(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	if err := schema.Create(ctx, "accounts", nil); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("rolled back")
	err := mongodb.Transaction(ctx, func(ctx context.Context) error {
		if err := mongodb.Table("accounts").Insert(ctx, bson.M{"name": "a"}); err != nil {
			return err
		}
		return failed
	})
	if mongodbtest.URI() != "" && mongodb.ErrorCode(err) == 20 {
		t.Skip("the server isn't a replica set")
	}
	if !errors.Is(err, failed) {
		t.Fatalf("transaction: %v", err)
	}
	if n, _ := mongodb.Table("accounts").Count(ctx); n != 0 {
		t.Errorf("the rolled back insert left %d documents", n)
	}
	err = mongodb.Transaction(ctx, func(ctx context.Context) error {
		return mongodb.Transaction(ctx, func(ctx context.Context) error {
			return mongodb.Table("accounts").Insert(ctx, bson.M{"name": "b"})
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("accounts").Count(ctx); n != 1 {
		t.Errorf("the committed insert left %d documents", n)
	}
}

func migrations(log *[]string) []mongodb.Migration {
	return []mongodb.Migration{
		{Name: "2026_12_04_000002_add_index", Run: func(ctx context.Context) error {
			*log = append(*log, "index")
			return schema.Table(ctx, "users", func(c *schema.Blueprint) { c.Unique("email") })
		}},
		{Name: "2026_12_04_000001_create_users", Run: func(ctx context.Context) error {
			*log = append(*log, "create")
			return schema.Create(ctx, "users", nil)
		}},
	}
}

func TestMigrator(t *testing.T) {
	ctx := mongodbtest.Context(t)
	conn, err := mongodb.ConnectionFrom(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	migrator := mongodb.Migrator{Connection: conn, Migrations: migrations(&log)}
	ran, err := migrator.Migrate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "2026_12_04_000001_create_users,2026_12_04_000002_add_index" || strings.Join(log, ",") != "create,index" {
		t.Errorf("ran %v, log %v", ran, log)
	}
	if again, err := migrator.Migrate(ctx); err != nil || len(again) != 0 {
		t.Errorf("second run %v, %v", again, err)
	}
	failing := errors.New("boom")
	migrator.Migrations = append(migrator.Migrations, mongodb.Migration{Name: "2026_12_05_000001_fail", Run: func(context.Context) error { return failing }})
	if _, err := migrator.Migrate(ctx); !errors.Is(err, failing) {
		t.Errorf("failing migration: %v", err)
	}
	migrator.Migrations[2].Run = func(context.Context) error { return nil }
	if ran, err := migrator.Migrate(ctx); err != nil || len(ran) != 1 {
		t.Errorf("fixed migration %v, %v", ran, err)
	}
	batches, err := migrator.Ran(ctx)
	if err != nil || batches["2026_12_04_000001_create_users"] != 1 || batches["2026_12_05_000001_fail"] != 2 {
		t.Errorf("batches %v, %v", batches, err)
	}
	for name, broken := range map[string][]mongodb.Migration{
		"no name":   {{Run: func(context.Context) error { return nil }}},
		"no run":    {{Name: "a"}},
		"duplicate": {{Name: "a", Run: func(context.Context) error { return nil }}, {Name: "a", Run: func(context.Context) error { return nil }}},
	} {
		if _, err := (mongodb.Migrator{Connection: conn, Migrations: broken}).Migrate(ctx); err == nil {
			t.Errorf("%s: migrated", name)
		}
	}
}

func TestMigrateCommands(t *testing.T) {
	var log []string
	client := newApp(t, func(cfg *mongodb.Config) { cfg.Migrations = migrations(&log) })
	client.Command("mongodb:migrate:status").AssertSuccessful().AssertOutputContains("Pending")
	client.Command("mongodb:migrate").AssertSuccessful().AssertErrorOutputContains("Ran 2 migration(s).")
	client.Command("mongodb:migrate").AssertSuccessful().AssertErrorOutputContains("Nothing to migrate.")
	client.Command("mongodb:migrate:status").AssertSuccessful().AssertOutputContains("Ran (batch 1)")
	client.Command("mongodb:migrate --database=missing").AssertFailed()
	if has, _ := schema.HasIndex(client.Context(), "users", "email"); !has {
		t.Error("the migration didn't run")
	}
	empty := newApp(t, nil)
	empty.Command("mongodb:migrate:status").AssertSuccessful().AssertErrorOutputContains("No migrations found.")
}
