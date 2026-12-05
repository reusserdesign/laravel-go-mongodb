// Package mongodb is MongoDB for Laravel for Go, after Laravel MongoDB
// (mongodb/laravel-mongodb): connections configured from the environment,
// a fluent query builder that writes MongoDB queries, aggregation
// pipelines and Atlas Search, plus a cache store, a session store, a queue
// driver, a search engine, and migrations. Package document adds models,
// and package schema adds collections and indexes.
//
// Install the package in bootstrap/app.go:
//
//	Packages: []laravel.Package{mongodb.New()},
//
// then query a collection of the default connection:
//
//	users, err := mongodb.Table("users").WhereGt("votes", 100).Get[bson.M](ctx)
package mongodb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	laravel "go.laravel.com"
	"go.laravel.com/queue"
)

// Mongo is the package and the service that holds its connections.
// Install it with laravel.Options.Packages, and reach it with [From].
type Mongo struct {
	configure []func(cfg *Config)
	cfg       Config

	mu          sync.Mutex
	connections map[string]*Connection
}

// New returns the package. Each configure function changes the settings
// that the package read from the environment:
//
//	mongodb.New(func(cfg *mongodb.Config) {
//		cfg.Connections["archive"] = mongodb.ConnectionConfig{URI: os.Getenv("ARCHIVE_MONGODB_URI")}
//	})
func New(configure ...func(cfg *Config)) *Mongo {
	return &Mongo{configure: configure}
}

// From returns the Mongo that ctx's application installed. It panics when
// the application didn't install the package.
func From(ctx context.Context) *Mongo {
	return laravel.ServicesOf[*Mongo](ctx)
}

// lookup returns ctx's Mongo, or an error that says to install it.
func lookup(ctx context.Context) (m *Mongo, err error) {
	defer func() {
		if recover() != nil {
			m, err = nil, errors.New("mongodb: the context carries no application with the mongodb package: add mongodb.New() to laravel.Options.Packages, or pass a context from mongodb.WithConnection")
		}
	}()

	return From(ctx), nil
}

// Register installs the package in an application: its connections, the
// mongodb cache store, session store, queue connection and search engine,
// and the mongodb:migrate and mongodb:migrate:status commands.
func (m *Mongo) Register(app *laravel.Registrar) error {
	cfg := readConfig(app.Env(), app.Config())
	for _, change := range m.configure {
		change(&cfg)
	}
	if err := m.setup(cfg); err != nil {
		return err
	}
	app.Services(m)
	app.CacheStore("mongodb", m.CacheStore())
	app.SessionStore("mongodb", m.SessionStore(app.Config().Session.Lifetime))
	app.QueueConnection("mongodb", queue.Connection{Driver: m.QueueDriver(), Queue: cfg.Queue.Queue})
	app.SearchEngine("mongodb", m.SearchEngine())
	app.Commands(&migrateCommand{m: m}, &migrateStatusCommand{m: m})

	return nil
}

// setup opens the configured connections lazily and checks them.
func (m *Mongo) setup(cfg Config) error {
	if cfg.Default == "" {
		cfg.Default = DefaultConnection
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cfg
	m.connections = map[string]*Connection{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Connections)) {
		conn := newConnection(name, cfg.Connections[name])
		if conn.err != nil {
			return conn.err
		}
		m.connections[name] = conn
	}
	if _, ok := m.connections[cfg.Default]; !ok {
		return fmt.Errorf("mongodb: MONGODB_CONNECTION names %s, but there is no connection with that name", cfg.Default)
	}

	return nil
}

// Config returns the package's settings.
func (m *Mongo) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.cfg
}

// Connection returns the named connection, or the default one when name
// is empty.
func (m *Mongo) Connection(name string) (*Connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if name == "" {
		name = m.cfg.Default
	}
	conn, ok := m.connections[name]
	if !ok {
		return nil, fmt.Errorf("mongodb: there is no connection named %s: add it to Config.Connections", name)
	}

	return conn, nil
}

// Close disconnects every connection.
func (m *Mongo) Close(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, conn := range m.connections {
		errs = append(errs, conn.Close(ctx))
	}

	return errors.Join(errs...)
}
