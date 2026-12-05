// Package document maps Go structs to MongoDB documents, after Laravel
// MongoDB's Eloquent models: a struct is a model, its ID field is the
// document's _id (an ObjectID unless typed otherwise), CreatedAt and
// UpdatedAt are kept up to date, a DeletedAt field turns on soft deletes,
// and model tags declare relationships, including documents embedded in
// the parent:
//
//	type Post struct {
//		ID        string     `json:"id"`
//		UserID    string     `json:"user_id"`
//		Title     string     `json:"title"`
//		Tags      []string   `json:"tags"`
//		Comments  []Comment  `json:"comments" model:"embeds_many"`
//		User      *User      `json:"user,omitzero" model:"belongs_to"`
//		CreatedAt time.Time  `json:"created_at"`
//		UpdatedAt time.Time  `json:"updated_at"`
//		DeletedAt *time.Time `json:"deleted_at"`
//	}
//
//	posts, err := document.Query[Post]().WhereEq("tags", "go").With("user").Latest("").Get(ctx)
//
// Each field's key is its name in snake case unless a bson or db tag names
// it. The collection is the struct's name in snake case, made plural,
// unless the struct has a CollectionName or TableName method, and a
// ConnectionName method picks a connection other than the default.
package document

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"time"
	"uuid"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// CreatingHook runs before Create inserts a model; returning an error stops
// the insert. It's the same interface as go.laravel.com/model's, so a model
// may serve both.
type CreatingHook = model.CreatingHook

// UpdatingHook runs before Update or Save changes a model, with the values
// it will set, which it may change.
type UpdatingHook = model.UpdatingHook

// DeletingHook runs before Delete removes or soft deletes a model.
type DeletingHook = model.DeletingHook

// SchemaVersioned is implemented by models whose documents carry a
// schema_version field, as Laravel MongoDB's HasSchemaVersion trait does.
// When a query reads a document older than CurrentSchemaVersion, it calls
// MigrateSchema with the document's version, then sets the field to the
// current version; the change is written on the model's next Save.
// Create stores the current version.
type SchemaVersioned interface {
	CurrentSchemaVersion() int
	MigrateSchema(fromVersion int)
}

// meta is what the package knows of a model type.
type meta struct {
	typ        reflect.Type
	s          *codec.Struct
	collection string
	connection string
	id         codec.Field

	createdAt, updatedAt, deletedAt, schemaVersion *codec.Field
}

var metas sync.Map

func metaOf[T any]() (*meta, error) {
	return metaFor(reflect.TypeFor[T]())
}

func metaFor(t reflect.Type) (*meta, error) {
	if m, ok := metas.Load(t); ok {
		return m.(*meta), nil
	}
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("document: a model is a struct, but got %s", t)
	}
	s := codec.Of(t)
	id, ok := s.ID()
	if !ok {
		return nil, fmt.Errorf("document: %s needs an ID field for its _id", t.Name())
	}
	m := &meta{typ: t, s: s, id: id, collection: db.TableName(t.Name())}
	instance := reflect.New(t).Interface()
	if named, ok := instance.(interface{ CollectionName() string }); ok {
		m.collection = named.CollectionName()
	} else if named, ok := instance.(interface{ TableName() string }); ok {
		m.collection = named.TableName()
	}
	if named, ok := instance.(interface{ ConnectionName() string }); ok {
		m.connection = named.ConnectionName()
	}
	field := func(key string) *codec.Field {
		if f, ok := s.Field(key); ok && f.Relation == nil {
			return &f
		}
		return nil
	}
	m.createdAt, m.updatedAt, m.deletedAt = field("created_at"), field("updated_at"), field("deleted_at")
	m.schemaVersion = field("schema_version")
	actual, _ := metas.LoadOrStore(t, m)

	return actual.(*meta), nil
}

// query returns a query on the model's collection and connection.
func (m *meta) query() *mongodb.Query {
	q := mongodb.Table(m.collection)
	if m.connection != "" {
		q = q.Connection(m.connection)
	}

	return q
}

// softDeletes reports whether the model has a deleted_at field.
func (m *meta) softDeletes() bool { return m.deletedAt != nil }

func (m *meta) idOf(v reflect.Value) any {
	return codec.FieldOf(v, m.id.Index).Interface()
}

func (m *meta) idIsZero(v reflect.Value) bool {
	return codec.FieldOf(v, m.id.Index).IsZero()
}

// newID gives v a new ID when its ID is zero: an ObjectID, or for a UUID
// key, a version 7 UUID.
func (m *meta) newID(v reflect.Value) error {
	field := codec.FieldOf(v, m.id.Index)
	if !field.IsZero() {
		return nil
	}
	switch {
	case field.Type() == reflect.TypeFor[bson.ObjectID]():
		field.Set(reflect.ValueOf(bson.NewObjectID()))
	case field.Type() == reflect.TypeFor[uuid.UUID]():
		field.Set(reflect.ValueOf(uuid.NewV7()))
	case field.Kind() == reflect.String:
		field.SetString(bson.NewObjectID().Hex())
	default:
		return fmt.Errorf("document: %s has a %s ID, which Create can't generate: set it before creating the model", m.typ.Name(), field.Type())
	}

	return nil
}

// stampTime returns now, at millisecond precision as BSON dates keep it:
// the application's clock, which tests may freeze, or the system's for a
// context without an application, such as one from mongodb.WithConnection.
func stampTime(ctx context.Context) (now time.Time) {
	defer func() {
		if recover() != nil {
			now = time.Now().UTC().Truncate(time.Millisecond)
		}
	}()

	return date.Now(ctx).UTC().Truncate(time.Millisecond)
}

func setTime(v reflect.Value, f *codec.Field, at time.Time, onlyZero bool) {
	if f == nil {
		return
	}
	field := codec.FieldOf(v, f.Index)
	if onlyZero && !field.IsZero() {
		return
	}
	switch field.Type() {
	case reflect.TypeFor[time.Time]():
		field.Set(reflect.ValueOf(at))
	case reflect.TypeFor[*time.Time]():
		field.Set(reflect.ValueOf(&at))
	}
}

// migrate brings a model read from an older schema version up to date.
func (m *meta) migrate(v reflect.Value) {
	if m.schemaVersion == nil {
		return
	}
	versioned, ok := v.Addr().Interface().(SchemaVersioned)
	if !ok {
		return
	}
	field := codec.FieldOf(v, m.schemaVersion.Index)
	if !field.CanInt() {
		return
	}
	current := versioned.CurrentSchemaVersion()
	if from := int(field.Int()); from < current {
		versioned.MigrateSchema(from)
		field.SetInt(int64(current))
	}
}

// stampVersion gives a new model the current schema version.
func (m *meta) stampVersion(v reflect.Value) {
	if m.schemaVersion == nil {
		return
	}
	versioned, ok := v.Addr().Interface().(SchemaVersioned)
	if !ok {
		return
	}
	if field := codec.FieldOf(v, m.schemaVersion.Index); field.CanInt() && field.Int() == 0 {
		field.SetInt(int64(versioned.CurrentSchemaVersion()))
	}
}
