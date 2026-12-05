// Package codec maps Go structs to BSON documents the way Laravel names
// columns: each field's key is its name in snake case unless a bson or db
// tag names it, and the ID field is the document's _id.
package codec

import (
	"encoding/hex"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"uuid"

	"go.laravel.com/str"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Relation is a field's model tag, such as model:"belongs_to,foreign_key=author_id".
type Relation struct {
	Kind    string
	Options map[string]string
}

// Stored reports whether the relation's documents live inside the parent
// document, as embeds_one and embeds_many do.
func (r *Relation) Stored() bool {
	return r != nil && (r.Kind == "embeds_one" || r.Kind == "embeds_many")
}

// Field is a struct field and the key it has in documents.
type Field struct {
	Name      string
	Key       string
	Index     []int
	Type      reflect.Type
	OmitEmpty bool
	// ObjectID stores a string field as an ObjectID when it holds 24
	// hexadecimal digits. The ID field and fields tagged objectid do.
	ObjectID bool
	Relation *Relation
}

// Struct is the mapping of a struct type.
type Struct struct {
	Type reflect.Type
	// Fields are the fields documents hold, in declaration order, with the
	// fields of embedded structs in place.
	Fields []Field
	// Relations are the fields tagged with a model relation that documents
	// don't hold.
	Relations []Field
	byKey     map[string]int
	byName    map[string]int
}

// Field returns the stored field whose key or Go name is name.
func (s *Struct) Field(name string) (Field, bool) {
	if i, ok := s.byKey[name]; ok {
		return s.Fields[i], true
	}
	if i, ok := s.byName[name]; ok {
		return s.Fields[i], true
	}

	return Field{}, false
}

// Relation returns the relation field named name, by its snake-case name
// or Go name, stored or not.
func (s *Struct) Relation(name string) (Field, bool) {
	for _, f := range s.Relations {
		if f.Key == name || f.Name == name {
			return f, true
		}
	}
	for _, f := range s.Fields {
		if f.Relation != nil && (f.Key == name || f.Name == name) {
			return f, true
		}
	}

	return Field{}, false
}

// ID returns the _id field.
func (s *Struct) ID() (Field, bool) {
	return s.Field("_id")
}

var structs sync.Map

// Of returns the mapping of the struct type t.
func Of(t reflect.Type) *Struct {
	if s, ok := structs.Load(t); ok {
		return s.(*Struct)
	}
	s := &Struct{Type: t, byKey: map[string]int{}, byName: map[string]int{}}
	s.read(t, nil)
	actual, _ := structs.LoadOrStore(t, s)

	return actual.(*Struct)
}

func (s *Struct) read(t reflect.Type, index []int) {
	for i := range t.NumField() {
		sf := t.Field(i)
		path := append(append([]int(nil), index...), i)
		name, opts, tagged := tag(sf)
		if name == "-" {
			continue
		}
		if !sf.IsExported() && !sf.Anonymous {
			continue
		}
		var relation *Relation
		if model, ok := sf.Tag.Lookup("model"); ok && model != "" && model != "-" {
			relation = parseRelation(model)
		}
		ft := sf.Type
		if sf.Anonymous && !tagged && relation == nil || opts["inline"] {
			inner := ft
			if inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct && !Leaf(inner) {
				s.read(inner, path)
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if name == "" {
			if sf.Name == "ID" {
				name = "_id"
			} else {
				name = str.Snake(sf.Name)
			}
		}
		f := Field{
			Name:      sf.Name,
			Key:       name,
			Index:     path,
			Type:      ft,
			OmitEmpty: opts["omitempty"],
			ObjectID:  opts["objectid"] || name == "_id" && ft.Kind() == reflect.String && !opts["string"],
			Relation:  relation,
		}
		if relation != nil && !relation.Stored() {
			s.Relations = append(s.Relations, f)
			continue
		}
		if _, taken := s.byKey[name]; taken {
			continue
		}
		s.byKey[name] = len(s.Fields)
		s.byName[sf.Name] = len(s.Fields)
		s.Fields = append(s.Fields, f)
	}
}

func tag(sf reflect.StructField) (name string, opts map[string]bool, tagged bool) {
	opts = map[string]bool{}
	value, ok := sf.Tag.Lookup("bson")
	if !ok {
		value, ok = sf.Tag.Lookup("db")
	}
	if !ok {
		return "", opts, false
	}
	parts := strings.Split(value, ",")
	for _, opt := range parts[1:] {
		opts[strings.TrimSpace(opt)] = true
	}

	return parts[0], opts, parts[0] != ""
}

func parseRelation(tag string) *Relation {
	parts := strings.Split(tag, ",")
	r := &Relation{Kind: strings.TrimSpace(parts[0]), Options: map[string]string{}}
	for _, part := range parts[1:] {
		key, value, _ := strings.Cut(part, "=")
		r.Options[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}

	return r
}

var (
	timeType     = reflect.TypeFor[time.Time]()
	uuidType     = reflect.TypeFor[uuid.UUID]()
	objectIDType = reflect.TypeFor[bson.ObjectID]()
	marshaler    = reflect.TypeFor[bson.Marshaler]()
	valueMarsh   = reflect.TypeFor[bson.ValueMarshaler]()
	unmarshaler  = reflect.TypeFor[bson.Unmarshaler]()
	valueUnmarsh = reflect.TypeFor[bson.ValueUnmarshaler]()
	bsonPackage  = objectIDType.PkgPath()
)

// Leaf reports whether values of t encode as a single BSON value that the
// driver handles, rather than as a document of their fields.
func Leaf(t reflect.Type) bool {
	if t == timeType || t == uuidType || t.PkgPath() == bsonPackage {
		return true
	}
	pt := reflect.PointerTo(t)
	if t.Implements(marshaler) || t.Implements(valueMarsh) || pt.Implements(unmarshaler) || pt.Implements(valueUnmarsh) {
		return true
	}

	return false
}

// Key returns the document key of a column: id is _id, and a path ending
// in .id ends in ._id, as Laravel MongoDB aliases them.
func Key(column string) string {
	switch {
	case column == "id":
		return "_id"
	case strings.HasSuffix(column, ".id"):
		return strings.TrimSuffix(column, ".id") + "._id"
	}

	return column
}

// IsIDKey reports whether key is _id or a path ending in ._id.
func IsIDKey(key string) bool {
	return key == "_id" || strings.HasSuffix(key, "._id")
}

// CastID returns v as an ObjectID when it's a string of 24 hexadecimal
// digits, a uuid.UUID as a UUID binary, and v unchanged otherwise.
func CastID(v any) any {
	switch id := v.(type) {
	case string:
		if oid, ok := ObjectID(id); ok {
			return oid
		}
	case uuid.UUID:
		return bson.Binary{Subtype: bson.TypeBinaryUUID, Data: id[:]}
	}

	return v
}

// ObjectID parses s when it is 24 hexadecimal digits.
func ObjectID(s string) (bson.ObjectID, bool) {
	if len(s) != 24 {
		return bson.ObjectID{}, false
	}
	if _, err := hex.DecodeString(s); err != nil {
		return bson.ObjectID{}, false
	}
	oid, err := bson.ObjectIDFromHex(s)

	return oid, err == nil
}

// Encode returns v, a struct, a map, or a bson.D, as a document. A struct's
// zero ID is left out so the server assigns one.
func Encode(v any) (bson.D, error) {
	encoded, err := Value(v)
	if err != nil {
		return nil, err
	}
	switch doc := encoded.(type) {
	case bson.D:
		return doc, nil
	case nil:
		return bson.D{}, nil
	}

	return nil, fmt.Errorf("mongodb: a document is a struct, a map or a bson.D, but got %T", v)
}

// Value returns v as the driver encodes it, with each struct as a bson.D of
// its mapped fields, recursively. Nil slices become empty arrays, so
// $push works on them.
func Value(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	return value(reflect.ValueOf(v))
}

func value(rv reflect.Value) (any, error) {
	if !rv.IsValid() {
		return nil, nil
	}
	t := rv.Type()
	switch v := rv.Interface().(type) {
	case bson.D:
		out := make(bson.D, len(v))
		for i, e := range v {
			item, err := Value(e.Value)
			if err != nil {
				return nil, err
			}
			out[i] = bson.E{Key: e.Key, Value: item}
		}
		return out, nil
	case bson.M:
		return value(reflect.ValueOf(map[string]any(v)))
	case bson.A:
		return value(reflect.ValueOf([]any(v)))
	}
	switch {
	case t == uuidType:
		id := rv.Interface().(uuid.UUID)
		return bson.Binary{Subtype: bson.TypeBinaryUUID, Data: id[:]}, nil
	case t == timeType:
		return bson.NewDateTimeFromTime(rv.Interface().(time.Time)), nil
	case Leaf(t):
		return rv.Interface(), nil
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return nil, nil
		}
		return value(rv.Elem())
	case reflect.Struct:
		return encodeStruct(rv)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return rv.Interface(), nil
		}
		fallthrough
	case reflect.Array:
		out := make(bson.A, rv.Len())
		for i := range rv.Len() {
			item, err := value(rv.Index(i))
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	case reflect.Map:
		if rv.IsNil() {
			return nil, nil
		}
		if t.Key().Kind() != reflect.String {
			return rv.Interface(), nil
		}
		keys := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		doc := make(bson.D, 0, len(keys))
		for _, k := range keys {
			item, err := value(rv.MapIndex(reflect.ValueOf(k).Convert(t.Key())))
			if err != nil {
				return nil, err
			}
			doc = append(doc, bson.E{Key: k, Value: item})
		}
		return doc, nil
	}

	return rv.Interface(), nil
}

func encodeStruct(rv reflect.Value) (bson.D, error) {
	s := Of(rv.Type())
	doc := make(bson.D, 0, len(s.Fields))
	for _, f := range s.Fields {
		fv, ok := fieldByIndex(rv, f.Index)
		if !ok {
			continue
		}
		if f.Key == "_id" && fv.IsZero() {
			continue
		}
		if f.OmitEmpty && fv.IsZero() {
			continue
		}
		if f.ObjectID {
			if text, ok := stringOf(fv); ok {
				if oid, ok := ObjectID(text); ok {
					doc = append(doc, bson.E{Key: f.Key, Value: oid})
					continue
				}
			}
		}
		item, err := value(fv)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", rv.Type().Name(), f.Name, err)
		}
		doc = append(doc, bson.E{Key: f.Key, Value: item})
	}

	return doc, nil
}

func stringOf(v reflect.Value) (string, bool) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "", false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.String {
		return "", false
	}

	return v.String(), true
}

// fieldByIndex follows index through embedded pointers, reporting false
// when one is nil.
func fieldByIndex(v reflect.Value, index []int) (reflect.Value, bool) {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, false
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}

	return v, true
}

