package mongodb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/reusserdesign/laravel-go-mongodb/internal/codec"
)

// Number is a type Increment and Decrement add.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~float32 | ~float64
}

func (q *Query) writable() error {
	if len(q.groups) > 0 || q.distinct {
		return errors.New("mongodb: a grouped or distinct query can't write")
	}

	return nil
}

// Insert inserts documents: structs, maps, or bson.D values. A struct's
// zero ID is left out, so the server assigns an ObjectID. Inserting no
// documents does nothing.
func (q *Query) Insert(ctx context.Context, documents ...any) error {
	if len(documents) == 0 {
		return nil
	}
	conn, err := q.connection(ctx)
	if err != nil {
		return err
	}
	docs := make([]bson.D, 0, len(documents))
	for _, document := range documents {
		rv := reflect.ValueOf(document)
		if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() != reflect.Uint8 && rv.Type() != reflect.TypeFor[bson.D]() {
			for i := range rv.Len() {
				doc, err := codec.Encode(rv.Index(i).Interface())
				if err != nil {
					return err
				}
				docs = append(docs, doc)
			}
			continue
		}
		doc, err := codec.Encode(document)
		if err != nil {
			return err
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return nil
	}

	return conn.backend.Insert(ctx, conn.namespace(q.collection), docs)
}

// InsertGetID inserts document and returns its _id, an ObjectID unless the
// document has one.
func (q *Query) InsertGetID(ctx context.Context, document any) (any, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return nil, err
	}
	doc, err := codec.Encode(document)
	if err != nil {
		return nil, err
	}
	var id any
	for _, e := range doc {
		if e.Key == "_id" {
			id = e.Value
		}
	}
	if id == nil {
		id = bson.NewObjectID()
		doc = append(bson.D{{Key: "_id", Value: id}}, doc...)
	}

	return id, conn.backend.Insert(ctx, conn.namespace(q.collection), []bson.D{doc})
}

// updateDoc turns values into an update document: keys that start with $
// are operators, and every other key is set with $set.
func updateDoc(values Values) (bson.D, error) {
	update := bson.D{}
	set := bson.D{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		v, err := encode(values[key])
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(key, "$") {
			fields, ok := v.(bson.D)
			if !ok {
				return nil, fmt.Errorf("mongodb: the operator %s takes a document of fields", key)
			}
			update = append(update, bson.E{Key: key, Value: fields})
			continue
		}
		set = append(set, bson.E{Key: codec.Key(key), Value: v})
	}
	if len(set) > 0 {
		update = append(bson.D{{Key: "$set", Value: set}}, update...)
	}

	return update, nil
}

// Update updates every matching document and returns how many changed.
// Keys of values that start with $ are update operators; every other key
// is set:
//
//	n, err := mongodb.Table("users").WhereEq("name", "John").Update(ctx, mongodb.Values{
//		"votes": 1,
//		"$push": bson.M{"tags": "new"},
//	})
func (q *Query) Update(ctx context.Context, values Values) (int64, error) {
	update, err := updateDoc(values)
	if err != nil {
		return 0, err
	}
	if len(update) == 0 {
		return 0, nil
	}

	return q.performUpdate(ctx, update, false)
}

// UpdateRaw applies update, an operator document or an update pipeline
// (bson.A), to every matching document.
func (q *Query) UpdateRaw(ctx context.Context, update any) (int64, error) {
	return q.performUpdate(ctx, update, false)
}

func (q *Query) performUpdate(ctx context.Context, update any, upsert bool) (int64, error) {
	if err := q.writable(); err != nil {
		return 0, err
	}
	conn, err := q.connection(ctx)
	if err != nil {
		return 0, err
	}
	filter, err := q.filter()
	if err != nil {
		return 0, err
	}
	result, err := conn.backend.Update(ctx, conn.namespace(q.collection), filter, update, q.limit != 1, upsert)
	if err != nil {
		return 0, err
	}
	if result.Modified > 0 {
		return result.Modified, nil
	}

	return result.Upserted, nil
}

