// Package mongodbtest runs MongoDB code in tests without a server: its
// connections keep their databases in the test process's memory, and run
// the query operators, update operators and aggregation stages that the
// query builder, models, stores and queue write. Commands that need a
// server, such as Atlas Search, return an error wrapping
// mongodb.ErrUnsupported.
//
// Set LARAVEL_GO_MONGODB_TEST_URI to run the same tests on a server
// instead: each test gets a database of its own, dropped when it ends.
package mongodbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/memory"
)

// URIVariable names the environment variable that points the tests at a
// server, such as mongodb://127.0.0.1:27017.
const URIVariable = "LARAVEL_GO_MONGODB_TEST_URI"

// URI returns the server tests run on, or "" for memory.
func URI() string {
	return os.Getenv(URIVariable)
}

// Memory returns a configure function for mongodb.New that keeps the
// databases of every configured connection in memory:
//
//	laraveltest.New(t, laravel.Options{
//		Packages: []laravel.Package{mongodb.New(mongodbtest.Memory())},
//	})
func Memory() func(cfg *mongodb.Config) {
	return func(cfg *mongodb.Config) {
		for name, conn := range cfg.Connections {
			conn.Backend = memory.New()
			cfg.Connections[name] = conn
		}
	}
}

// Database returns a configure function for mongodb.New that keeps the
// test's databases in memory, or, when LARAVEL_GO_MONGODB_TEST_URI is set,
// gives every configured connection a fresh database on that server and
// drops it when the test ends.
func Database(t testing.TB) func(cfg *mongodb.Config) {
	t.Helper()
	uri := URI()
	if uri == "" {
		return Memory()
	}

	return func(cfg *mongodb.Config) {
		for name := range cfg.Connections {
			conn := mongodb.ConnectionConfig{URI: uri, Database: databaseName()}
			cfg.Connections[name] = conn
			drop(t, name, conn)
		}
	}
}

// Connect returns a connection for the test: in memory, or on a fresh
// database of LARAVEL_GO_MONGODB_TEST_URI's server. Pass it to queries
// with mongodb.WithConnection.
func Connect(t testing.TB) *mongodb.Connection {
	t.Helper()
	cfg := mongodb.ConnectionConfig{Backend: memory.New()}
	if uri := URI(); uri != "" {
		cfg = mongodb.ConnectionConfig{URI: uri, Database: databaseName()}
		drop(t, mongodb.DefaultConnection, cfg)
	}
	conn, err := mongodb.Connect(mongodb.DefaultConnection, cfg)
	if err != nil {
		t.Fatalf("mongodbtest: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	return conn
}

// Context returns a context whose queries run on a connection from
// [Connect].
func Context(t testing.TB) context.Context {
	t.Helper()

	return mongodb.WithConnection(t.Context(), Connect(t))
}

func databaseName() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)

	return "laravel_go_test_" + hex.EncodeToString(b)
}

// drop drops the connection's database when the test ends.
func drop(t testing.TB, name string, cfg mongodb.ConnectionConfig) {
	t.Cleanup(func() {
		conn, err := mongodb.Connect(name, cfg)
		if err != nil {
			return
		}
		ctx := context.Background()
		_ = conn.Backend().DropDatabase(ctx, conn.DatabaseName())
		_ = conn.Close(ctx)
	})
}
