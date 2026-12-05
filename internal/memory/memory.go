// Package memory is a [backend.Backend] that keeps every database in the
// process's memory. It runs the query operators, update operators, and
// aggregation stages the query builder writes, so tests run without a
// MongoDB server. Commands that need a server, such as $search, return an
// error that wraps [backend.ErrUnsupported].
package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

type index struct {
	name   string
	keys   bson.D
	unique bool
	sparse bool
	spec   bson.D
}

type searchIndex struct {
	name, kind string
	definition bson.D
}

type collection struct {
	docs    []bson.D
	indexes []index
	search  []searchIndex
	options bson.D
	view    bool
}

func newCollection() *collection {
	return &collection{indexes: []index{{
		name: "_id_",
		keys: bson.D{{Key: "_id", Value: int32(1)}},
		spec: bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "_id", Value: int32(1)}}}, {Key: "name", Value: "_id_"}},
	}}}
}

func (c *collection) clone() *collection {
	out := &collection{
		docs:    make([]bson.D, len(c.docs)),
		indexes: slices.Clone(c.indexes),
		search:  slices.Clone(c.search),
		options: cloneDoc(c.options),
		view:    c.view,
	}
	for i, doc := range c.docs {
		out.docs[i] = cloneDoc(doc)
	}

	return out
}

// Backend keeps databases in memory. Its zero value isn't usable: call
// [New]. A Backend is safe for concurrent use.
type Backend struct {
	mu        sync.Mutex
	databases map[string]map[string]*collection
}

// New returns an empty in-memory backend.
func New() *Backend {
	return &Backend{databases: map[string]map[string]*collection{}}
}

func (b *Backend) coll(ns backend.Namespace, create bool) *collection {
	db := b.databases[ns.Database]
	if db == nil {
		if !create {
			return nil
		}
		db = map[string]*collection{}
		b.databases[ns.Database] = db
	}
	c := db[ns.Collection]
	if c == nil && create {
		c = newCollection()
		db[ns.Collection] = c
	}

	return c
}

func (b *Backend) lookup(database string) lookupFunc {
	return func(name string) []bson.D {
		c := b.coll(backend.Namespace{Database: database, Collection: name}, false)
		if c == nil {
			return nil
		}
		return c.docs
	}
}

func normalizeFilter(filter bson.D) (bson.D, error) {
	if filter == nil {
		return bson.D{}, nil
	}

	return normalizeDoc(filter)
}

func (b *Backend) matching(c *collection, filter bson.D) ([]int, error) {
	var found []int
	if c == nil {
		return nil, nil
	}
	for i, doc := range c.docs {
		ok, err := matches(doc, filter)
		if err != nil {
			return nil, err
		}
		if ok {
			found = append(found, i)
		}
	}

	return found, nil
}

func raws(docs []bson.D) ([]bson.Raw, error) {
	out := make([]bson.Raw, 0, len(docs))
	for _, doc := range docs {
		raw, err := toRaw(doc)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}

	return out, nil
}

// Find runs a find command.
func (b *Backend) Find(_ context.Context, ns backend.Namespace, filter bson.D, opts backend.Find) ([]bson.Raw, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	found, err := b.matching(c, filter)
	if err != nil {
		return nil, err
	}
	docs := make([]bson.D, len(found))
	for i, at := range found {
		docs[i] = c.docs[at]
	}
	if opts.Sort != nil {
		sort, err := normalizeDoc(opts.Sort)
		if err != nil {
			return nil, err
		}
		sortDocs(docs, sort)
	}
	if opts.Skip > 0 {
		docs = docs[min(opts.Skip, int64(len(docs))):]
	}
	if opts.Limit > 0 && opts.Limit < int64(len(docs)) {
		docs = docs[:opts.Limit]
	}
	if opts.Projection != nil {
		spec, err := normalizeDoc(opts.Projection)
		if err != nil {
			return nil, err
		}
		for i, doc := range docs {
			if docs[i], err = project(doc, spec); err != nil {
				return nil, err
			}
		}
	}

	return raws(docs)
}