// Upsert inserts each row, or updates the document whose uniqueBy columns
// match it. update names the columns an existing document takes from the
// row; without it, every column. It returns how many documents were
// inserted or changed.
func (q *Query) Upsert(ctx context.Context, rows []Values, uniqueBy []string, update ...string) (int64, error) {
	conn, err := q.connection(ctx)
	if err != nil {
		return 0, err
	}
	unique := map[string]bool{}
	for _, u := range uniqueBy {
		unique[codec.Key(u)] = true
	}
	updated := map[string]bool{}
	for _, u := range update {
		updated[codec.Key(u)] = true
	}
	var total int64
	ns := conn.namespace(q.collection)
	for _, row := range rows {
		filter, set, setOnInsert := bson.D{}, bson.D{}, bson.D{}
		for _, column := range slices.Sorted(maps.Keys(row)) {
			key := codec.Key(column)
			v, err := encode(row[column])
			if err != nil {
				return total, err
			}
			if unique[key] {
				filter = append(filter, bson.E{Key: key, Value: castKey(key, v)})
			}
			switch {
			case key == "_id":
			case len(update) == 0 || updated[key]:
				set = append(set, bson.E{Key: key, Value: v})
			default:
				setOnInsert = append(setOnInsert, bson.E{Key: key, Value: v})
			}
		}
		operation := bson.D{}
		if len(set) > 0 {
			operation = append(operation, bson.E{Key: "$set", Value: set})
		}
		if len(setOnInsert) > 0 {
			operation = append(operation, bson.E{Key: "$setOnInsert", Value: setOnInsert})
		}
		if len(operation) == 0 {
			operation = bson.D{{Key: "$setOnInsert", Value: filter}}
		}
		result, err := conn.backend.Update(ctx, ns, filter, operation, false, true)
		if err != nil {
			return total, err
		}
		total += result.Modified + result.Upserted
	}

	return total, nil
}

// UpdateOrInsert updates the first document matching attributes with
// values, or inserts attributes and values together.
func (q *Query) UpdateOrInsert(ctx context.Context, attributes, values Values) error {
	matching := q
	for _, column := range slices.Sorted(maps.Keys(attributes)) {
		matching = matching.WhereEq(column, attributes[column])
	}
	update, err := updateDoc(values)
	if err != nil {
		return err
	}
	if len(update) == 0 {
		update = bson.D{{Key: "$set", Value: bson.D{}}}
	}
	_, err = matching.Limit(1).performUpdate(ctx, update, true)

	return err
}

// guarded keeps the documents whose column is missing or not null, as
// Laravel MongoDB's increment does, since $inc fails on null.
func (q *Query) guarded(column string) *Query {
	return q.WhereGroup(func(g *Query) *Query {
		return g.WhereNotExists(column).OrWhereNotNull(column)
	})
}

// Increment adds by to column of every matching document, setting extra
// too, and returns how many changed. A missing column starts at by.
func (q *Query) Increment[N Number](ctx context.Context, column string, by N, extra ...Values) (int64, error) {
	update := bson.D{{Key: "$inc", Value: bson.D{{Key: codec.Key(column), Value: by}}}}
	if len(extra) > 0 {
		set, err := updateDoc(extra[0])
		if err != nil {
			return 0, err
		}
		update = append(update, set...)
	}

	return q.guarded(column).performUpdate(ctx, update, false)
}

// Decrement subtracts by from column of every matching document.
func (q *Query) Decrement[N Number](ctx context.Context, column string, by N, extra ...Values) (int64, error) {
	return q.Increment(ctx, column, -by, extra...)
}

// IncrementEach adds each amount to its column, treating a null or missing
// column as 0, and sets extra.
func (q *Query) IncrementEach(ctx context.Context, columns map[string]any, extra ...Values) (int64, error) {
	stage := bson.D{}
	if len(extra) > 0 {
		for _, column := range slices.Sorted(maps.Keys(extra[0])) {
			v, err := encode(extra[0][column])
			if err != nil {
				return 0, err
			}
			if hasOperator(v) || isFieldPath(v) {
				return 0, fmt.Errorf("mongodb: the value of the extra column %q can't hold a MongoDB operator or a $-prefixed string", column)
			}
			stage = append(stage, bson.E{Key: codec.Key(column), Value: bson.D{{Key: "$literal", Value: v}}})
		}
	}
	for _, column := range slices.Sorted(maps.Keys(columns)) {
		key := codec.Key(column)
		stage = append(stage, bson.E{Key: key, Value: bson.D{{Key: "$add", Value: bson.A{
			columns[column],
			bson.D{{Key: "$ifNull", Value: bson.A{"$" + key, int32(0)}}},
		}}}})
	}

	return q.performUpdate(ctx, bson.A{bson.D{{Key: "$addFields", Value: stage}}}, false)
}

func isFieldPath(v any) bool {
	s, ok := v.(string)

	return ok && strings.HasPrefix(s, "$")
}

// DecrementEach subtracts each amount from its column.
func (q *Query) DecrementEach(ctx context.Context, columns map[string]any, extra ...Values) (int64, error) {
	negated := make(map[string]any, len(columns))
	for column, amount := range columns {
		v, err := combineNegate(amount)
		if err != nil {
			return 0, err
		}
		negated[column] = v
	}

	return q.IncrementEach(ctx, negated, extra...)
}

