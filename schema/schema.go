// Package schema creates and changes MongoDB collections and their indexes,
// after Laravel MongoDB's schema builder. Each function runs on the
// default connection of ctx, or on the one mongodb.Using names:
//
//	err := schema.Create(ctx, "users", func(c *schema.Blueprint) {
//		c.Unique("email")
//		c.Index("country", "created_at")
//		c.Expire("verification_sent_at", 3600)
//		c.Geospatial("2dsphere", "location")
//	})
//
// MongoDB collections have no columns, so a Blueprint holds only indexes
// and collection options; Laravel's column methods have no counterpart.
package schema

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// Blueprint describes changes to a collection, which run in the order they
// were added.
type Blueprint struct {
	collection string
	create     bson.D
	commands   []func(ctx context.Context, b *runner) error
}

type runner struct {
	conn *mongodb.Connection
	be   backend.Backend
	ns   backend.Namespace
}

// Index is an index a Blueprint creates. Its methods set the index's
// options.
type Index struct {
	keys    bson.D
	options bson.D
}

func (ix *Index) set(key string, value any) *Index {
	for i, e := range ix.options {
		if e.Key == key {
			ix.options[i].Value = value
			return ix
		}
	}
	ix.options = append(ix.options, bson.E{Key: key, Value: value})

	return ix
}

// Name names the index, in place of the name MongoDB derives from its keys,
// such as email_1.
func (ix *Index) Name(name string) *Index { return ix.set("name", name) }

// Unique makes the index refuse documents with the same key.
func (ix *Index) Unique() *Index { return ix.set("unique", true) }

// Sparse leaves documents without the indexed fields out of the index.
func (ix *Index) Sparse() *Index { return ix.set("sparse", true) }

// Hidden hides the index from the query planner.
func (ix *Index) Hidden() *Index { return ix.set("hidden", true) }

// PartialFilter indexes only the documents filter matches.
func (ix *Index) PartialFilter(filter bson.D) *Index {
	return ix.set("partialFilterExpression", filter)
}

// Collation sets the index's collation, such as bson.D{{"locale", "en"}, {"strength", 2}}.
func (ix *Index) Collation(collation bson.D) *Index { return ix.set("collation", collation) }

// ExpireAfter makes the server delete documents seconds after the time in
// the indexed field, as a TTL index does.
func (ix *Index) ExpireAfter(seconds int) *Index {
	return ix.set("expireAfterSeconds", int32(seconds))
}

// Option sets any other createIndexes option, such as weights for a text
// index.
func (ix *Index) Option(key string, value any) *Index { return ix.set(key, value) }

// name returns the index's name: its own, or the one MongoDB derives.
func (ix *Index) name() string {
	for _, e := range ix.options {
		if e.Key == "name" {
			if s, ok := e.Value.(string); ok {
				return s
			}
		}
	}

	return IndexName(ix.keys)
}

// IndexName returns the name MongoDB gives an index of keys, such as
// email_1 or location_2dsphere.
func IndexName(keys bson.D) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s_%v", k.Key, k.Value))
	}

	return strings.Join(parts, "_")
}

func ascending(columns []string) bson.D {
	keys := make(bson.D, len(columns))
	for i, c := range columns {
		keys[i] = bson.E{Key: key(c), Value: int32(1)}
	}

	return keys
}

func key(column string) string {
	switch {
	case column == "id":
		return "_id"
	case strings.HasSuffix(column, ".id"):
		return strings.TrimSuffix(column, ".id") + "._id"
	}

	return column
}

func (b *Blueprint) index(keys bson.D, options ...bson.E) *Index {
	ix := &Index{keys: keys, options: append(bson.D(nil), options...)}
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		spec := bson.D{{Key: "key", Value: ix.keys}, {Key: "name", Value: ix.name()}}
		for _, e := range ix.options {
			if e.Key != "name" {
				spec = append(spec, e)
			}
		}
		return r.be.CreateIndex(ctx, r.ns, spec)
	})

	return ix
}

// Index creates an ascending index on columns.
func (b *Blueprint) Index(columns ...string) *Index {
	return b.index(ascending(columns))
}

