package codec

import (
	"reflect"
	"testing"
	"time"
	"uuid"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Timestamps struct {
	CreatedAt time.Time
}

type Line struct {
	SKU string
	Qty int
}

type Order struct {
	ID       string
	Number   string `db:"order_number"`
	Note     string `bson:"note,omitempty"`
	Secret   string `bson:"-"`
	Lines    []Line `model:"embeds_many"`
	Ship     *Line  `bson:"shipping"`
	Tags     []string
	Meta     map[string]any
	OwnerID  string `bson:"owner_id,objectid"`
	Token    uuid.UUID
	Customer *Order `model:"belongs_to"`
	Timestamps
	hidden string
}

func TestEncodeMapsFieldsTheLaravelWay(t *testing.T) {
	owner := bson.NewObjectID()
	order := Order{
		ID:         owner.Hex(),
		Number:     "A1",
		Lines:      []Line{{SKU: "mug", Qty: 2}},
		Meta:       map[string]any{"b": 2, "a": Line{SKU: "x"}},
		OwnerID:    owner.Hex(),
		Token:      uuid.MustParse("01890a5d-ac96-774b-bcce-b302099a8057"),
		Timestamps: Timestamps{CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC)},
		Secret:     "s",
		hidden:     "h",
	}
	doc, err := Encode(order)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, e := range doc {
		keys = append(keys, e.Key)
	}
	want := []string{"_id", "order_number", "lines", "shipping", "tags", "meta", "owner_id", "token", "created_at"}
	if len(keys) != len(want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys %v, want %v", keys, want)
		}
	}
	values := map[string]any{}
	for _, e := range doc {
		values[e.Key] = e.Value
	}
	if values["_id"] != owner || values["owner_id"] != owner {
		t.Errorf("ObjectID strings: %v %v", values["_id"], values["owner_id"])
	}
	if tags, ok := values["tags"].(bson.A); !ok || len(tags) != 0 {
		t.Errorf("a nil slice is %#v, want an empty array", values["tags"])
	}
	if values["shipping"] != nil {
		t.Errorf("a nil pointer is %v", values["shipping"])
	}
	if bin, ok := values["token"].(bson.Binary); !ok || bin.Subtype != bson.TypeBinaryUUID {
		t.Errorf("token %#v", values["token"])
	}
	if meta, ok := values["meta"].(bson.D); !ok || meta[0].Key != "a" || meta[0].Value.(bson.D)[0].Key != "sku" {
		t.Errorf("meta %#v", values["meta"])
	}

	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Order
	if err := Decode(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ID != order.ID || decoded.OwnerID != order.OwnerID || decoded.Number != "A1" || decoded.Token != order.Token ||
		len(decoded.Lines) != 1 || decoded.Lines[0].Qty != 2 || !decoded.CreatedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC)) {
		t.Errorf("decoded %+v", decoded)
	}
	if decoded.Meta["b"] != int32(2) {
		t.Errorf("meta %#v", decoded.Meta)
	}

	zero, _ := Encode(Order{})
	if zero[0].Key == "_id" {
		t.Error("a zero ID was encoded")
	}
}

func TestDecodeConversions(t *testing.T) {
	id := uuid.New()
	raw, _ := bson.Marshal(bson.D{
		{Key: "uuid_text", Value: id.String()},
		{Key: "uuid_string", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: id[:]}},
		{Key: "nothing", Value: nil},
		{Key: "count", Value: int64(3)},
		{Key: "unknown", Value: "ignored"},
	})
	var dst struct {
		UUIDText   uuid.UUID `bson:"uuid_text"`
		UUIDString string    `bson:"uuid_string"`
		Nothing    *string
		Count      int
	}
	if err := Decode(raw, &dst); err != nil {
		t.Fatal(err)
	}
	if dst.UUIDText != id || dst.UUIDString != id.String() || dst.Nothing != nil || dst.Count != 3 {
		t.Errorf("decoded %+v", dst)
	}
	var m map[string]any
	if err := Decode(raw, &m); err != nil || m["count"] != int64(3) {
		t.Errorf("map %v %v", m, err)
	}
	var wrong struct{ Count []int }
	if err := Decode(raw, &wrong); err == nil {
		t.Error("decoded a number into a slice")
	}
	if err := Decode(raw, dst); err == nil {
		t.Error("decoded into a non-pointer")
	}
	if _, err := Encode(42); err == nil {
		t.Error("encoded a number as a document")
	}
}

func TestKeysAndIDs(t *testing.T) {
	for column, want := range map[string]string{"id": "_id", "user.id": "user._id", "user_id": "user_id", "_id": "_id"} {
		if got := Key(column); got != want {
			t.Errorf("Key(%q) = %q, want %q", column, got, want)
		}
	}
	oid := bson.NewObjectID()
	if CastID(oid.Hex()) != oid || CastID("short") != "short" || CastID("zzzzzzzzzzzzzzzzzzzzzzzz") != "zzzzzzzzzzzzzzzzzzzzzzzz" {
		t.Error("CastID")
	}
	s := Of(reflectType[Order]())
	if _, ok := s.Relation("customer"); !ok {
		t.Error("the belongs_to relation is missing")
	}
	if f, ok := s.Relation("Lines"); !ok || !f.Relation.Stored() {
		t.Error("the embeds_many relation is missing")
	}
	if _, ok := s.Field("Number"); !ok {
		t.Error("a field by Go name")
	}
}

func reflectType[T any]() reflect.Type { return reflect.TypeFor[T]() }
