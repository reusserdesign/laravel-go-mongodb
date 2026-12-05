// Package backend is the contract between the query builder and what runs
// its commands: a MongoDB server through the Go driver, or the in-memory
// backend of package mongodbtest.
package backend

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Namespace names a collection in a database.
type Namespace struct {
	Database   string
	Collection string
}

// String returns the namespace as MongoDB writes it, database.collection.
func (ns Namespace) String() string {
	return ns.Database + "." + ns.Collection
}

// Find holds the options of a find command.
type Find struct {
	Sort       bson.D
	Skip       int64
	Limit      int64
	Projection bson.D
	Hint       any
}

// FindAndModify holds the options of a findOneAndUpdate command.
type FindAndModify struct {
	Sort       bson.D
	Projection bson.D
	Upsert     bool
	// ReturnAfter returns the document after the update, rather than before.
	ReturnAfter bool
}

// UpdateResult is what an update reports.
type UpdateResult struct {
	Matched    int64
	Modified   int64
	Upserted   int64
	UpsertedID any
}

// CollectionInfo describes a collection or view.
type CollectionInfo struct {
	Name    string
	Type    string
	Options bson.Raw
}

// IndexInfo describes an index as listIndexes returns it.
type IndexInfo struct {
	Name string
	Keys bson.D
	Spec bson.Raw
}

// SearchIndexInfo describes an Atlas Search or Vector Search index.
type SearchIndexInfo struct {
	Name       string
	Type       string
	Status     string
	Definition bson.Raw
}

// Backend runs the commands of a connection. Every method takes the
// context of the caller, so commands join the transaction it carries.
type Backend interface {
	Find(ctx context.Context, ns Namespace, filter bson.D, opts Find) ([]bson.Raw, error)
	Aggregate(ctx context.Context, ns Namespace, pipeline bson.A) ([]bson.Raw, error)
	Count(ctx context.Context, ns Namespace, filter bson.D) (int64, error)
	Distinct(ctx context.Context, ns Namespace, field string, filter bson.D) ([]bson.RawValue, error)
	Insert(ctx context.Context, ns Namespace, documents []bson.D) error
	// Update applies update, an operator document (bson.D) or a pipeline
	// (bson.A), to the first matching document, or to all of them when
	// many is true.
	Update(ctx context.Context, ns Namespace, filter bson.D, update any, many, upsert bool) (UpdateResult, error)
	Replace(ctx context.Context, ns Namespace, filter bson.D, document bson.D, upsert bool) (UpdateResult, error)
	// FindOneAndUpdate returns nil when no document matched and none was
	// upserted.
	FindOneAndUpdate(ctx context.Context, ns Namespace, filter bson.D, update any, opts FindAndModify) (bson.Raw, error)
	Delete(ctx context.Context, ns Namespace, filter bson.D, many bool) (int64, error)

	CreateCollection(ctx context.Context, ns Namespace, options bson.D) error
	DropCollection(ctx context.Context, ns Namespace) error
	RenameCollection(ctx context.Context, from, to Namespace) error
	ListCollections(ctx context.Context, database string) ([]CollectionInfo, error)
	ModifyCollection(ctx context.Context, ns Namespace, options bson.D) error
	DropDatabase(ctx context.Context, database string) error

	// CreateIndex creates the index spec describes: its key, name and
	// options, as createIndexes takes them.
	CreateIndex(ctx context.Context, ns Namespace, spec bson.D) error
	DropIndex(ctx context.Context, ns Namespace, name string) error
	ListIndexes(ctx context.Context, ns Namespace) ([]IndexInfo, error)

	CreateSearchIndex(ctx context.Context, ns Namespace, name, kind string, definition any) error
	UpdateSearchIndex(ctx context.Context, ns Namespace, name string, definition any) error
	DropSearchIndex(ctx context.Context, ns Namespace, name string) error
	ListSearchIndexes(ctx context.Context, ns Namespace) ([]SearchIndexInfo, error)

	// Transaction runs fn in a transaction, passing it a context that the
	// commands of fn join, and commits when fn returns nil.
	Transaction(ctx context.Context, fn func(ctx context.Context) error) error
	// Collection returns the driver's collection, or false for a backend
	// without a server.
	Collection(ns Namespace) (*mongo.Collection, bool)
	Ping(ctx context.Context) error
	Close(ctx context.Context) error
}

// DuplicateKeyCode is the server's code for a write that breaks a unique
// index.
const DuplicateKeyCode = 11000

// ServerError is an error with the code the server would return, which the
// in-memory backend returns where a server would refuse a command.
type ServerError struct {
	Code    int
	Message string
}

// Error returns the message.
func (e *ServerError) Error() string {
	return fmt.Sprintf("mongodb: (%d) %s", e.Code, e.Message)
}

// ErrUnsupported is returned by a backend for a command it can't run,
// such as $search on the in-memory backend.
var ErrUnsupported = errors.New("unsupported")

// IsDuplicateKey reports whether err is a duplicate key error.
func IsDuplicateKey(err error) bool {
	var server *ServerError
	if errors.As(err, &server) {
		return server.Code == DuplicateKeyCode
	}

	return mongo.IsDuplicateKeyError(err)
}

// Code returns the server's code for err, or 0.
func Code(err error) int {
	var server *ServerError
	if errors.As(err, &server) {
		return server.Code
	}
	var command mongo.CommandError
	if errors.As(err, &command) {
		return int(command.Code)
	}
	var write mongo.WriteException
	if errors.As(err, &write) {
		if len(write.WriteErrors) > 0 {
			return write.WriteErrors[0].Code
		}
		if write.WriteConcernError != nil {
			return write.WriteConcernError.Code
		}
	}
	var bulk mongo.BulkWriteException
	if errors.As(err, &bulk) && len(bulk.WriteErrors) > 0 {
		return bulk.WriteErrors[0].Code
	}
	var se mongo.ServerError
	if errors.As(err, &se) && se.HasErrorCode(DuplicateKeyCode) {
		return DuplicateKeyCode
	}

	return 0
}

// IsSearchNotSupported reports whether err says the server can't run
// Atlas Search commands, as MongoDB Community without mongot answers.
func IsSearchNotSupported(err error) bool {
	if errors.Is(err, ErrUnsupported) {
		return true
	}
	switch Code(err) {
	case 59, 40324, 115, 6047401, 31082:
		return true
	}

	return false
}
