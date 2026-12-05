package mongodb

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
	"github.com/reusserdesign/laravel-go-mongodb/internal/driver"
)

// Connection is a named connection to a MongoDB database, as Laravel
// MongoDB's Connection is. It connects on first use. A Connection is safe
// for concurrent use.
type Connection struct {
	name     string
	database string
	backend  backend.Backend
	driver   *driver.Backend
	err      error
}

// Connect returns a connection configured by cfg, for use outside an
// application, such as in a script. Close it when done.
func Connect(name string, cfg ConnectionConfig) (*Connection, error) {
	conn := newConnection(name, cfg)

	return conn, conn.err
}

func newConnection(name string, cfg ConnectionConfig) *Connection {
	conn := &Connection{name: name, database: cfg.Database}
	if conn.database == "" {
		conn.database = databaseFromURI(cfg.URI)
	}
	switch {
	case cfg.Backend != nil:
		conn.backend = cfg.Backend
	case cfg.Client != nil:
		conn.driver = driver.NewFromClient(cfg.Client)
		conn.backend = conn.driver
	default:
		conn.driver = driver.New(cfg.URI, cfg.Options...)
		conn.backend = conn.driver
	}
	if conn.database == "" && (cfg.URI != "" || cfg.Client != nil) {
		conn.err = fmt.Errorf("mongodb: the connection %s has no database: put it in the URI's path, such as mongodb://127.0.0.1:27017/laravel, or set MONGODB_DATABASE", name)
	}
	if conn.database == "" {
		conn.database = "laravel"
	}

	return conn
}

// Name returns the connection's name, such as mongodb.
func (c *Connection) Name() string { return c.name }

// DatabaseName returns the name of the connection's database.
func (c *Connection) DatabaseName() string { return c.database }

// Table starts a query on the collection, as DB::connection('mongodb')
// ->table() does.
func (c *Connection) Table(collection string) *Query {
	return &Query{conn: c, collection: collection}
}

// Collection is Table.
func (c *Connection) Collection(collection string) *Query {
	return c.Table(collection)
}

// Client returns the driver's client, connecting on first use. A
// connection without a server, such as mongodbtest's, has none.
func (c *Connection) Client() (*mongo.Client, error) {
	if c.driver == nil {
		return nil, errors.New("mongodb: the connection " + c.name + " has no driver client: it keeps its databases in memory")
	}

	return c.driver.Client()
}

// Database returns the driver's database.
func (c *Connection) Database() (*mongo.Database, error) {
	client, err := c.Client()
	if err != nil {
		return nil, err
	}

	return client.Database(c.database), nil
}

// DriverCollection returns the driver's collection, for commands the query
// builder doesn't write.
func (c *Connection) DriverCollection(name string) (*mongo.Collection, error) {
	db, err := c.Database()
	if err != nil {
		return nil, err
	}

	return db.Collection(name), nil
}

// Backend returns what runs the connection's commands. It's for the
// packages of this module; applications use the query builder.
func (c *Connection) Backend() backend.Backend { return c.backend }

// Namespace returns the namespace of a collection in the connection's
// database.
func (c *Connection) namespace(collection string) backend.Namespace {
	return backend.Namespace{Database: c.database, Collection: collection}
}

// Ping checks that the server answers.
func (c *Connection) Ping(ctx context.Context) error {
	if c.err != nil {
		return c.err
	}

	return c.backend.Ping(ctx)
}

// Transaction runs fn in a transaction and commits it when fn returns nil.
// The queries fn runs with the ctx it receives join the transaction, and a
// transaction inside another joins the outer one. Transactions need a
// replica set or a sharded cluster.
func (c *Connection) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if c.err != nil {
		return c.err
	}

	return c.backend.Transaction(ctx, fn)
}

// Close disconnects the connection's client.
func (c *Connection) Close(ctx context.Context) error {
	return c.backend.Close(ctx)
}

type connectionKey struct{}

type selected struct {
	conn *Connection
	name string
}

// WithConnection returns a context whose queries run on conn when they
// don't name a connection, such as for a script that called [Connect].
func WithConnection(ctx context.Context, conn *Connection) context.Context {
	return context.WithValue(ctx, connectionKey{}, selected{conn: conn})
}

// Using returns a context whose queries run on the named connection when
// they don't name one, as DB::connection('name') does for a block of
// work.
func Using(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, connectionKey{}, selected{name: name})
}

// ConnectionFrom returns the connection named name of ctx's application,
// or the default connection when name is empty.
func ConnectionFrom(ctx context.Context, name string) (*Connection, error) {
	if name == "" {
		if s, ok := ctx.Value(connectionKey{}).(selected); ok {
			if s.conn != nil {
				return s.conn, nil
			}
			name = s.name
		}
	}
	m, err := lookup(ctx)
	if err != nil {
		return nil, err
	}

	return m.Connection(name)
}

// Transaction runs fn in a transaction on ctx's default connection. See
// [Connection.Transaction].
func Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	conn, err := ConnectionFrom(ctx, "")
	if err != nil {
		return err
	}

	return conn.Transaction(ctx, fn)
}

// Table starts a query on a collection of ctx's default connection, which
// the query finds when it runs:
//
//	users, err := mongodb.Table("users").WhereGt("votes", 100).Get[bson.M](ctx)
func Table(collection string) *Query {
	return &Query{collection: collection}
}

// Collection is Table.
func Collection(collection string) *Query {
	return Table(collection)
}
