// Package driver runs a connection's commands on a MongoDB server through
// the official Go driver.
package driver

import (
	"context"
	"errors"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// Backend is a [backend.Backend] on a MongoDB deployment. It connects on
// first use, so an unreachable server doesn't stop an application from
// starting.
type Backend struct {
	uri     string
	options []*options.ClientOptions

	mu     sync.Mutex
	client *mongo.Client
	err    error
}

// New returns a backend for the deployment at uri. Later options override
// the URI's settings.
func New(uri string, opts ...*options.ClientOptions) *Backend {
	return &Backend{uri: uri, options: opts}
}

// NewFromClient returns a backend on a client the application connected
// itself.
func NewFromClient(client *mongo.Client) *Backend {
	return &Backend{client: client}
}

// Client returns the driver's client, connecting it on first use.
func (b *Backend) Client() (*mongo.Client, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil || b.err != nil {
		return b.client, b.err
	}
	if b.uri == "" {
		b.err = errors.New("mongodb: the connection has no URI: set MONGODB_URI, such as mongodb://127.0.0.1:27017/laravel")
		return nil, b.err
	}
	opts := append([]*options.ClientOptions{options.Client().ApplyURI(b.uri)}, b.options...)
	b.client, b.err = mongo.Connect(opts...)

	return b.client, b.err
}

func (b *Backend) collection(ns backend.Namespace) (*mongo.Collection, error) {
	client, err := b.Client()
	if err != nil {
		return nil, err
	}

	return client.Database(ns.Database).Collection(ns.Collection), nil
}

func (b *Backend) database(name string) (*mongo.Database, error) {
	client, err := b.Client()
	if err != nil {
		return nil, err
	}

	return client.Database(name), nil
}

func all(ctx context.Context, cursor *mongo.Cursor, err error) ([]bson.Raw, error) {
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	docs := []bson.Raw{}
	for cursor.Next(ctx) {
		docs = append(docs, append(bson.Raw(nil), cursor.Current...))
	}

	return docs, cursor.Err()
}

// Find runs a find command.
func (b *Backend) Find(ctx context.Context, ns backend.Namespace, filter bson.D, opts backend.Find) ([]bson.Raw, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	find := options.Find()
	if opts.Sort != nil {
		find.SetSort(opts.Sort)
	}
	if opts.Skip > 0 {
		find.SetSkip(opts.Skip)
	}
	if opts.Limit > 0 {
		find.SetLimit(opts.Limit)
	}
	if opts.Projection != nil {
		find.SetProjection(opts.Projection)
	}
	if opts.Hint != nil {
		find.SetHint(opts.Hint)
	}
	cursor, err := coll.Find(ctx, orEmpty(filter), find)

	return all(ctx, cursor, err)
}

// Aggregate runs an aggregation pipeline.
func (b *Backend) Aggregate(ctx context.Context, ns backend.Namespace, pipeline bson.A) ([]bson.Raw, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	if pipeline == nil {
		pipeline = bson.A{}
	}
	cursor, err := coll.Aggregate(ctx, pipeline)

	return all(ctx, cursor, err)
}

// Count counts the matching documents.
func (b *Backend) Count(ctx context.Context, ns backend.Namespace, filter bson.D) (int64, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return 0, err
	}

	return coll.CountDocuments(ctx, orEmpty(filter))
}

// Distinct returns the distinct values of field.
func (b *Backend) Distinct(ctx context.Context, ns backend.Namespace, field string, filter bson.D) ([]bson.RawValue, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	array, err := coll.Distinct(ctx, field, orEmpty(filter)).Raw()
	if err != nil {
		return nil, err
	}

	return array.Values()
}

// Insert inserts documents.
func (b *Backend) Insert(ctx context.Context, ns backend.Namespace, documents []bson.D) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}
	if len(documents) == 1 {
		_, err = coll.InsertOne(ctx, documents[0])
		return err
	}
	_, err = coll.InsertMany(ctx, documents)

	return err
}

// Update updates the first or every matching document.
func (b *Backend) Update(ctx context.Context, ns backend.Namespace, filter bson.D, update any, many, upsert bool) (backend.UpdateResult, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return backend.UpdateResult{}, err
	}
	var result *mongo.UpdateResult
	if many {
		result, err = coll.UpdateMany(ctx, orEmpty(filter), update, options.UpdateMany().SetUpsert(upsert))
	} else {
		result, err = coll.UpdateOne(ctx, orEmpty(filter), update, options.UpdateOne().SetUpsert(upsert))
	}

	return updated(result, err)
}