// IndexKeys creates an index with keys as given, such as
// bson.D{{"created_at", -1}} or bson.D{{"body", "text"}}.
func (b *Blueprint) IndexKeys(keys bson.D) *Index {
	return b.index(keys)
}

// Unique creates a unique index on columns.
func (b *Blueprint) Unique(columns ...string) *Index {
	return b.index(ascending(columns), bson.E{Key: "unique", Value: true})
}

// Primary creates a unique index on columns, as Laravel MongoDB's primary
// does; every collection's primary key is _id.
func (b *Blueprint) Primary(columns ...string) *Index {
	return b.Unique(columns...)
}

// Sparse creates a sparse index on columns.
func (b *Blueprint) Sparse(columns ...string) *Index {
	return b.index(ascending(columns), bson.E{Key: "sparse", Value: true})
}

// SparseAndUnique creates a sparse unique index on columns, which allows
// many documents without the columns.
func (b *Blueprint) SparseAndUnique(columns ...string) *Index {
	return b.index(ascending(columns), bson.E{Key: "sparse", Value: true}, bson.E{Key: "unique", Value: true})
}

// Geospatial creates a geospatial index of kind, 2d or 2dsphere, on
// columns.
func (b *Blueprint) Geospatial(kind string, columns ...string) *Index {
	keys := make(bson.D, len(columns))
	for i, c := range columns {
		keys[i] = bson.E{Key: key(c), Value: kind}
	}
	ix := b.index(keys)
	if kind != "2d" && kind != "2dsphere" {
		b.fail(fmt.Errorf("schema: a geospatial index is 2d or 2dsphere, but got %q", kind))
	}

	return ix
}

// Text creates a text index on columns, for $text queries.
func (b *Blueprint) Text(columns ...string) *Index {
	keys := make(bson.D, len(columns))
	for i, c := range columns {
		keys[i] = bson.E{Key: key(c), Value: "text"}
	}

	return b.index(keys)
}

// Expire creates a TTL index on column, a date, so the server deletes each
// document seconds after that date, as Laravel MongoDB's expire does.
func (b *Blueprint) Expire(column string, seconds int) *Index {
	return b.index(ascending([]string{column}), bson.E{Key: "expireAfterSeconds", Value: int32(seconds)})
}

func (b *Blueprint) fail(err error) {
	b.commands = append(b.commands, func(context.Context, *runner) error { return err })
}

// indexName returns the name of the index of nameOrColumns: the name when
// it's one argument naming no column, or the name MongoDB derives from the
// columns, as Laravel MongoDB's dropIndex does.
func indexName(nameOrColumns []string) string {
	if len(nameOrColumns) == 1 {
		return nameOrColumns[0]
	}

	return IndexName(ascending(nameOrColumns))
}

// DropIndex drops the index named by its name, or by its columns.
func (b *Blueprint) DropIndex(nameOrColumns ...string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		name, err := r.resolveIndex(ctx, nameOrColumns)
		if err != nil {
			return err
		}
		return r.be.DropIndex(ctx, r.ns, name)
	})
}

// DropIndexIfExists drops the index named by its name or columns, when it
// exists.
func (b *Blueprint) DropIndexIfExists(nameOrColumns ...string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		found, name, err := r.hasIndex(ctx, nameOrColumns)
		if err != nil || !found {
			return err
		}
		return r.be.DropIndex(ctx, r.ns, name)
	})
}

// RenameColumn renames a field in every document that holds it.
func (b *Blueprint) RenameColumn(from, to string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		_, err := r.conn.Table(r.ns.Collection).WhereExists(from).
			UpdateRaw(ctx, bson.D{{Key: "$rename", Value: bson.D{{Key: from, Value: to}}}})
		return err
	})
}

// DropColumn removes fields from every document.
func (b *Blueprint) DropColumn(columns ...string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		_, err := r.conn.Table(r.ns.Collection).Unset(ctx, columns...)
		return err
	})
}

