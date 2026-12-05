package memory

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// normalize returns v as the driver decodes it: documents as bson.D, arrays
// as bson.A, times as bson.DateTime, and Go integers as int32 or int64, so
// every value the backend keeps or compares has one representation.
func normalize(v any) (any, error) {
	data, err := bson.Marshal(bson.D{{Key: "v", Value: v}})
	if err != nil {
		return nil, err
	}
	var doc bson.D
	if err := bson.Unmarshal(data, &doc); err != nil {
		return nil, err
	}

	return doc[0].Value, nil
}

func normalizeDoc(d bson.D) (bson.D, error) {
	v, err := normalize(d)
	if err != nil {
		return nil, err
	}
	doc, _ := v.(bson.D)

	return doc, nil
}

func toRaw(d bson.D) (bson.Raw, error) {
	if d == nil {
		d = bson.D{}
	}

	return bson.Marshal(d)
}

// clone copies documents and arrays deeply, so a stored document never
// shares memory with one a caller holds.
func clone(v any) any {
	switch t := v.(type) {
	case bson.D:
		out := make(bson.D, len(t))
		for i, e := range t {
			out[i] = bson.E{Key: e.Key, Value: clone(e.Value)}
		}
		return out
	case bson.A:
		out := make(bson.A, len(t))
		for i, item := range t {
			out[i] = clone(item)
		}
		return out
	case bson.Binary:
		return bson.Binary{Subtype: t.Subtype, Data: append([]byte(nil), t.Data...)}
	}

	return v
}

func cloneDoc(d bson.D) bson.D {
	out, _ := clone(d).(bson.D)

	return out
}

// get returns the value of key in d.
func get(d bson.D, key string) (any, bool) {
	for _, e := range d {
		if e.Key == key {
			return e.Value, true
		}
	}

	return nil, false
}

// set replaces or appends key in d.
func set(d *bson.D, key string, value any) {
	for i, e := range *d {
		if e.Key == key {
			(*d)[i].Value = value
			return
		}
	}
	*d = append(*d, bson.E{Key: key, Value: value})
}

func unset(d *bson.D, key string) {
	for i, e := range *d {
		if e.Key == key {
			*d = append((*d)[:i], (*d)[i+1:]...)
			return
		}
	}
}

// resolve returns the value at the dotted path in v, following array
// indexes, without expanding arrays.
func resolve(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for _, part := range strings.Split(path, ".") {
		switch t := v.(type) {
		case bson.D:
			var ok bool
			if v, ok = get(t, part); !ok {
				return nil, false
			}
		case bson.A:
			i, err := strconv.Atoi(part)
			if err != nil {
				// A path through an array of documents yields the array
				// of each document's value, as aggregation does.
				values := bson.A{}
				for _, item := range t {
					if found, ok := resolve(item, part); ok {
						values = append(values, found)
					}
				}
				v = values
				continue
			}
			if i < 0 || i >= len(t) {
				return nil, false
			}
			v = t[i]
		default:
			return nil, false
		}
	}

	return v, true
}

// candidates returns the values a query on path compares with: the value at
// the path, through arrays of documents, and the elements of an array at
// its end. found is false when no document along the way holds the path.
func candidates(v any, parts []string) (values []any, found bool) {
	if len(parts) == 0 {
		values = append(values, v)
		if array, ok := v.(bson.A); ok {
			values = append(values, array...)
		}
		return values, true
	}
	switch t := v.(type) {
	case bson.D:
		inner, ok := get(t, parts[0])
		if !ok {
			return nil, false
		}
		return candidates(inner, parts[1:])
	case bson.A:
		if i, err := strconv.Atoi(parts[0]); err == nil {
			if i >= 0 && i < len(t) {
				if vals, ok := candidates(t[i], parts[1:]); ok {
					values, found = append(values, vals...), true
				}
			}
		}
		for _, item := range t {
			if _, ok := item.(bson.D); !ok {
				continue
			}
			if vals, ok := candidates(item, parts); ok {
				values, found = append(values, vals...), true
			}
		}
		return values, found
	}

	return nil, false
}