// Aggregate runs a pipeline.
func (b *Backend) Aggregate(_ context.Context, ns backend.Namespace, pipeline bson.A) ([]bson.Raw, error) {
	normalized, err := normalize(pipeline)
	if err != nil {
		return nil, err
	}
	pipeline, _ = normalized.(bson.A)
	b.mu.Lock()
	defer b.mu.Unlock()
	var docs []bson.D
	if c := b.coll(ns, false); c != nil {
		docs = slices.Clone(c.docs)
	}
	out, err := aggregate(b.lookup(ns.Database), docs, pipeline)
	if err != nil {
		return nil, err
	}

	return raws(out)
}

// Count counts the matching documents.
func (b *Backend) Count(_ context.Context, ns backend.Namespace, filter bson.D) (int64, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	found, err := b.matching(b.coll(ns, false), filter)

	return int64(len(found)), err
}

// Distinct returns the distinct values of field among the matching
// documents.
func (b *Backend) Distinct(_ context.Context, ns backend.Namespace, field string, filter bson.D) ([]bson.RawValue, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	found, err := b.matching(c, filter)
	if err != nil {
		return nil, err
	}
	var values []any
	for _, at := range found {
		vals, ok := candidates(c.docs[at], strings.Split(field, "."))
		if !ok {
			continue
		}
		for _, v := range vals {
			if _, isArray := v.(bson.A); isArray {
				continue
			}
			if !containsValue(values, v) {
				values = append(values, v)
			}
		}
	}
	out := make([]bson.RawValue, 0, len(values))
	for _, v := range values {
		t, data, err := bson.MarshalValue(v)
		if err != nil {
			return nil, err
		}
		out = append(out, bson.RawValue{Type: t, Value: data})
	}

	return out, nil
}

func withID(doc bson.D) bson.D {
	if _, ok := get(doc, "_id"); ok {
		return doc
	}

	return append(bson.D{{Key: "_id", Value: bson.NewObjectID()}}, doc...)
}

// Insert inserts documents, giving each without an _id an ObjectID.
func (b *Backend) Insert(_ context.Context, ns backend.Namespace, documents []bson.D) error {
	prepared := make([]bson.D, len(documents))
	for i, doc := range documents {
		normalized, err := normalizeDoc(withID(doc))
		if err != nil {
			return err
		}
		prepared[i] = normalized
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, true)
	for _, doc := range prepared {
		if err := c.checkUnique(ns, doc, -1); err != nil {
			return err
		}
		c.docs = append(c.docs, doc)
	}

	return nil
}

// checkUnique returns a duplicate key error when doc breaks a unique index
// of c, ignoring the document at skip.
func (c *collection) checkUnique(ns backend.Namespace, doc bson.D, skip int) error {
	for _, ix := range c.indexes {
		if !ix.unique && ix.name != "_id_" {
			continue
		}
		key, all := indexKey(doc, ix.keys)
		if ix.sparse && !all {
			continue
		}
		for i, other := range c.docs {
			if i == skip {
				continue
			}
			if otherKey, otherAll := indexKey(other, ix.keys); (!ix.sparse || otherAll) && equal(otherKey, key) {
				return &backend.ServerError{
					Code:    backend.DuplicateKeyCode,
					Message: fmt.Sprintf("E11000 duplicate key error collection: %s index: %s dup key: %v", ns, ix.name, key),
				}
			}
		}
	}

	return nil
}

func indexKey(doc bson.D, keys bson.D) (bson.A, bool) {
	out := make(bson.A, len(keys))
	all := true
	for i, k := range keys {
		v, ok := resolve(doc, k.Key)
		if !ok {
			all = false
		}
		out[i] = v
	}

	return out, all
}

