package document

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"uuid"

	"go.laravel.com/db"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

func isNotFound(err error) bool {
	var notFound *db.NotFoundError

	return errors.As(err, &notFound)
}

// keyString returns a key as text, so an ObjectID and its hex string match.
func keyString(v any) string {
	switch k := v.(type) {
	case bson.ObjectID:
		return k.Hex()
	case string:
		return k
	case uuid.UUID:
		return k.String()
	case bson.Binary:
		if k.Subtype == bson.TypeBinaryUUID && len(k.Data) == 16 {
			var id uuid.UUID
			copy(id[:], k.Data)
			return id.String()
		}
	case nil:
		return ""
	}

	return fmt.Sprint(v)
}

// storedKey returns a key as relationship arrays keep it: an ObjectID as
// its hex string, as Laravel MongoDB's getKey does.
func storedKey(v any) any {
	if oid, ok := v.(bson.ObjectID); ok {
		return oid.Hex()
	}

	return v
}

// variants returns keys in both the forms a document may hold them, so a
// key stored as an ObjectID matches its hex string and the other way round.
func variants(keys []any) bson.A {
	out := bson.A{}
	seen := map[string]bool{}
	add := func(v any) {
		id := fmt.Sprintf("%T:%s", v, keyString(v))
		if !seen[id] {
			seen[id] = true
			out = append(out, v)
		}
	}
	for _, k := range keys {
		if k == nil {
			continue
		}
		add(k)
		switch key := k.(type) {
		case string:
			if oid, ok := codec.ObjectID(key); ok {
				add(oid)
			}
		case bson.ObjectID:
			add(key.Hex())
		}
	}

	return out
}

func rawValue(raw bson.Raw, key string) (any, bool) {
	v, err := raw.LookupErr(strings.Split(key, ".")...)
	if err != nil {
		return nil, false
	}
	var out any
	if err := bson.UnmarshalValue(v.Type, v.Value, &out); err != nil {
		return nil, false
	}

	return out, true
}

func rawList(raw bson.Raw, key string) []any {
	v, ok := rawValue(raw, key)
	if !ok {
		return nil
	}
	if list, ok := v.(bson.A); ok {
		return list
	}

	return []any{v}
}

// relation is a relationship field and what it needs to load.
type relation struct {
	field   codec.Field
	kind    string
	related *meta
	// local is the parent's key and remote the related model's: the
	// foreign key and _id for belongs_to, _id and the foreign key for
	// has_one and has_many, and the two arrays of IDs for
	// belongs_to_many.
	local, remote string
}

func elemStruct(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}

	return t
}

func (m *meta) relation(name string) (*relation, error) {
	f, ok := m.s.Relation(name)
	if !ok {
		return nil, fmt.Errorf("document: %s has no relationship %s: tag a field with model:\"belongs_to\", has_one, has_many, belongs_to_many, embeds_one or embeds_many", m.typ.Name(), name)
	}
	r := &relation{field: f, kind: f.Relation.Kind}
	if f.Relation.Stored() {
		return r, nil
	}
	related, err := metaFor(elemStruct(f.Type))
	if err != nil {
		return nil, err
	}
	r.related = related
	opts := f.Relation.Options
	switch r.kind {
	case "belongs_to":
		r.local = cmp.Or(opts["foreign_key"], db.ColumnName(f.Name)+"_id")
		r.remote = cmp.Or(opts["owner_key"], "_id")
	case "has_one", "has_many":
		r.local = cmp.Or(opts["local_key"], "_id")
		r.remote = cmp.Or(opts["foreign_key"], db.ColumnName(m.typ.Name())+"_id")
	case "belongs_to_many":
		r.local = cmp.Or(opts["related_key"], db.ColumnName(related.typ.Name())+"_ids")
		r.remote = cmp.Or(opts["foreign_key"], db.ColumnName(m.typ.Name())+"_ids")
	default:
		return nil, fmt.Errorf("document: %s.%s has the unknown relationship %q", m.typ.Name(), f.Name, r.kind)
	}
	r.local, r.remote = codec.Key(r.local), codec.Key(r.remote)

	return r, nil
}

