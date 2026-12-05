package document

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// Find returns the model of type T whose ID is id. A string of 24 hex
// digits finds an ObjectID.
func Find[T any](ctx context.Context, id any) (T, error) {
	return Query[T]().Find(ctx, id)
}

// FindMany returns the models whose IDs are among ids.
func FindMany[T any](ctx context.Context, ids any) ([]T, error) {
	return Query[T]().FindMany(ctx, ids)
}

// All returns every model of type T.
func All[T any](ctx context.Context) ([]T, error) {
	return Query[T]().Get(ctx)
}

func target[T any](m *T, operation string) (*meta, reflect.Value, error) {
	if m == nil {
		return nil, reflect.Value{}, fmt.Errorf("document: %s needs a model, but got nil", operation)
	}
	meta, err := metaOf[T]()
	if err != nil {
		return nil, reflect.Value{}, err
	}

	return meta, reflect.ValueOf(m).Elem(), nil
}

// byID returns a query on the model with v's ID, soft deleted or not.
func (m *meta) byID(v reflect.Value) *mongodb.Query {
	return m.query().WhereEq("_id", m.idOf(v))
}

// prepare runs the creating hook and fills a new model's ID, timestamps
// and schema version.
func prepare[T any](ctx context.Context, m *meta, model *T) (bson.D, error) {
	v := reflect.ValueOf(model).Elem()
	if hook, ok := any(model).(CreatingHook); ok {
		if err := hook.Creating(ctx); err != nil {
			return nil, err
		}
	}
	if err := m.newID(v); err != nil {
		return nil, err
	}
	now := stampTime(ctx)
	setTime(v, m.createdAt, now, true)
	setTime(v, m.updatedAt, now, true)
	m.stampVersion(v)

	return codec.Encode(model)
}

// Create inserts the model, giving it an ID when its ID is zero (an
// ObjectID, or a version 7 UUID for a uuid.UUID key) and setting
// CreatedAt and UpdatedAt unless they're set.
func Create[T any](ctx context.Context, model *T) error {
	m, _, err := target(model, "Create")
	if err != nil {
		return err
	}
	doc, err := prepare(ctx, m, model)
	if err != nil {
		return err
	}

	return m.query().Insert(ctx, doc)
}

// CreateMany inserts models in one command.
func CreateMany[T any](ctx context.Context, models []T) error {
	if len(models) == 0 {
		return nil
	}
	m, err := metaOf[T]()
	if err != nil {
		return err
	}
	docs := make([]any, len(models))
	for i := range models {
		if docs[i], err = prepare(ctx, m, &models[i]); err != nil {
			return err
		}
	}

	return m.query().Insert(ctx, docs...)
}

// Save inserts a model with a zero ID, and otherwise writes every field of
// the model to its document, refreshing UpdatedAt.
func Save[T any](ctx context.Context, model *T) error {
	m, v, err := target(model, "Save")
	if err != nil {
		return err
	}
	if m.idIsZero(v) {
		return Create(ctx, model)
	}
	setTime(v, m.updatedAt, stampTime(ctx), false)
	doc, err := codec.Encode(model)
	if err != nil {
		return err
	}
	values := mongodb.Values{}
	for _, e := range doc {
		if e.Key != "_id" {
			values[e.Key] = e.Value
		}
	}
	if hook, ok := any(model).(UpdatingHook); ok {
		if err := hook.Updating(ctx, values); err != nil {
			return err
		}
	}
	_, err = m.byID(v).Update(ctx, values)
	if err != nil {
		return err
	}

	return nil
}

// Update sets values on the model's document, with updated_at, then
// reloads the model. Keys that start with $ are update operators:
//
//	err := document.Update(ctx, &post, mongodb.Values{"title": "New", "$push": bson.M{"tags": "go"}})
func Update[T any](ctx context.Context, model *T, values mongodb.Values) error {
	m, v, err := target(model, "Update")
	if err != nil {
		return err
	}
	if m.idIsZero(v) {
		return errors.New("document: Update needs a model with an ID: create it first")
	}
	values = maps.Clone(values)
	if hook, ok := any(model).(UpdatingHook); ok {
		if err := hook.Updating(ctx, values); err != nil {
			return err
		}
	}
	if _, err := m.byID(v).Update(ctx, m.touch(ctx, values)); err != nil {
		return err
	}

	return Refresh(ctx, model)
}