// Update updates the first or every matching document.
func (b *Backend) Update(_ context.Context, ns backend.Namespace, filter bson.D, update any, many, upsert bool) (backend.UpdateResult, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return backend.UpdateResult{}, err
	}
	if update, err = normalize(update); err != nil {
		return backend.UpdateResult{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	result, _, err := b.update(ns, filter, update, many, upsert, nil, false)

	return result, err
}

// update runs an update under the lock and returns the result and the
// document a findOneAndUpdate returns.
func (b *Backend) update(ns backend.Namespace, filter bson.D, update any, many, upsert bool, sort bson.D, after bool) (backend.UpdateResult, bson.D, error) {
	c := b.coll(ns, upsert)
	found, err := b.matching(c, filter)
	if err != nil {
		return backend.UpdateResult{}, nil, err
	}
	if sort != nil && len(found) > 1 {
		slices.SortStableFunc(found, func(i, j int) int { return compareDocs(c.docs[i], c.docs[j], sort) })
	}
	if !many && len(found) > 1 {
		found = found[:1]
	}
	if len(found) == 0 {
		if !upsert {
			return backend.UpdateResult{}, nil, nil
		}
		seed := seedFromFilter(filter)
		doc, err := apply(seed, update, filter, true)
		if err != nil {
			return backend.UpdateResult{}, nil, err
		}
		doc = withID(doc)
		if doc, err = normalizeDoc(doc); err != nil {
			return backend.UpdateResult{}, nil, err
		}
		if err := c.checkUnique(ns, doc, -1); err != nil {
			return backend.UpdateResult{}, nil, err
		}
		c.docs = append(c.docs, doc)
		id, _ := get(doc, "_id")
		var returned bson.D
		if after {
			returned = doc
		}
		return backend.UpdateResult{Upserted: 1, UpsertedID: id}, returned, nil
	}
	result := backend.UpdateResult{Matched: int64(len(found))}
	var returned bson.D
	for _, at := range found {
		before := c.docs[at]
		doc, err := apply(before, update, filter, false)
		if err != nil {
			return backend.UpdateResult{}, nil, err
		}
		if doc, err = normalizeDoc(doc); err != nil {
			return backend.UpdateResult{}, nil, err
		}
		if id, _ := get(before, "_id"); !func() bool { v, ok := get(doc, "_id"); return ok && equal(v, id) }() {
			return backend.UpdateResult{}, nil, &backend.ServerError{Code: 66, Message: "Performing an update on the path '_id' would modify the immutable field '_id'"}
		}
		if err := c.checkUnique(ns, doc, at); err != nil {
			return backend.UpdateResult{}, nil, err
		}
		if !equal(before, doc) || len(before) != len(doc) {
			result.Modified++
		}
		c.docs[at] = doc
		if after {
			returned = doc
		} else {
			returned = before
		}
	}

	return result, returned, nil
}

// seedFromFilter returns the fields an upsert takes from its filter: the
// top-level equalities.
func seedFromFilter(filter bson.D) bson.D {
	seed := bson.D{}
	for _, e := range filter {
		switch {
		case e.Key == "$and":
			clauses, _ := e.Value.(bson.A)
			for _, clause := range clauses {
				if d, ok := clause.(bson.D); ok {
					for _, inner := range seedFromFilter(d) {
						_ = setPath(&seed, inner.Key, inner.Value)
					}
				}
			}
		case strings.HasPrefix(e.Key, "$"):
		case isOperatorDoc(e.Value):
			d := e.Value.(bson.D)
			if v, ok := get(d, "$eq"); ok && len(d) == 1 {
				_ = setPath(&seed, e.Key, v)
			}
		default:
			if _, isRegex := e.Value.(bson.Regex); !isRegex {
				_ = setPath(&seed, e.Key, e.Value)
			}
		}
	}

	return seed
}

// Replace replaces the first matching document.
func (b *Backend) Replace(_ context.Context, ns backend.Namespace, filter bson.D, document bson.D, upsert bool) (backend.UpdateResult, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return backend.UpdateResult{}, err
	}
	document, err = normalizeDoc(document)
	if err != nil {
		return backend.UpdateResult{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, upsert)
	found, err := b.matching(c, filter)
	if err != nil {
		return backend.UpdateResult{}, err
	}
	if len(found) == 0 {
		if !upsert {
			return backend.UpdateResult{}, nil
		}
		doc := document
		if _, ok := get(doc, "_id"); !ok {
			if id, ok := get(seedFromFilter(filter), "_id"); ok {
				doc = append(bson.D{{Key: "_id", Value: id}}, doc...)
			}
		}
		doc = withID(doc)
		if err := c.checkUnique(ns, doc, -1); err != nil {
			return backend.UpdateResult{}, err
		}
		c.docs = append(c.docs, doc)
		id, _ := get(doc, "_id")
		return backend.UpdateResult{Upserted: 1, UpsertedID: id}, nil
	}
	at := found[0]
	id, _ := get(c.docs[at], "_id")
	doc := bson.D{{Key: "_id", Value: id}}
	for _, e := range document {
		if e.Key != "_id" {
			doc = append(doc, e)
		}
	}
	if err := c.checkUnique(ns, doc, at); err != nil {
		return backend.UpdateResult{}, err
	}
	modified := int64(0)
	if !equal(c.docs[at], doc) || len(c.docs[at]) != len(doc) {
		modified = 1
	}
	c.docs[at] = doc

	return backend.UpdateResult{Matched: 1, Modified: modified}, nil
}

// FindOneAndUpdate updates the first matching document in sort order and
// returns it.
func (b *Backend) FindOneAndUpdate(_ context.Context, ns backend.Namespace, filter bson.D, update any, opts backend.FindAndModify) (bson.Raw, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return nil, err
	}
	if update, err = normalize(update); err != nil {
		return nil, err
	}
	var sort bson.D
	if opts.Sort != nil {
		if sort, err = normalizeDoc(opts.Sort); err != nil {
			return nil, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, doc, err := b.update(ns, filter, update, false, opts.Upsert, sort, opts.ReturnAfter)
	if err != nil || doc == nil {
		return nil, err
	}
	if opts.Projection != nil {
		spec, err := normalizeDoc(opts.Projection)
		if err != nil {
			return nil, err
		}
		if doc, err = project(doc, spec); err != nil {
			return nil, err
		}
	}

	return toRaw(doc)
}

// Delete deletes the first or every matching document.
func (b *Backend) Delete(_ context.Context, ns backend.Namespace, filter bson.D, many bool) (int64, error) {
	filter, err := normalizeFilter(filter)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	found, err := b.matching(c, filter)
	if err != nil || len(found) == 0 {
		return 0, err
	}
	if !many {
		found = found[:1]
	}
	remove := map[int]bool{}
	for _, at := range found {
		remove[at] = true
	}
	kept := make([]bson.D, 0, len(c.docs)-len(found))
	for i, doc := range c.docs {
		if !remove[i] {
			kept = append(kept, doc)
		}
	}
	c.docs = kept

	return int64(len(found)), nil
}

// CreateCollection creates a collection. Creating one that exists with the
// same options isn't an error, as on MongoDB 7 and later.
func (b *Backend) CreateCollection(_ context.Context, ns backend.Namespace, options bson.D) error {
	options, err := normalizeDoc(options)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.coll(ns, false); c != nil {
		if len(options) == 0 && len(c.options) == 0 || equal(options, c.options) {
			return nil
		}
		return &backend.ServerError{Code: 48, Message: "Collection " + ns.String() + " already exists."}
	}
	c := b.coll(ns, true)
	c.options = options
	if _, ok := get(options, "viewOn"); ok {
		c.view = true
	}

	return nil
}

// DropCollection drops a collection.
func (b *Backend) DropCollection(_ context.Context, ns backend.Namespace) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if db := b.databases[ns.Database]; db != nil {
		delete(db, ns.Collection)
	}

	return nil
}

// RenameCollection renames a collection.
func (b *Backend) RenameCollection(_ context.Context, from, to backend.Namespace) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(from, false)
	if c == nil {
		return &backend.ServerError{Code: 26, Message: "Source collection " + from.String() + " does not exist"}
	}
	if b.coll(to, false) != nil {
		return &backend.ServerError{Code: 48, Message: "Target namespace exists"}
	}
	delete(b.databases[from.Database], from.Collection)
	b.coll(to, true)
	b.databases[to.Database][to.Collection] = c

	return nil
}