// FieldOf returns the field at index of the struct v, allocating embedded
// pointers on the way.
func FieldOf(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}

	return v
}

// Decode decodes the document raw into dst, a pointer to a struct, a map,
// a bson.D, or a bson.Raw.
func Decode(raw bson.Raw, dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("mongodb: Decode needs a non-nil pointer, but got %T", dst)
	}

	return decode(bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: raw}, rv.Elem())
}

// DecodeValue decodes the value rv into dst, a settable value.
func DecodeValue(rv bson.RawValue, dst reflect.Value) error {
	return decode(rv, dst)
}

func decode(rv bson.RawValue, dst reflect.Value) error {
	t := dst.Type()
	if rv.Type == bson.TypeNull || rv.Type == bson.TypeUndefined || rv.Type == 0 {
		dst.SetZero()
		return nil
	}
	switch {
	case t == reflect.TypeFor[bson.Raw]():
		if doc, ok := rv.DocumentOK(); ok {
			dst.Set(reflect.ValueOf(append(bson.Raw(nil), doc...)))
			return nil
		}
	case t == uuidType:
		switch rv.Type {
		case bson.TypeBinary:
			_, data := rv.Binary()
			if len(data) == 16 {
				var id uuid.UUID
				copy(id[:], data)
				dst.Set(reflect.ValueOf(id))
				return nil
			}
		case bson.TypeString:
			id, err := uuid.Parse(rv.StringValue())
			if err != nil {
				return err
			}
			dst.Set(reflect.ValueOf(id))
			return nil
		}
		return fmt.Errorf("mongodb: can't decode BSON %s into uuid.UUID", rv.Type)
	case t.Kind() == reflect.String && rv.Type == bson.TypeObjectID:
		dst.SetString(rv.ObjectID().Hex())
		return nil
	case t.Kind() == reflect.String && rv.Type == bson.TypeBinary:
		if sub, data := rv.Binary(); sub == bson.TypeBinaryUUID && len(data) == 16 {
			var id uuid.UUID
			copy(id[:], data)
			dst.SetString(id.String())
			return nil
		}
	case Leaf(t) || t.Kind() == reflect.Interface:
		return unmarshal(rv, dst)
	}
	switch t.Kind() {
	case reflect.Pointer:
		elem := reflect.New(t.Elem())
		if err := decode(rv, elem.Elem()); err != nil {
			return err
		}
		dst.Set(elem)
		return nil
	case reflect.Struct:
		doc, ok := rv.DocumentOK()
		if !ok {
			return fmt.Errorf("mongodb: can't decode BSON %s into %s, which needs a document", rv.Type, t)
		}
		return decodeStruct(doc, dst)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return unmarshal(rv, dst)
		}
		array, ok := rv.ArrayOK()
		if !ok {
			return fmt.Errorf("mongodb: can't decode BSON %s into %s, which needs an array", rv.Type, t)
		}
		values, err := array.Values()
		if err != nil {
			return err
		}
		out := reflect.MakeSlice(t, len(values), len(values))
		for i, item := range values {
			if err := decode(item, out.Index(i)); err != nil {
				return err
			}
		}
		dst.Set(out)
		return nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return unmarshal(rv, dst)
		}
		doc, ok := rv.DocumentOK()
		if !ok {
			return fmt.Errorf("mongodb: can't decode BSON %s into %s, which needs a document", rv.Type, t)
		}
		elems, err := doc.Elements()
		if err != nil {
			return err
		}
		out := reflect.MakeMapWithSize(t, len(elems))
		for _, e := range elems {
			item := reflect.New(t.Elem()).Elem()
			if err := decode(e.Value(), item); err != nil {
				return err
			}
			out.SetMapIndex(reflect.ValueOf(e.Key()).Convert(t.Key()), item)
		}
		dst.Set(out)
		return nil
	}

	return unmarshal(rv, dst)
}

func unmarshal(rv bson.RawValue, dst reflect.Value) error {
	ptr := reflect.New(dst.Type())
	if err := bson.UnmarshalValue(rv.Type, rv.Value, ptr.Interface()); err != nil {
		return err
	}
	dst.Set(ptr.Elem())

	return nil
}

func decodeStruct(doc bson.Raw, dst reflect.Value) error {
	s := Of(dst.Type())
	elems, err := doc.Elements()
	if err != nil {
		return err
	}
	for _, e := range elems {
		i, ok := s.byKey[e.Key()]
		if !ok {
			continue
		}
		f := s.Fields[i]
		if err := decode(e.Value(), FieldOf(dst, f.Index)); err != nil {
			return fmt.Errorf("mongodb: decoding %s into %s.%s: %w", e.Key(), dst.Type().Name(), f.Name, err)
		}
	}

	return nil
}