// order ranks BSON types as MongoDB sorts them.
func order(v any) int {
	switch v.(type) {
	case bson.MinKey:
		return 0
	case nil, bson.Null, bson.Undefined:
		return 1
	case int32, int64, float64, bson.Decimal128, int, float32:
		return 2
	case string, bson.Symbol:
		return 3
	case bson.D:
		return 4
	case bson.A:
		return 5
	case bson.Binary, []byte:
		return 6
	case bson.ObjectID:
		return 7
	case bool:
		return 8
	case bson.DateTime:
		return 9
	case bson.Timestamp:
		return 10
	case bson.Regex:
		return 11
	case bson.MaxKey:
		return 100
	}

	return 50
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case bson.Decimal128:
		f, err := strconv.ParseFloat(n.String(), 64)
		return f, err == nil
	}

	return 0, false
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	}

	return 0, false
}

// compare orders a and b as MongoDB does: by type first, then by value.
func compare(a, b any) int {
	oa, ob := order(a), order(b)
	if oa != ob {
		return cmpInt(oa, ob)
	}
	switch x := a.(type) {
	case nil, bson.Null, bson.Undefined, bson.MinKey, bson.MaxKey:
		return 0
	case string:
		return strings.Compare(x, fmt.Sprint(b))
	case bson.Symbol:
		return strings.Compare(string(x), fmt.Sprint(b))
	case bool:
		y := b.(bool)
		switch {
		case x == y:
			return 0
		case !x:
			return -1
		}
		return 1
	case bson.DateTime:
		return cmpInt(int64(x), int64(b.(bson.DateTime)))
	case bson.ObjectID:
		y := b.(bson.ObjectID)
		return bytes.Compare(x[:], y[:])
	case bson.Timestamp:
		y := b.(bson.Timestamp)
		if x.T != y.T {
			return cmpInt(x.T, y.T)
		}
		return cmpInt(x.I, y.I)
	case bson.Binary:
		y := b.(bson.Binary)
		if len(x.Data) != len(y.Data) {
			return cmpInt(len(x.Data), len(y.Data))
		}
		if x.Subtype != y.Subtype {
			return cmpInt(x.Subtype, y.Subtype)
		}
		return bytes.Compare(x.Data, y.Data)
	case bson.Regex:
		y := b.(bson.Regex)
		if c := strings.Compare(x.Pattern, y.Pattern); c != 0 {
			return c
		}
		return strings.Compare(x.Options, y.Options)
	case bson.D:
		y := b.(bson.D)
		for i := range min(len(x), len(y)) {
			if c := compare(x[i].Value, y[i].Value); c != 0 {
				return c
			}
			if c := strings.Compare(x[i].Key, y[i].Key); c != 0 {
				return c
			}
		}
		return cmpInt(len(x), len(y))
	case bson.A:
		y := b.(bson.A)
		for i := range min(len(x), len(y)) {
			if c := compare(x[i], y[i]); c != 0 {
				return c
			}
		}
		return cmpInt(len(x), len(y))
	}
	if ia, ok := integer(a); ok {
		if ib, ok := integer(b); ok {
			return cmpInt(ia, ib)
		}
	}
	fa, _ := number(a)
	fb, _ := number(b)
	switch {
	case math.IsNaN(fa) && math.IsNaN(fb):
		return 0
	case fa < fb:
		return -1
	case fa > fb:
		return 1
	}

	return 0
}

func cmpInt[T int | int64 | uint32 | byte](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

func equal(a, b any) bool {
	return order(a) == order(b) && compare(a, b) == 0
}

// typeName returns the alias $type uses for v.
func typeName(v any, present bool) string {
	if !present {
		return "missing"
	}
	switch v.(type) {
	case float64:
		return "double"
	case string:
		return "string"
	case bson.D:
		return "object"
	case bson.A:
		return "array"
	case bson.Binary:
		return "binData"
	case bson.ObjectID:
		return "objectId"
	case bool:
		return "bool"
	case bson.DateTime:
		return "date"
	case nil, bson.Null:
		return "null"
	case bson.Regex:
		return "regex"
	case int32:
		return "int"
	case bson.Timestamp:
		return "timestamp"
	case int64:
		return "long"
	case bson.Decimal128:
		return "decimal"
	}

	return "unknown"
}

var typeNumbers = map[int32]string{
	1: "double", 2: "string", 3: "object", 4: "array", 5: "binData", 7: "objectId",
	8: "bool", 9: "date", 10: "null", 11: "regex", 16: "int", 17: "timestamp", 18: "long", 19: "decimal",
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil, bson.Null, bson.Undefined:
		return false
	case bool:
		return t
	}
	if n, ok := number(v); ok {
		return n != 0
	}

	return true
}