// ListCollections lists a database's collections.
func (b *Backend) ListCollections(_ context.Context, database string) ([]backend.CollectionInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	infos := []backend.CollectionInfo{}
	for name, c := range b.databases[database] {
		kind := "collection"
		if c.view {
			kind = "view"
		}
		options, err := toRaw(c.options)
		if err != nil {
			return nil, err
		}
		infos = append(infos, backend.CollectionInfo{Name: name, Type: kind, Options: options})
	}
	slices.SortFunc(infos, func(a, b backend.CollectionInfo) int { return strings.Compare(a.Name, b.Name) })

	return infos, nil
}

// ModifyCollection merges options into the collection's, as collMod does.
func (b *Backend) ModifyCollection(_ context.Context, ns backend.Namespace, options bson.D) error {
	options, err := normalizeDoc(options)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	if c == nil {
		return &backend.ServerError{Code: 26, Message: "ns does not exist"}
	}
	for _, e := range options {
		set(&c.options, e.Key, e.Value)
	}

	return nil
}

// DropDatabase drops a database.
func (b *Backend) DropDatabase(_ context.Context, database string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.databases, database)

	return nil
}

// CreateIndex creates an index, refusing a unique one that the existing
// documents break.
func (b *Backend) CreateIndex(_ context.Context, ns backend.Namespace, spec bson.D) error {
	spec, err := normalizeDoc(spec)
	if err != nil {
		return err
	}
	keysValue, _ := get(spec, "key")
	keys, ok := keysValue.(bson.D)
	if !ok || len(keys) == 0 {
		return fmt.Errorf("mongodb: an index needs a key")
	}
	nameValue, _ := get(spec, "name")
	name, _ := nameValue.(string)
	unique, _ := get(spec, "unique")
	sparse, _ := get(spec, "sparse")
	ix := index{name: name, keys: keys, unique: truthy(unique), sparse: truthy(sparse), spec: append(bson.D{{Key: "v", Value: int32(2)}}, spec...)}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, true)
	for _, existing := range c.indexes {
		if existing.name == name {
			if equal(existing.keys, keys) {
				return nil
			}
			return &backend.ServerError{Code: 86, Message: "An existing index has the same name as the requested index"}
		}
		if equal(existing.keys, keys) && existing.unique == ix.unique {
			return &backend.ServerError{Code: 85, Message: "Index already exists with a different name: " + existing.name}
		}
	}
	if ix.unique {
		probe := &collection{indexes: []index{ix}}
		for _, doc := range c.docs {
			if err := probe.checkUnique(ns, doc, -1); err != nil {
				return err
			}
			probe.docs = append(probe.docs, doc)
		}
	}
	c.indexes = append(c.indexes, ix)

	return nil
}