func combineNegate(v any) (any, error) {
	rv := reflect.ValueOf(v)
	out := reflect.New(rv.Type()).Elem()
	switch {
	case rv.CanInt():
		out.SetInt(-rv.Int())
		return out.Interface(), nil
	case rv.CanUint():
		return -int64(rv.Uint()), nil
	case rv.CanFloat():
		out.SetFloat(-rv.Float())
		return out.Interface(), nil
	}

	return nil, fmt.Errorf("mongodb: DecrementEach takes numbers, but got %T", v)
}

// Multiply multiplies column of every matching document that holds a value
// by factor.
func (q *Query) Multiply(ctx context.Context, column string, factor float64, extra ...Values) (int64, error) {
	update := bson.D{{Key: "$mul", Value: bson.D{{Key: codec.Key(column), Value: factor}}}}
	if len(extra) > 0 {
		set, err := updateDoc(extra[0])
		if err != nil {
			return 0, err
		}
		update = append(update, set...)
	}

	return q.WhereExists(column).WhereNotNull(column).performUpdate(ctx, update, false)
}

// Divide divides column of every matching document by divisor.
func (q *Query) Divide(ctx context.Context, column string, divisor float64, extra ...Values) (int64, error) {
	if divisor == 0 {
		return 0, errors.New("mongodb: Divide can't divide by 0")
	}

	return q.Multiply(ctx, column, 1/divisor, extra...)
}

// isList reports whether v is a slice of values to add one by one, rather
// than one value.
func isList(v any) bool {
	switch v.(type) {
	case nil, []byte, bson.D, bson.Raw:
		return false
	}
	kind := reflect.TypeOf(v).Kind()

	return kind == reflect.Slice || kind == reflect.Array
}

// Push appends value to the array column of every matching document, or
// each element of value when it's a slice.
func (q *Query) Push(ctx context.Context, column string, value any) (int64, error) {
	return q.push(ctx, "$push", column, value)
}

// PushUnique appends value, or each element of a slice, to the array
// column unless the array holds it already, with $addToSet.
func (q *Query) PushUnique(ctx context.Context, column string, value any) (int64, error) {
	return q.push(ctx, "$addToSet", column, value)
}

func (q *Query) push(ctx context.Context, op, column string, value any) (int64, error) {
	v, err := encode(value)
	if err != nil {
		return 0, err
	}
	if isList(value) {
		v = bson.D{{Key: "$each", Value: v}}
	}

	return q.performUpdate(ctx, bson.D{{Key: op, Value: bson.D{{Key: codec.Key(column), Value: v}}}}, false)
}

// Pull removes value from the array column of every matching document, or
// each element of value when it's a slice. A document value with
// operators, such as bson.D{{"$gte", 6}}, removes the elements it matches.
func (q *Query) Pull(ctx context.Context, column string, value any) (int64, error) {
	v, err := encode(value)
	if err != nil {
		return 0, err
	}
	op := "$pull"
	if isList(value) {
		op = "$pullAll"
	}

	return q.performUpdate(ctx, bson.D{{Key: op, Value: bson.D{{Key: codec.Key(column), Value: v}}}}, false)
}

// Unset removes columns from every matching document, as Laravel MongoDB's
// drop and unset do.
func (q *Query) Unset(ctx context.Context, columns ...string) (int64, error) {
	if len(columns) == 0 {
		return 0, nil
	}
	fields := bson.D{}
	for _, column := range columns {
		fields = append(fields, bson.E{Key: codec.Key(column), Value: int32(1)})
	}

	return q.performUpdate(ctx, bson.D{{Key: "$unset", Value: fields}}, false)
}

// Delete deletes every matching document, or only the first when the
// query is limited to one, and returns how many it deleted.
func (q *Query) Delete(ctx context.Context) (int64, error) {
	if err := q.writable(); err != nil {
		return 0, err
	}
	conn, err := q.connection(ctx)
	if err != nil {
		return 0, err
	}
	filter, err := q.filter()
	if err != nil {
		return 0, err
	}

	return conn.backend.Delete(ctx, conn.namespace(q.collection), filter, q.limit != 1)
}

// Truncate deletes every document of the collection, keeping its indexes.
func (q *Query) Truncate(ctx context.Context) error {
	conn, err := q.connection(ctx)
	if err != nil {
		return err
	}
	_, err = conn.backend.Delete(ctx, conn.namespace(q.collection), bson.D{}, true)

	return err
}

// Raw calls fn with the driver's collection, as Laravel MongoDB's raw does
// with a closure, for commands the query builder doesn't write.
func (q *Query) Raw(ctx context.Context, fn func(ctx context.Context, collection *mongo.Collection) error) error {
	conn, err := q.connection(ctx)
	if err != nil {
		return err
	}
	coll, ok := conn.backend.Collection(conn.namespace(q.collection))
	if !ok {
		return errors.New("mongodb: Raw needs a server, but the connection " + conn.name + " keeps its databases in memory")
	}

	return fn(ctx, coll)
}