// Replace replaces the first matching document.
func (b *Backend) Replace(ctx context.Context, ns backend.Namespace, filter bson.D, document bson.D, upsert bool) (backend.UpdateResult, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return backend.UpdateResult{}, err
	}

	return updated(coll.ReplaceOne(ctx, orEmpty(filter), document, options.Replace().SetUpsert(upsert)))
}

func updated(result *mongo.UpdateResult, err error) (backend.UpdateResult, error) {
	if err != nil || result == nil {
		return backend.UpdateResult{}, err
	}

	return backend.UpdateResult{
		Matched:    result.MatchedCount,
		Modified:   result.ModifiedCount,
		Upserted:   result.UpsertedCount,
		UpsertedID: result.UpsertedID,
	}, nil
}

// FindOneAndUpdate updates and returns one document.
func (b *Backend) FindOneAndUpdate(ctx context.Context, ns backend.Namespace, filter bson.D, update any, opts backend.FindAndModify) (bson.Raw, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	o := options.FindOneAndUpdate().SetUpsert(opts.Upsert)
	if opts.Sort != nil {
		o.SetSort(opts.Sort)
	}
	if opts.Projection != nil {
		o.SetProjection(opts.Projection)
	}
	if opts.ReturnAfter {
		o.SetReturnDocument(options.After)
	}
	raw, err := coll.FindOneAndUpdate(ctx, orEmpty(filter), update, o).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}

	return raw, err
}

// Delete deletes the first or every matching document.
func (b *Backend) Delete(ctx context.Context, ns backend.Namespace, filter bson.D, many bool) (int64, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return 0, err
	}
	var result *mongo.DeleteResult
	if many {
		result, err = coll.DeleteMany(ctx, orEmpty(filter))
	} else {
		result, err = coll.DeleteOne(ctx, orEmpty(filter))
	}
	if err != nil {
		return 0, err
	}

	return result.DeletedCount, nil
}

// CreateCollection creates a collection with the options create takes.
func (b *Backend) CreateCollection(ctx context.Context, ns backend.Namespace, opts bson.D) error {
	db, err := b.database(ns.Database)
	if err != nil {
		return err
	}
	command := append(bson.D{{Key: "create", Value: ns.Collection}}, opts...)

	return db.RunCommand(ctx, command).Err()
}

// DropCollection drops a collection. A missing collection isn't an error.
func (b *Backend) DropCollection(ctx context.Context, ns backend.Namespace) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}

	return coll.Drop(ctx)
}

// RenameCollection renames a collection.
func (b *Backend) RenameCollection(ctx context.Context, from, to backend.Namespace) error {
	admin, err := b.database("admin")
	if err != nil {
		return err
	}

	return admin.RunCommand(ctx, bson.D{
		{Key: "renameCollection", Value: from.String()},
		{Key: "to", Value: to.String()},
	}).Err()
}

// ListCollections lists the database's collections and views.
func (b *Backend) ListCollections(ctx context.Context, database string) ([]backend.CollectionInfo, error) {
	db, err := b.database(database)
	if err != nil {
		return nil, err
	}
	cursor, err := db.ListCollections(ctx, bson.D{})
	docs, err := all(ctx, cursor, err)
	if err != nil {
		return nil, err
	}
	infos := make([]backend.CollectionInfo, 0, len(docs))
	for _, doc := range docs {
		info := backend.CollectionInfo{
			Name: doc.Lookup("name").StringValue(),
			Type: doc.Lookup("type").StringValue(),
		}
		if options, ok := doc.Lookup("options").DocumentOK(); ok {
			info.Options = options
		}
		infos = append(infos, info)
	}

	return infos, nil
}

// ModifyCollection runs collMod.
func (b *Backend) ModifyCollection(ctx context.Context, ns backend.Namespace, opts bson.D) error {
	db, err := b.database(ns.Database)
	if err != nil {
		return err
	}

	return db.RunCommand(ctx, append(bson.D{{Key: "collMod", Value: ns.Collection}}, opts...)).Err()
}

// DropDatabase drops a database.
func (b *Backend) DropDatabase(ctx context.Context, database string) error {
	db, err := b.database(database)
	if err != nil {
		return err
	}

	return db.Drop(ctx)
}