// DropIndex drops the named index.
func (b *Backend) DropIndex(_ context.Context, ns backend.Namespace, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	if c == nil {
		return &backend.ServerError{Code: 26, Message: "ns not found " + ns.String()}
	}
	for i, ix := range c.indexes {
		if ix.name == name && name != "_id_" {
			c.indexes = slices.Delete(c.indexes, i, i+1)
			return nil
		}
	}

	return &backend.ServerError{Code: 27, Message: "index not found with name [" + name + "]"}
}

// ListIndexes lists a collection's indexes.
func (b *Backend) ListIndexes(_ context.Context, ns backend.Namespace) ([]backend.IndexInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, false)
	if c == nil {
		return nil, nil
	}
	infos := make([]backend.IndexInfo, 0, len(c.indexes))
	for _, ix := range c.indexes {
		spec, err := toRaw(ix.spec)
		if err != nil {
			return nil, err
		}
		infos = append(infos, backend.IndexInfo{Name: ix.name, Keys: cloneDoc(ix.keys), Spec: spec})
	}

	return infos, nil
}

// CreateSearchIndex records a search index, which is READY at once.
func (b *Backend) CreateSearchIndex(_ context.Context, ns backend.Namespace, name, kind string, definition any) error {
	normalized, err := normalize(definition)
	if err != nil {
		return err
	}
	def, _ := normalized.(bson.D)
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coll(ns, true)
	for _, ix := range c.search {
		if ix.name == name {
			return &backend.ServerError{Code: 68, Message: "Index " + name + " already exists"}
		}
	}
	if kind == "" {
		kind = "search"
	}
	c.search = append(c.search, searchIndex{name: name, kind: kind, definition: def})

	return nil
}