// JSONSchema validates the collection's documents with schema, a
// $jsonSchema document. level is strict or moderate, and action is error or
// warn; empty ones keep the server's defaults.
func (b *Blueprint) JSONSchema(schema bson.D, level, action string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		options := bson.D{{Key: "validator", Value: bson.D{{Key: "$jsonSchema", Value: schema}}}}
		if level != "" {
			options = append(options, bson.E{Key: "validationLevel", Value: level})
		}
		if action != "" {
			options = append(options, bson.E{Key: "validationAction", Value: action})
		}
		return r.be.ModifyCollection(ctx, r.ns, options)
	})
}

// SearchIndex creates an Atlas Search index from definition, named default
// unless name is given.
func (b *Blueprint) SearchIndex(definition bson.D, name ...string) {
	b.searchIndex("search", definition, name)
}

// VectorSearchIndex creates an Atlas Vector Search index from definition,
// named default unless name is given:
//
//	c.VectorSearchIndex(bson.D{{"fields", bson.A{bson.D{
//		{"type", "vector"}, {"path", "embedding"}, {"numDimensions", 1536}, {"similarity", "cosine"},
//	}}}}, "vector")
func (b *Blueprint) VectorSearchIndex(definition bson.D, name ...string) {
	b.searchIndex("vectorSearch", definition, name)
}

func (b *Blueprint) searchIndex(kind string, definition bson.D, name []string) {
	indexName := "default"
	if len(name) > 0 && name[0] != "" {
		indexName = name[0]
	}
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		return r.be.CreateSearchIndex(ctx, r.ns, indexName, kind, definition)
	})
}

// DropSearchIndex drops an Atlas Search or Vector Search index.
func (b *Blueprint) DropSearchIndex(name string) {
	b.commands = append(b.commands, func(ctx context.Context, r *runner) error {
		return r.be.DropSearchIndex(ctx, r.ns, name)
	})
}

// Options sets options of the create command, such as a collation or a
// time series. They apply only to Create.
func (b *Blueprint) Options(options bson.D) {
	b.create = append(b.create, options...)
}

// Capped makes Create create a capped collection of at most size bytes,
// and of at most maxDocuments documents when it's positive.
func (b *Blueprint) Capped(size int64, maxDocuments int64) {
	b.create = append(b.create, bson.E{Key: "capped", Value: true}, bson.E{Key: "size", Value: size})
	if maxDocuments > 0 {
		b.create = append(b.create, bson.E{Key: "max", Value: maxDocuments})
	}
}

func connection(ctx context.Context, collection string) (*runner, error) {
	conn, err := mongodb.ConnectionFrom(ctx, "")
	if err != nil {
		return nil, err
	}

	return &runner{conn: conn, be: conn.Backend(), ns: backend.Namespace{Database: conn.DatabaseName(), Collection: collection}}, nil
}

func (b *Blueprint) run(ctx context.Context, r *runner) error {
	for _, command := range b.commands {
		if err := command(ctx, r); err != nil {
			return fmt.Errorf("schema: %s: %w", r.ns.Collection, err)
		}
	}

	return nil
}

// Create creates the collection, then runs define's changes on it. define
// may be nil.
func Create(ctx context.Context, collection string, define func(c *Blueprint)) error {
	r, err := connection(ctx, collection)
	if err != nil {
		return err
	}
	b := &Blueprint{collection: collection}
	if define != nil {
		define(b)
	}
	if err := r.be.CreateCollection(ctx, r.ns, b.create); err != nil {
		return fmt.Errorf("schema: creating %s: %w", collection, err)
	}

	return b.run(ctx, r)
}

// Table runs define's changes on an existing collection, as Schema::table
// does. MongoDB creates a missing collection with its first index.
func Table(ctx context.Context, collection string, define func(c *Blueprint)) error {
	r, err := connection(ctx, collection)
	if err != nil {
		return err
	}
	b := &Blueprint{collection: collection}
	define(b)

	return b.run(ctx, r)
}

// Alter is Table.
func Alter(ctx context.Context, collection string, define func(c *Blueprint)) error {
	return Table(ctx, collection, define)
}

