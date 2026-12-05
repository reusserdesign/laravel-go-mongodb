package document

import (
	"context"
	"fmt"
	"reflect"
	"uuid"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

func embedded[T any](parent *T, relationName, operation string) (*meta, reflect.Value, codec.Field, error) {
	m, v, err := target(parent, operation)
	if err != nil {
		return nil, v, codec.Field{}, err
	}
	f, ok := m.s.Relation(relationName)
	if !ok || !f.Relation.Stored() {
		return nil, v, codec.Field{}, fmt.Errorf("document: %s has no embeds_one or embeds_many relationship %s", m.typ.Name(), relationName)
	}
	if m.idIsZero(v) {
		return nil, v, codec.Field{}, fmt.Errorf("document: %s needs a parent with an ID: create it first", operation)
	}

	return m, v, f, nil
}

// embeddedID returns the child's _id field, giving it a new ID when it's
// zero, and reports whether it was new.
func embeddedID(child reflect.Value) (reflect.Value, bool, bool) {
	f, ok := codec.Of(child.Type()).ID()
	if !ok {
		return reflect.Value{}, false, false
	}
	field := codec.FieldOf(child, f.Index)
	if !field.IsZero() {
		return field, true, false
	}
	switch {
	case field.Type() == reflect.TypeFor[bson.ObjectID]():
		field.Set(reflect.ValueOf(bson.NewObjectID()))
	case field.Type() == reflect.TypeFor[uuid.UUID]():
		field.Set(reflect.ValueOf(uuid.NewV7()))
	case field.Kind() == reflect.String:
		field.SetString(bson.NewObjectID().Hex())
	default:
		return field, true, false
	}

	return field, true, true
}

// SaveEmbedded saves child inside the parent's embeds_one or embeds_many
// relationship, and in the parent's field. A child without an ID is new:
// it gets an ObjectID, and embeds_many appends it with $push. A child with
// an ID replaces the embedded document with that ID in place. Children
// with CreatedAt and UpdatedAt fields get them stamped, as Laravel MongoDB
// does for embedded models:
//
//	err := document.SaveEmbedded(ctx, &user, "addresses", &Address{City: "Milwaukee"})
func SaveEmbedded[T, E any](ctx context.Context, parent *T, relationName string, child *E) error {
	m, v, f, err := embedded(parent, relationName, "SaveEmbedded")
	if err != nil {
		return err
	}
	if child == nil {
		return fmt.Errorf("document: SaveEmbedded needs a child, but got nil")
	}
	if elemStruct(f.Type) != reflect.TypeFor[E]() {
		return fmt.Errorf("document: %s.%s embeds %s, not %s", m.typ.Name(), f.Name, elemStruct(f.Type).Name(), reflect.TypeFor[E]().Name())
	}
	cv := reflect.ValueOf(child).Elem()
	idField, hasID, created := embeddedID(cv)
	cs := codec.Of(cv.Type())
	now := stampTime(ctx)
	if createdAt, ok := cs.Field("created_at"); ok {
		setTime(cv, &createdAt, now, true)
	}
	if updatedAt, ok := cs.Field("updated_at"); ok {
		setTime(cv, &updatedAt, now, false)
	}
	doc, err := codec.Encode(child)
	if err != nil {
		return err
	}
	q := m.byID(v)
	field := codec.FieldOf(v, f.Index)
	touch := bson.D{}
	if m.updatedAt != nil {
		touch = bson.D{{Key: m.updatedAt.Key, Value: now}}
	}
	switch f.Relation.Kind {
	case "embeds_one":
		if _, err := q.UpdateRaw(ctx, bson.D{{Key: "$set", Value: append(bson.D{{Key: f.Key, Value: doc}}, touch...)}}); err != nil {
			return err
		}
		if field.Kind() == reflect.Pointer {
			copied := reflect.New(cv.Type())
			copied.Elem().Set(cv)
			field.Set(copied)
		} else {
			field.Set(cv)
		}
	default:
		index := -1
		if hasID && !created {
			index = indexOf(field, idField.Interface())
		}
		if index < 0 {
			update := bson.D{{Key: "$push", Value: bson.D{{Key: f.Key, Value: doc}}}}
			if len(touch) > 0 {
				update = append(update, bson.E{Key: "$set", Value: touch})
			}
			if _, err := q.UpdateRaw(ctx, update); err != nil {
				return err
			}
			item := cv
			if field.Type().Elem().Kind() == reflect.Pointer {
				item = reflect.New(cv.Type())
				item.Elem().Set(cv)
			}
			field.Set(reflect.Append(field, item))
		} else {
			id := codec.CastID(idField.Interface())
			if _, err := q.WhereEq(f.Key+"._id", id).UpdateRaw(ctx, bson.D{{Key: "$set", Value: append(bson.D{{Key: f.Key + ".$", Value: doc}}, touch...)}}); err != nil {
				return err
			}
			item := field.Index(index)
			if item.Kind() == reflect.Pointer {
				copied := reflect.New(cv.Type())
				copied.Elem().Set(cv)
				item.Set(copied)
			} else {
				item.Set(cv)
			}
		}
	}
	setTime(v, m.updatedAt, now, false)

	return nil
}

// indexOf returns the index of the element of the slice field whose ID is
// id, or -1.
func indexOf(field reflect.Value, id any) int {
	for i := range field.Len() {
		item := field.Index(i)
		if item.Kind() == reflect.Pointer {
			if item.IsNil() {
				continue
			}
			item = item.Elem()
		}
		if f, ok := codec.Of(item.Type()).ID(); ok && keyString(codec.FieldOf(item, f.Index).Interface()) == keyString(id) {
			return i
		}
	}

	return -1
}

// DestroyEmbedded removes the embedded documents with ids from the
// parent's embeds_many relationship, or all of them when ids is empty, and
// removes an embeds_one document, in the database and in the parent's
// field, as Laravel MongoDB's destroy and dissociate do.
func DestroyEmbedded[T any](ctx context.Context, parent *T, relationName string, ids ...any) error {
	m, v, f, err := embedded(parent, relationName, "DestroyEmbedded")
	if err != nil {
		return err
	}
	q := m.byID(v)
	field := codec.FieldOf(v, f.Index)
	if f.Relation.Kind == "embeds_one" {
		if _, err := q.Unset(ctx, f.Key); err != nil {
			return err
		}
		field.SetZero()
		return nil
	}
	if len(ids) == 0 {
		if _, err := q.UpdateRaw(ctx, bson.D{{Key: "$set", Value: bson.D{{Key: f.Key, Value: bson.A{}}}}}); err != nil {
			return err
		}
		field.Set(reflect.MakeSlice(field.Type(), 0, 0))
		return nil
	}
	cast := make(bson.A, 0, len(ids)*2)
	remove := map[string]bool{}
	for _, id := range ids {
		cast = append(cast, variants([]any{id})...)
		remove[keyString(id)] = true
	}
	if _, err := q.Pull(ctx, f.Key, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: cast}}}}); err != nil {
		return err
	}
	kept := reflect.MakeSlice(field.Type(), 0, field.Len())
	for i := range field.Len() {
		item := field.Index(i)
		elem := item
		if elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		if idf, ok := codec.Of(elem.Type()).ID(); ok && remove[keyString(codec.FieldOf(elem, idf.Index).Interface())] {
			continue
		}
		kept = reflect.Append(kept, item)
	}
	field.Set(kept)

	return nil
}