// query returns a query on the related collection that leaves out soft
// deleted models.
func (r *relation) query() *mongodb.Query {
	q := r.related.query()
	if r.related.softDeletes() {
		q = q.WhereNull(r.related.deletedAt.Key)
	}

	return q
}

// loadRelations loads the named relationships of models, a slice of the
// model type of m whose documents are raws. A name such as comments.author
// loads a relationship of the related models too.
func loadRelations(ctx context.Context, m *meta, models reflect.Value, raws []bson.Raw, names []string) error {
	nested := map[string][]string{}
	var order []string
	for _, name := range names {
		head, rest, _ := strings.Cut(name, ".")
		if _, ok := nested[head]; !ok {
			order = append(order, head)
			nested[head] = nil
		}
		if rest != "" {
			nested[head] = append(nested[head], rest)
		}
	}
	for _, name := range order {
		r, err := m.relation(name)
		if err != nil {
			return err
		}
		if r.related == nil {
			continue
		}
		if err := r.load(ctx, models, raws, nested[name]); err != nil {
			return err
		}
	}

	return nil
}

func (r *relation) load(ctx context.Context, models reflect.Value, raws []bson.Raw, nested []string) error {
	var keys []any
	for _, raw := range raws {
		if r.kind == "belongs_to_many" {
			keys = append(keys, rawList(raw, r.local)...)
			continue
		}
		if v, ok := rawValue(raw, r.local); ok {
			keys = append(keys, v)
		}
	}
	related := reflect.MakeSlice(reflect.SliceOf(r.related.typ), 0, 0)
	var relatedRaws []bson.Raw
	if candidates := variants(keys); len(candidates) > 0 {
		var err error
		column := r.remote
		if r.kind == "belongs_to_many" {
			column = "_id"
		}
		relatedRaws, err = r.query().WhereIn(column, candidates).Get[bson.Raw](ctx)
		if err != nil {
			return err
		}
		related = reflect.MakeSlice(reflect.SliceOf(r.related.typ), len(relatedRaws), len(relatedRaws))
		for i, raw := range relatedRaws {
			item := related.Index(i)
			if err := codec.Decode(raw, item.Addr().Interface()); err != nil {
				return err
			}
			r.related.migrate(item)
		}
		if len(nested) > 0 {
			if err := loadRelations(ctx, r.related, related, relatedRaws, nested); err != nil {
				return err
			}
		}
	}
	byID := map[string]int{}
	for i := range related.Len() {
		byID[keyString(r.related.idOf(related.Index(i)))] = i
	}
	byKey := map[string][]int{}
	for i, raw := range relatedRaws {
		for _, v := range rawList(raw, r.remote) {
			byKey[keyString(v)] = append(byKey[keyString(v)], i)
		}
	}
	for i, raw := range raws {
		var matched []int
		switch r.kind {
		case "belongs_to_many":
			seen := map[int]bool{}
			for _, k := range rawList(raw, r.local) {
				if at, ok := byID[keyString(k)]; ok && !seen[at] {
					seen[at] = true
					matched = append(matched, at)
				}
			}
		default:
			if v, ok := rawValue(raw, r.local); ok {
				matched = byKey[keyString(v)]
			}
		}
		assign(codec.FieldOf(models.Index(i), r.field.Index), related, matched)
	}

	return nil
}

// assign sets a relationship field to the related models at indexes.
func assign(field reflect.Value, related reflect.Value, indexes []int) {
	t := field.Type()
	switch t.Kind() {
	case reflect.Slice:
		out := reflect.MakeSlice(t, 0, len(indexes))
		for _, at := range indexes {
			item := related.Index(at)
			if t.Elem().Kind() == reflect.Pointer {
				ptr := reflect.New(item.Type())
				ptr.Elem().Set(item)
				item = ptr
			}
			out = reflect.Append(out, item)
		}
		field.Set(out)
	case reflect.Pointer:
		if len(indexes) == 0 {
			field.SetZero()
			return
		}
		ptr := reflect.New(t.Elem())
		ptr.Elem().Set(related.Index(indexes[0]))
		field.Set(ptr)
	default:
		if len(indexes) == 0 {
			field.SetZero()
			return
		}
		field.Set(related.Index(indexes[0]))
	}
}