// Drop drops the collection with its documents and indexes.
func Drop(ctx context.Context, collection string) error {
	r, err := connection(ctx, collection)
	if err != nil {
		return err
	}

	return r.be.DropCollection(ctx, r.ns)
}

// DropIfExists is Drop: dropping a missing collection isn't an error.
func DropIfExists(ctx context.Context, collection string) error {
	return Drop(ctx, collection)
}

// Rename renames a collection.
func Rename(ctx context.Context, from, to string) error {
	r, err := connection(ctx, from)
	if err != nil {
		return err
	}

	return r.be.RenameCollection(ctx, r.ns, backend.Namespace{Database: r.ns.Database, Collection: to})
}

// DropAllCollections drops every collection of the database, as
// Schema::dropAllTables does.
func DropAllCollections(ctx context.Context) error {
	r, err := connection(ctx, "")
	if err != nil {
		return err
	}
	infos, err := r.be.ListCollections(ctx, r.ns.Database)
	if err != nil {
		return err
	}
	for _, info := range infos {
		if strings.HasPrefix(info.Name, "system.") {
			continue
		}
		if err := r.be.DropCollection(ctx, backend.Namespace{Database: r.ns.Database, Collection: info.Name}); err != nil {
			return err
		}
	}

	return nil
}

// DropAllTables is DropAllCollections.
func DropAllTables(ctx context.Context) error { return DropAllCollections(ctx) }

// HasCollection reports whether the collection exists.
func HasCollection(ctx context.Context, collection string) (bool, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return false, err
	}
	infos, err := r.be.ListCollections(ctx, r.ns.Database)
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(infos, func(info backend.CollectionInfo) bool { return info.Name == collection }), nil
}

// HasTable is HasCollection.
func HasTable(ctx context.Context, collection string) (bool, error) {
	return HasCollection(ctx, collection)
}

// HasColumn reports whether any document of the collection holds column.
// id, the alias of _id, always exists.
func HasColumn(ctx context.Context, collection, column string) (bool, error) {
	return HasColumns(ctx, collection, column)
}

// HasColumns reports whether a document of the collection holds every one
// of columns.
func HasColumns(ctx context.Context, collection string, columns ...string) (bool, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return false, err
	}
	q := r.conn.Table(collection)
	checked := 0
	for _, c := range columns {
		k := key(c)
		if k == "_id" {
			continue
		}
		q = q.WhereExists(k)
		checked++
	}
	if checked == 0 {
		return true, nil
	}

	return q.Exists(ctx)
}

// HasIndex reports whether the collection has the index named by its name
// or by its columns.
func HasIndex(ctx context.Context, collection string, nameOrColumns ...string) (bool, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return false, err
	}
	found, _, err := r.hasIndex(ctx, nameOrColumns)

	return found, err
}

func (r *runner) hasIndex(ctx context.Context, nameOrColumns []string) (bool, string, error) {
	indexes, err := r.be.ListIndexes(ctx, r.ns)
	if err != nil {
		return false, "", err
	}
	want := make([]string, len(nameOrColumns))
	for i, c := range nameOrColumns {
		want[i] = key(c)
	}
	for _, ix := range indexes {
		if len(nameOrColumns) == 1 && ix.Name == nameOrColumns[0] || ix.Name == indexName(nameOrColumns) {
			return true, ix.Name, nil
		}
		keys := make([]string, len(ix.Keys))
		for i, k := range ix.Keys {
			keys[i] = k.Key
		}
		if slices.Equal(keys, want) {
			return true, ix.Name, nil
		}
	}

	return false, "", nil
}

func (r *runner) resolveIndex(ctx context.Context, nameOrColumns []string) (string, error) {
	found, name, err := r.hasIndex(ctx, nameOrColumns)
	if err != nil {
		return "", err
	}
	if !found {
		return indexName(nameOrColumns), nil
	}

	return name, nil
}