// CreateIndex runs createIndexes with one index.
func (b *Backend) CreateIndex(ctx context.Context, ns backend.Namespace, spec bson.D) error {
	db, err := b.database(ns.Database)
	if err != nil {
		return err
	}

	return db.RunCommand(ctx, bson.D{
		{Key: "createIndexes", Value: ns.Collection},
		{Key: "indexes", Value: bson.A{spec}},
	}).Err()
}

// DropIndex drops the named index.
func (b *Backend) DropIndex(ctx context.Context, ns backend.Namespace, name string) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}

	return coll.Indexes().DropOne(ctx, name)
}

// ListIndexes lists a collection's indexes. A missing collection has none.
func (b *Backend) ListIndexes(ctx context.Context, ns backend.Namespace) ([]backend.IndexInfo, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	cursor, err := coll.Indexes().List(ctx)
	docs, err := all(ctx, cursor, err)
	if backend.Code(err) == 26 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	infos := make([]backend.IndexInfo, 0, len(docs))
	for _, doc := range docs {
		var keys bson.D
		if err := bson.Unmarshal(doc.Lookup("key").Document(), &keys); err != nil {
			return nil, err
		}
		infos = append(infos, backend.IndexInfo{Name: doc.Lookup("name").StringValue(), Keys: keys, Spec: doc})
	}

	return infos, nil
}

// CreateSearchIndex creates an Atlas Search or Vector Search index.
func (b *Backend) CreateSearchIndex(ctx context.Context, ns backend.Namespace, name, kind string, definition any) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}
	_, err = coll.SearchIndexes().CreateOne(ctx, mongo.SearchIndexModel{
		Definition: definition,
		Options:    options.SearchIndexes().SetName(name).SetType(kind),
	})

	return err
}

// UpdateSearchIndex replaces a search index's definition.
func (b *Backend) UpdateSearchIndex(ctx context.Context, ns backend.Namespace, name string, definition any) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}

	return coll.SearchIndexes().UpdateOne(ctx, name, definition)
}

// DropSearchIndex drops a search index.
func (b *Backend) DropSearchIndex(ctx context.Context, ns backend.Namespace, name string) error {
	coll, err := b.collection(ns)
	if err != nil {
		return err
	}

	return coll.SearchIndexes().DropOne(ctx, name)
}

// ListSearchIndexes lists a collection's search indexes.
func (b *Backend) ListSearchIndexes(ctx context.Context, ns backend.Namespace) ([]backend.SearchIndexInfo, error) {
	coll, err := b.collection(ns)
	if err != nil {
		return nil, err
	}
	cursor, err := coll.SearchIndexes().List(ctx, nil)
	docs, err := all(ctx, cursor, err)
	if err != nil {
		return nil, err
	}
	infos := make([]backend.SearchIndexInfo, 0, len(docs))
	for _, doc := range docs {
		info := backend.SearchIndexInfo{
			Name:   doc.Lookup("name").StringValue(),
			Type:   doc.Lookup("type").StringValue(),
			Status: doc.Lookup("status").StringValue(),
		}
		if definition, ok := doc.Lookup("latestDefinition").DocumentOK(); ok {
			info.Definition = definition
		}
		infos = append(infos, info)
	}

	return infos, nil
}

// Transaction runs fn in a transaction on a new session. A context that
// already carries a session joins its transaction instead.
func (b *Backend) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if mongo.SessionFromContext(ctx) != nil {
		return fn(ctx)
	}
	client, err := b.Client()
	if err != nil {
		return err
	}
	session, err := client.StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(context.WithoutCancel(ctx))
	_, err = session.WithTransaction(ctx, func(ctx context.Context) (any, error) {
		return nil, fn(ctx)
	})

	return err
}

// Collection returns the driver's collection.
func (b *Backend) Collection(ns backend.Namespace) (*mongo.Collection, bool) {
	coll, err := b.collection(ns)

	return coll, err == nil
}

// Ping checks that the deployment answers.
func (b *Backend) Ping(ctx context.Context) error {
	client, err := b.Client()
	if err != nil {
		return err
	}

	return client.Ping(ctx, nil)
}

// Close disconnects the client, if it connected.
func (b *Backend) Close(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client == nil {
		return nil
	}
	err := b.client.Disconnect(ctx)
	b.client, b.err = nil, errors.New("mongodb: the connection is closed")

	return err
}

func orEmpty(filter bson.D) bson.D {
	if filter == nil {
		return bson.D{}
	}

	return filter
}
