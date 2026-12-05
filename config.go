package mongodb

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// DefaultConnection is the name of the connection that MONGODB_URI
// configures, which queries use unless they name another.
const DefaultConnection = "mongodb"

// Config is the package's settings. New reads them from the environment,
// then hands them to each configure function.
type Config struct {
	// Default names the connection queries use when they don't name one.
	// MONGODB_CONNECTION sets it, and it is mongodb unless set.
	Default string
	// Connections are the named connections. MONGODB_URI and
	// MONGODB_DATABASE configure the one named mongodb; add others in code.
	Connections map[string]ConnectionConfig

	// Cache configures the mongodb cache store, which CACHE_STORE=mongodb
	// selects.
	Cache CacheConfig
	// Session configures the mongodb session store, which
	// SESSION_DRIVER=mongodb selects.
	Session SessionConfig
	// Queue configures the mongodb queue connection.
	Queue QueueConfig
	// Search configures the mongodb search engine, which
	// SEARCH_ENGINE=mongodb selects.
	Search SearchConfig

	// Migrations are the migrations mongodb:migrate runs, in name order.
	Migrations []Migration
	// MigrationsCollection keeps which migrations ran.
	// MONGODB_MIGRATIONS_COLLECTION sets it, and it is migrations unless
	// set.
	MigrationsCollection string
}

// ConnectionConfig configures one connection.
type ConnectionConfig struct {
	// URI is the connection string, such as
	// mongodb://127.0.0.1:27017/laravel or mongodb+srv://… for Atlas.
	URI string
	// Database is the database the connection's collections are in. It's
	// the URI's path unless set.
	Database string
	// Options are more client options, applied after the URI's, such as a
	// server API version or auto encryption.
	Options []*options.ClientOptions
	// Client is a client the application connected itself, used in place
	// of URI and Options.
	Client *mongo.Client
	// Backend runs the connection's commands in place of a server. Leave
	// it nil: package mongodbtest sets it to keep databases in memory.
	Backend backend.Backend
}

// CacheConfig configures the cache store and its locks.
type CacheConfig struct {
	// Connection names the connection that keeps cached values.
	// MONGODB_CACHE_CONNECTION sets it, and it is the default connection
	// unless set.
	Connection string
	// Collection keeps cached values. DB_CACHE_TABLE sets it, and it is
	// cache unless set.
	Collection string
	// LockConnection names the connection that keeps locks.
	// MONGODB_CACHE_LOCK_CONNECTION sets it, and it is Connection unless
	// set.
	LockConnection string
	// LockCollection keeps locks. DB_CACHE_LOCK_TABLE sets it, and it is
	// cache_locks unless set.
	LockCollection string
	// LockLottery is the chance that acquiring a lock deletes the expired
	// ones, as chance in total. MONGODB_CACHE_LOCK_LOTTERY sets it, and it
	// is 2,100 unless set; 0,100 turns the sweep off.
	LockLottery [2]int
}

// SessionConfig configures the session store.
type SessionConfig struct {
	// Connection names the connection that keeps sessions.
	// SESSION_CONNECTION sets it, and it is the default connection unless
	// set.
	Connection string
	// Collection keeps sessions. SESSION_TABLE sets it, and it is sessions
	// unless set.
	Collection string
}

// QueueConfig configures the queue connection.
type QueueConfig struct {
	// Connection names the connection that keeps jobs.
	// MONGODB_QUEUE_CONNECTION sets it, and it is the default connection
	// unless set.
	Connection string
	// Collection keeps jobs. MONGODB_QUEUE_COLLECTION sets it, and it is
	// jobs unless set.
	Collection string
	// Queue is the queue jobs go on when they don't name one.
	// MONGODB_QUEUE sets it, and it is default unless set.
	Queue string
}

// SearchConfig configures the Atlas Search engine.
type SearchConfig struct {
	// Connection names the connection whose database holds the search
	// collections. MONGODB_SEARCH_CONNECTION sets it, and it is the default
	// connection unless set.
	Connection string
	// IndexDefinitions are Atlas Search index definitions by index name,
	// in place of the dynamic mapping the engine derives from the model's
	// search tags. Each needs a mappings key.
	IndexDefinitions map[string]bson.D
}

func readConfig(env *config.Env, cfg *config.Config) Config {
	return Config{
		Default: env.String("MONGODB_CONNECTION", DefaultConnection),
		Connections: map[string]ConnectionConfig{
			DefaultConnection: {
				URI:      env.String("MONGODB_URI", ""),
				Database: env.String("MONGODB_DATABASE", ""),
			},
		},
		Cache: CacheConfig{
			Connection:     env.String("MONGODB_CACHE_CONNECTION", ""),
			Collection:     cfg.Cache.Table,
			LockConnection: env.String("MONGODB_CACHE_LOCK_CONNECTION", ""),
			LockCollection: cfg.Cache.LockTable,
			LockLottery:    env.Value("MONGODB_CACHE_LOCK_LOTTERY", [2]int{2, 100}, parseLottery),
		},
		Session: SessionConfig{
			Connection: cfg.Session.Connection,
			Collection: cfg.Session.Table,
		},
		Queue: QueueConfig{
			Connection: env.String("MONGODB_QUEUE_CONNECTION", ""),
			Collection: env.String("MONGODB_QUEUE_COLLECTION", "jobs"),
			Queue:      env.String("MONGODB_QUEUE", "default"),
		},
		Search: SearchConfig{
			Connection: env.String("MONGODB_SEARCH_CONNECTION", ""),
		},
		MigrationsCollection: env.String("MONGODB_MIGRATIONS_COLLECTION", "migrations"),
	}
}

func parseLottery(s string) ([2]int, error) {
	chance, total, ok := strings.Cut(s, ",")
	if !ok {
		return [2]int{}, fmt.Errorf("give it as chance,total, such as 2,100")
	}
	a, err1 := strconv.Atoi(strings.TrimSpace(chance))
	b, err2 := strconv.Atoi(strings.TrimSpace(total))
	if err1 != nil || err2 != nil || a < 0 || b <= 0 || a > b {
		return [2]int{}, fmt.Errorf("give it as chance,total with 0 <= chance <= total, such as 2,100")
	}

	return [2]int{a, b}, nil
}

// databaseFromURI returns the database in the path of a connection string,
// as Laravel MongoDB reads it when no database is configured.
func databaseFromURI(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}

	return strings.TrimPrefix(u.Path, "/")
}