// Increment adds by to column of the model, with updated_at, and reloads
// the model.
func Increment[T any, N mongodb.Number](ctx context.Context, model *T, column string, by N) error {
	m, v, err := target(model, "Increment")
	if err != nil {
		return err
	}
	if _, err := m.byID(v).Increment(ctx, column, by, m.touch(ctx, mongodb.Values{})); err != nil {
		return err
	}

	return Refresh(ctx, model)
}

// Decrement subtracts by from column of the model.
func Decrement[T any, N mongodb.Number](ctx context.Context, model *T, column string, by N) error {
	return Increment(ctx, model, column, -by)
}

// Push appends value, or each element of a slice, to the array column of
// the model's document and reloads the model, as $model->push() does.
func Push[T any](ctx context.Context, model *T, column string, value any) error {
	return arrayWrite(ctx, model, "Push", func(q *mongodb.Query) (int64, error) { return q.Push(ctx, column, value) })
}

// PushUnique appends value, or each element of a slice, unless the array
// holds it already, as $model->push($column, $value, true) does.
func PushUnique[T any](ctx context.Context, model *T, column string, value any) error {
	return arrayWrite(ctx, model, "PushUnique", func(q *mongodb.Query) (int64, error) { return q.PushUnique(ctx, column, value) })
}

// Pull removes value, or each element of a slice, from the array column.
func Pull[T any](ctx context.Context, model *T, column string, value any) error {
	return arrayWrite(ctx, model, "Pull", func(q *mongodb.Query) (int64, error) { return q.Pull(ctx, column, value) })
}

// Unset removes columns from the model's document, as $model->unset() and
// drop() do.
func Unset[T any](ctx context.Context, model *T, columns ...string) error {
	return arrayWrite(ctx, model, "Unset", func(q *mongodb.Query) (int64, error) { return q.Unset(ctx, columns...) })
}

func arrayWrite[T any](ctx context.Context, model *T, operation string, write func(q *mongodb.Query) (int64, error)) error {
	m, v, err := target(model, operation)
	if err != nil {
		return err
	}
	if m.idIsZero(v) {
		return fmt.Errorf("document: %s needs a model with an ID: create it first", operation)
	}
	if _, err := write(m.byID(v)); err != nil {
		return err
	}

	return Refresh(ctx, model)
}

// Delete deletes the model, or soft deletes it when it has a DeletedAt
// field, setting the field.
func Delete[T any](ctx context.Context, model *T) error {
	m, v, err := target(model, "Delete")
	if err != nil {
		return err
	}
	if hook, ok := any(model).(DeletingHook); ok {
		if err := hook.Deleting(ctx); err != nil {
			return err
		}
	}
	if m.softDeletes() {
		now := stampTime(ctx)
		if _, err := m.byID(v).Update(ctx, m.touch(ctx, mongodb.Values{m.deletedAt.Key: now})); err != nil {
			return err
		}
		setTime(v, m.deletedAt, now, false)
		setTime(v, m.updatedAt, now, false)
		return nil
	}
	_, err = m.byID(v).Limit(1).Delete(ctx)

	return err
}

// ForceDelete deletes the model's document, even with soft deletes.
func ForceDelete[T any](ctx context.Context, model *T) error {
	m, v, err := target(model, "ForceDelete")
	if err != nil {
		return err
	}
	_, err = m.byID(v).Limit(1).Delete(ctx)

	return err
}