// UpdateSearchIndex replaces a search index's definition.
func (b *Backend) UpdateSearchIndex(_ context.Context, ns backend.Namespace, name string, definition any) error {
	normalized, err := normalize(definition)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.coll(ns, false); c != nil {
		for i, ix := range c.search {
			if ix.name == name {
				c.search[i].definition, _ = normalized.(bson.D)
				return nil
			}
		}
	}

	return &backend.ServerError{Code: 27, Message: "Search index " + name + " not found"}
}

// DropSearchIndex drops a search index.
func (b *Backend) DropSearchIndex(_ context.Context, ns backend.Namespace, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.coll(ns, false); c != nil {
		for i, ix := range c.search {
			if ix.name == name {
				c.search = slices.Delete(c.search, i, i+1)
				return nil
			}
		}
	}

	return &backend.ServerError{Code: 27, Message: "Search index " + name + " not found"}
}

// ListSearchIndexes lists a collection's search indexes.
func (b *Backend) ListSearchIndexes(_ context.Context, ns backend.Namespace) ([]backend.SearchIndexInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	infos := []backend.SearchIndexInfo{}
	if c := b.coll(ns, false); c != nil {
		for _, ix := range c.search {
			def, err := toRaw(ix.definition)
			if err != nil {
				return nil, err
			}
			infos = append(infos, backend.SearchIndexInfo{Name: ix.name, Type: ix.kind, Status: "READY", Definition: def})
		}
	}

	return infos, nil
}

type txKey struct{}

// Transaction runs fn and restores every database as it was when fn
// returns an error. It doesn't isolate fn from other goroutines.
func (b *Backend) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if ctx.Value(txKey{}) != nil {
		return fn(ctx)
	}
	b.mu.Lock()
	snapshot := make(map[string]map[string]*collection, len(b.databases))
	for name, db := range b.databases {
		copied := make(map[string]*collection, len(db))
		for cname, c := range db {
			copied[cname] = c.clone()
		}
		snapshot[name] = copied
	}
	b.mu.Unlock()
	if err := fn(context.WithValue(ctx, txKey{}, true)); err != nil {
		b.mu.Lock()
		b.databases = snapshot
		b.mu.Unlock()
		return err
	}

	return nil
}

// Collection reports false: there is no driver collection in memory.
func (b *Backend) Collection(backend.Namespace) (*mongo.Collection, bool) {
	return nil, false
}

// Ping always succeeds.
func (b *Backend) Ping(context.Context) error { return nil }

// Close does nothing; the databases stay until the backend is collected.
func (b *Backend) Close(context.Context) error { return nil }

var _ backend.Backend = (*Backend)(nil)