// CollectionInfo describes a collection, as Schema::getTables does.
type CollectionInfo struct {
	Name string
	// Schema is the database's name.
	Schema string
	// SchemaQualifiedName is database.collection.
	SchemaQualifiedName string
	// Size is the storage size in bytes, or nil when the server doesn't
	// report it.
	Size *int64
	// Collation is the collection's collation, such as locale=en,
	// strength=2, or "".
	Collation string
}

// Collections lists the database's collections, sorted by name.
func Collections(ctx context.Context) ([]CollectionInfo, error) {
	return list(ctx, "collection")
}

// Tables is Collections.
func Tables(ctx context.Context) ([]CollectionInfo, error) { return Collections(ctx) }

// Views lists the database's views.
func Views(ctx context.Context) ([]CollectionInfo, error) {
	return list(ctx, "view")
}

func list(ctx context.Context, kind string) ([]CollectionInfo, error) {
	r, err := connection(ctx, "")
	if err != nil {
		return nil, err
	}
	infos, err := r.be.ListCollections(ctx, r.ns.Database)
	if err != nil {
		return nil, err
	}
	out := []CollectionInfo{}
	for _, info := range infos {
		if info.Type != kind && !(kind == "collection" && info.Type == "") {
			continue
		}
		ci := CollectionInfo{Name: info.Name, Schema: r.ns.Database, SchemaQualifiedName: r.ns.Database + "." + info.Name}
		if collation, ok := info.Options.Lookup("collation").DocumentOK(); ok {
			ci.Collation = collationString(collation)
		}
		if kind == "collection" {
			ns := backend.Namespace{Database: r.ns.Database, Collection: info.Name}
			stats, err := r.be.Aggregate(ctx, ns, bson.A{
				bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{{Key: "scale", Value: int32(1)}}}}}},
				bson.D{{Key: "$project", Value: bson.D{{Key: "storageStats.totalSize", Value: int32(1)}}}},
			})
			if err == nil && len(stats) > 0 {
				if size, ok := stats[0].Lookup("storageStats", "totalSize").AsInt64OK(); ok {
					ci.Size = &size
				}
			}
		}
		out = append(out, ci)
	}
	slices.SortFunc(out, func(a, b CollectionInfo) int { return strings.Compare(a.Name, b.Name) })

	return out, nil
}

func collationString(collation bson.Raw) string {
	elems, err := collation.Elements()
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(elems))
	for _, e := range elems {
		v := e.Value()
		var text string
		switch v.Type {
		case bson.TypeString:
			text = v.StringValue()
		case bson.TypeBoolean:
			text = fmt.Sprint(v.Boolean())
		default:
			text = fmt.Sprint(v.AsInt64())
		}
		parts = append(parts, e.Key()+"="+text)
	}

	return strings.Join(parts, ", ")
}

// ColumnInfo describes a field of a collection's documents, as
// Schema::getColumns does from a sample of up to 1,000 documents.
type ColumnInfo struct {
	// Name is the field's name, id for _id.
	Name string
	// Type lists the BSON types the sample holds, such as "int, null".
	Type     string
	Nullable bool
	// Comment says how many sampled documents hold the field.
	Comment string
}

// Columns returns the fields of a sample of the collection's documents,
// sorted by name.
func Columns(ctx context.Context, collection string) ([]ColumnInfo, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return nil, err
	}
	stats, err := r.be.Aggregate(ctx, r.ns, bson.A{
		bson.D{{Key: "$sample", Value: bson.D{{Key: "size", Value: int32(1000)}}}},
		bson.D{{Key: "$project", Value: bson.D{{Key: "fields", Value: bson.D{{Key: "$objectToArray", Value: "$$ROOT"}}}}}},
		bson.D{{Key: "$unwind", Value: "$fields"}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$fields.k"},
			{Key: "total", Value: bson.D{{Key: "$sum", Value: int32(1)}}},
			{Key: "types", Value: bson.D{{Key: "$addToSet", Value: bson.D{{Key: "$type", Value: "$fields.v"}}}}},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "total", Value: int32(-1)}}}},
		bson.D{{Key: "$limit", Value: int32(1000)}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: int32(1)}}}},
	})
	if err != nil {
		return nil, err
	}
	out := make([]ColumnInfo, 0, len(stats))
	for _, stat := range stats {
		name := stat.Lookup("_id").StringValue()
		var types []string
		if values, err := stat.Lookup("types").Array().Values(); err == nil {
			for _, v := range values {
				types = append(types, v.StringValue())
			}
		}
		slices.Sort(types)
		if name == "_id" {
			name = "id"
		}
		out = append(out, ColumnInfo{
			Name:     name,
			Type:     strings.Join(types, ", "),
			Nullable: name != "id",
			Comment:  fmt.Sprintf("%d occurrences", stat.Lookup("total").AsInt64()),
		})
	}

	return out, nil
}