// Load loads the named relationships of a model.
func Load[T any](ctx context.Context, model *T, relations ...string) error {
	m, v, err := target(model, "Load")
	if err != nil {
		return err
	}
	slice := reflect.MakeSlice(reflect.SliceOf(m.typ), 1, 1)
	slice.Index(0).Set(v)
	if err := loadMany(ctx, m, slice, relations); err != nil {
		return err
	}
	v.Set(slice.Index(0))

	return nil
}

// LoadMany loads the named relationships of models in one query per
// relationship.
func LoadMany[T any](ctx context.Context, models []T, relations ...string) error {
	m, err := metaOf[T]()
	if err != nil {
		return err
	}

	return loadMany(ctx, m, reflect.ValueOf(models), relations)
}

func loadMany(ctx context.Context, m *meta, models reflect.Value, relations []string) error {
	if models.Len() == 0 || len(relations) == 0 {
		return nil
	}
	ids := make([]any, models.Len())
	for i := range models.Len() {
		ids[i] = m.idOf(models.Index(i))
	}
	raws, err := m.query().WhereIn("_id", ids).Get[bson.Raw](ctx)
	if err != nil {
		return err
	}
	byID := map[string]bson.Raw{}
	for _, raw := range raws {
		if v, ok := rawValue(raw, "_id"); ok {
			byID[keyString(v)] = raw
		}
	}
	ordered := make([]bson.Raw, models.Len())
	for i, id := range ids {
		ordered[i] = byID[keyString(id)]
		if ordered[i] == nil {
			ordered[i] = bson.Raw{5, 0, 0, 0, 0}
		}
	}

	return loadRelations(ctx, m, models, ordered, relations)
}

// CreateRelated creates related as a model of the parent's relationship:
// for has_one and has_many it sets the foreign key to the parent's key, for
// belongs_to_many it attaches the new model, and for embeds_one and
// embeds_many it saves related inside the parent.
func CreateRelated[T, R any](ctx context.Context, parent *T, relationName string, related *R) error {
	m, v, err := target(parent, "CreateRelated")
	if err != nil {
		return err
	}
	r, err := m.relation(relationName)
	if err != nil {
		return err
	}
	if r.related == nil {
		return SaveEmbedded(ctx, parent, relationName, related)
	}
	if r.related.typ != reflect.TypeFor[R]() {
		return fmt.Errorf("document: %s.%s holds %s, not %s", m.typ.Name(), r.field.Name, r.related.typ.Name(), reflect.TypeFor[R]().Name())
	}
	switch r.kind {
	case "has_one", "has_many":
		local, ok := keyOf(m, v, r.local)
		if !ok {
			return fmt.Errorf("document: CreateRelated needs %s's %s", m.typ.Name(), r.local)
		}
		f, ok := r.related.s.Field(r.remote)
		if !ok {
			return fmt.Errorf("document: %s has no field for %s", r.related.typ.Name(), r.remote)
		}
		if err := setKey(codec.FieldOf(reflect.ValueOf(related).Elem(), f.Index), local); err != nil {
			return err
		}
		return Create(ctx, related)
	case "belongs_to_many":
		if err := Create(ctx, related); err != nil {
			return err
		}
		return Attach(ctx, parent, relationName, r.related.idOf(reflect.ValueOf(related).Elem()))
	}

	return fmt.Errorf("document: CreateRelated doesn't create the %s of a %s relationship: create it, then set the parent's foreign key", r.field.Name, r.kind)
}

func keyOf(m *meta, v reflect.Value, key string) (any, bool) {
	if key == "_id" {
		return m.idOf(v), !m.idIsZero(v)
	}
	f, ok := m.s.Field(key)
	if !ok {
		return nil, false
	}

	return codec.FieldOf(v, f.Index).Interface(), true
}

// setKey sets field to key, converting between an ObjectID and its hex.
func setKey(field reflect.Value, key any) error {
	value := reflect.ValueOf(key)
	switch {
	case value.Type().AssignableTo(field.Type()):
		field.Set(value)
	case field.Kind() == reflect.String:
		field.SetString(keyString(key))
	case field.Type() == reflect.TypeFor[bson.ObjectID]():
		oid, ok := codec.ObjectID(keyString(key))
		if !ok {
			return fmt.Errorf("document: %v isn't an ObjectID", key)
		}
		field.Set(reflect.ValueOf(oid))
	case field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.String:
		s := keyString(key)
		field.Set(reflect.ValueOf(&s))
	default:
		return fmt.Errorf("document: can't put a %T key in a %s field", key, field.Type())
	}

	return nil
}