// Restore restores a soft deleted model.
func Restore[T any](ctx context.Context, model *T) error {
	m, v, err := target(model, "Restore")
	if err != nil {
		return err
	}
	if !m.softDeletes() {
		return fmt.Errorf("document: %s has no DeletedAt field to restore", m.typ.Name())
	}
	if _, err := m.byID(v).Update(ctx, m.touch(ctx, mongodb.Values{m.deletedAt.Key: nil})); err != nil {
		return err
	}
	codec.FieldOf(v, m.deletedAt.Index).SetZero()

	return nil
}

// Trashed reports whether the model is soft deleted.
func Trashed[T any](model *T) bool {
	m, v, err := target(model, "Trashed")
	if err != nil || !m.softDeletes() {
		return false
	}

	return !codec.FieldOf(v, m.deletedAt.Index).IsZero()
}

// Refresh reloads the model from its document, soft deleted or not.
func Refresh[T any](ctx context.Context, model *T) error {
	fresh, err := Fresh(ctx, model)
	if err != nil {
		return err
	}
	m, v, _ := target(model, "Refresh")
	for _, f := range m.s.Relations {
		codec.FieldOf(reflect.ValueOf(&fresh).Elem(), f.Index).Set(codec.FieldOf(v, f.Index))
	}
	*model = fresh

	return nil
}

// Fresh returns a newly read copy of the model.
func Fresh[T any](ctx context.Context, model *T) (T, error) {
	var zero T
	m, v, err := target(model, "Fresh")
	if err != nil {
		return zero, err
	}

	return Query[T]().WithTrashed().Find(ctx, m.idOf(v))
}

// Destroy deletes the models of type T with ids, or soft deletes them, and
// returns how many it deleted.
func Destroy[T any](ctx context.Context, ids ...any) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	return Query[T]().WhereIn("_id", ids).Delete(ctx)
}

// FirstOrCreate returns the first model matching attributes, or creates
// one from attributes and values, reporting whether it created one.
func FirstOrCreate[T any](ctx context.Context, attributes, values mongodb.Values) (T, bool, error) {
	var zero T
	q := Query[T]()
	for _, k := range slices.Sorted(maps.Keys(attributes)) {
		q = q.WhereEq(k, attributes[k])
	}
	found, err := q.First(ctx)
	if err == nil {
		return found, false, nil
	}
	if !isNotFound(err) {
		return zero, false, err
	}
	model, err := fromValues[T](attributes, values)
	if err != nil {
		return zero, false, err
	}
	if err := Create(ctx, &model); err != nil {
		return zero, false, err
	}

	return model, true, nil
}

// UpdateOrCreate updates the first model matching attributes with values,
// or creates one from both, reporting whether it created one.
func UpdateOrCreate[T any](ctx context.Context, attributes, values mongodb.Values) (T, bool, error) {
	found, created, err := FirstOrCreate[T](ctx, attributes, values)
	if err != nil || created {
		return found, created, err
	}

	return found, false, Update(ctx, &found, values)
}

// fromValues builds a model from column values.
func fromValues[T any](sets ...mongodb.Values) (T, error) {
	var model T
	doc := bson.D{}
	for _, values := range sets {
		for _, k := range slices.Sorted(maps.Keys(values)) {
			v, err := codec.Value(values[k])
			if err != nil {
				return model, err
			}
			doc = append(doc, bson.E{Key: k, Value: v})
		}
	}
	raw, err := bson.Marshal(doc)
	if err != nil {
		return model, err
	}

	return model, codec.Decode(raw, &model)
}

// Is reports whether a and b are the same model: the same ID.
func Is[T any](a, b *T) bool {
	if a == nil || b == nil {
		return false
	}
	m, err := metaOf[T]()
	if err != nil {
		return false
	}
	va, vb := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()

	return !m.idIsZero(va) && keyString(m.idOf(va)) == keyString(m.idOf(vb))
}

// IDs returns the IDs of models.
func IDs[T any](models []T) []any {
	m, err := metaOf[T]()
	if err != nil {
		return nil
	}
	out := make([]any, len(models))
	for i := range models {
		out[i] = m.idOf(reflect.ValueOf(&models[i]).Elem())
	}

	return out
}