// IndexInfo describes an index, as Schema::getIndexes does.
type IndexInfo struct {
	Name    string
	Columns []string
	// Type is text, 2dsphere, ttl, search, vectorSearch, or "".
	Type    string
	Unique  bool
	Primary bool
}

// Indexes lists the collection's indexes, with its Atlas Search indexes
// when the server has Atlas Search.
func Indexes(ctx context.Context, collection string) ([]IndexInfo, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return nil, err
	}
	indexes, err := r.be.ListIndexes(ctx, r.ns)
	if err != nil {
		return nil, err
	}
	out := []IndexInfo{}
	for _, ix := range indexes {
		info := IndexInfo{Name: ix.Name}
		for _, k := range ix.Keys {
			info.Columns = append(info.Columns, k.Key)
			switch k.Value {
			case "text":
				info.Type = "text"
			case "2dsphere":
				info.Type = "2dsphere"
			}
		}
		if _, err := ix.Spec.LookupErr("expireAfterSeconds"); err == nil {
			info.Type = "ttl"
		}
		info.Unique = ix.Spec.Lookup("unique").Type == bson.TypeBoolean && ix.Spec.Lookup("unique").Boolean()
		info.Primary = len(ix.Keys) == 1 && ix.Keys[0].Key == "_id"
		out = append(out, info)
	}
	search, err := r.be.ListSearchIndexes(ctx, r.ns)
	if err != nil {
		if backend.IsSearchNotSupported(err) {
			return out, nil
		}
		return nil, err
	}
	for _, ix := range search {
		if ix.Status == "DOES_NOT_EXIST" {
			continue
		}
		info := IndexInfo{Name: ix.Name, Type: ix.Type}
		switch ix.Type {
		case "vectorSearch":
			if fields, err := ix.Definition.Lookup("fields").Array().Values(); err == nil {
				for _, f := range fields {
					if path, ok := f.Document().Lookup("path").StringValueOK(); ok {
						info.Columns = append(info.Columns, path)
					}
				}
			}
		default:
			mappings, _ := ix.Definition.Lookup("mappings").DocumentOK()
			if dynamic, ok := mappings.Lookup("dynamic").BooleanOK(); ok && dynamic {
				info.Columns = append(info.Columns, "dynamic")
			}
			if fields, ok := mappings.Lookup("fields").DocumentOK(); ok {
				if elems, err := fields.Elements(); err == nil {
					for _, e := range elems {
						info.Columns = append(info.Columns, e.Key())
					}
				}
			}
		}
		out = append(out, info)
	}

	return out, nil
}

// SearchIndexes lists the collection's Atlas Search and Vector Search
// indexes with their status, such as READY.
func SearchIndexes(ctx context.Context, collection string) ([]SearchIndexInfo, error) {
	r, err := connection(ctx, collection)
	if err != nil {
		return nil, err
	}
	indexes, err := r.be.ListSearchIndexes(ctx, r.ns)
	if err != nil {
		return nil, err
	}
	out := make([]SearchIndexInfo, len(indexes))
	for i, ix := range indexes {
		out[i] = SearchIndexInfo{Name: ix.Name, Type: ix.Type, Status: ix.Status, Definition: ix.Definition}
	}

	return out, nil
}

// SearchIndexInfo describes an Atlas Search or Vector Search index.
type SearchIndexInfo struct {
	Name, Type, Status string
	Definition         bson.Raw
}