func manyToMany[T any](parent *T, relationName, operation string) (*meta, reflect.Value, *relation, error) {
	m, v, err := target(parent, operation)
	if err != nil {
		return nil, v, nil, err
	}
	r, err := m.relation(relationName)
	if err != nil {
		return nil, v, nil, err
	}
	if r.kind != "belongs_to_many" {
		return nil, v, nil, fmt.Errorf("document: %s works on belongs_to_many relationships, but %s.%s is %s", operation, m.typ.Name(), r.field.Name, r.kind)
	}
	if m.idIsZero(v) {
		return nil, v, nil, fmt.Errorf("document: %s needs a parent with an ID: create it first", operation)
	}

	return m, v, r, nil
}

func storedKeys(ids []any) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = storedKey(id)
	}

	return out
}

// Attach relates the parent to the models with ids through a
// belongs_to_many relationship, adding each side's ID to the other's
// array, as Laravel MongoDB's attach does.
func Attach[T any](ctx context.Context, parent *T, relationName string, ids ...any) error {
	m, v, r, err := manyToMany(parent, relationName, "Attach")
	if err != nil || len(ids) == 0 {
		return err
	}
	keys := storedKeys(ids)
	if _, err := m.byID(v).PushUnique(ctx, r.local, keys); err != nil {
		return err
	}
	if _, err := r.related.query().WhereIn("_id", variants(keys)).PushUnique(ctx, r.remote, storedKey(m.idOf(v))); err != nil {
		return err
	}

	return refreshKeys(ctx, parent)
}

// Detach removes the relation between the parent and the models with ids,
// or every related model when ids is empty.
func Detach[T any](ctx context.Context, parent *T, relationName string, ids ...any) error {
	m, v, r, err := manyToMany(parent, relationName, "Detach")
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		raw, err := m.byID(v).First[bson.Raw](ctx)
		if err != nil {
			return err
		}
		ids = rawList(raw, r.local)
		if len(ids) == 0 {
			return nil
		}
	}
	keys := storedKeys(ids)
	if _, err := m.byID(v).Pull(ctx, r.local, variants(keys)); err != nil {
		return err
	}
	if _, err := r.related.query().WhereIn("_id", variants(keys)).Pull(ctx, r.remote, variants([]any{storedKey(m.idOf(v))})); err != nil {
		return err
	}

	return refreshKeys(ctx, parent)
}

// Sync makes ids the only models related to the parent, attaching and
// detaching as needed.
func Sync[T any](ctx context.Context, parent *T, relationName string, ids ...any) error {
	m, v, r, err := manyToMany(parent, relationName, "Sync")
	if err != nil {
		return err
	}
	raw, err := m.byID(v).First[bson.Raw](ctx)
	if err != nil {
		return err
	}
	current := map[string]any{}
	for _, k := range rawList(raw, r.local) {
		current[keyString(k)] = k
	}
	wanted := map[string]bool{}
	var attach []any
	for _, id := range ids {
		key := keyString(id)
		wanted[key] = true
		if _, ok := current[key]; !ok {
			attach = append(attach, id)
		}
	}
	var detach []any
	for key, k := range current {
		if !wanted[key] {
			detach = append(detach, k)
		}
	}
	slices.SortFunc(detach, func(a, b any) int { return strings.Compare(keyString(a), keyString(b)) })
	if len(detach) > 0 {
		if err := Detach(ctx, parent, relationName, detach...); err != nil {
			return err
		}
	}

	return Attach(ctx, parent, relationName, attach...)
}

// refreshKeys reloads the parent's stored fields, keeping its loaded
// relationships, so a field holding the IDs array sees the change.
func refreshKeys[T any](ctx context.Context, parent *T) error {
	err := Refresh(ctx, parent)
	if isNotFound(err) {
		return nil
	}

	return err
}
