package mongodb

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/date"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// tenYears is how long Laravel MongoDB keeps a value stored forever.
const tenYears = 10 * 365 * 24 * time.Hour

// defaultLockTTL is how long a lock taken without a lifetime lasts, as
// Laravel MongoDB's lock_timeout default does.
const defaultLockTTL = 24 * time.Hour

// now returns the application's time at millisecond precision, as BSON
// dates keep it, or the system's for a context without an application.
func now(ctx context.Context) (t time.Time) {
	defer func() {
		if recover() != nil {
			t = time.Now().UTC().Truncate(time.Millisecond)
		}
	}()

	return date.Now(ctx).UTC().Truncate(time.Millisecond)
}

// literalID matches the document whose _id is the string id, without the
// ObjectID cast that WhereEq gives 24 hex digits.
func literalID(id string) bson.D { return bson.D{{Key: "_id", Value: id}} }

func dateTime(t time.Time) bson.DateTime { return bson.NewDateTimeFromTime(t) }

// CacheStore is the mongodb cache store, after Laravel MongoDB's
// MongoStore and MongoLock. Each value is a document of the cache
// collection, {_id: key, value, expires_at}, and each lock a document of the
// lock collection, {_id: name, owner, expires_at}. Integer values are kept
// as numbers so Increment can use $inc. A CacheStore is safe for
// concurrent use.
type CacheStore struct {
	m   *Mongo
	cfg CacheConfig
}

// CacheStore returns the package's cache store, which CACHE_STORE=mongodb
// selects.
func (m *Mongo) CacheStore() *CacheStore {
	return &CacheStore{m: m, cfg: m.Config().Cache}
}

func (s *CacheStore) values(ctx context.Context) (*Query, error) {
	conn, err := s.m.Connection(s.cfg.Connection)
	if err != nil {
		return nil, err
	}

	return conn.Table(s.cfg.Collection), nil
}

func (s *CacheStore) locks(ctx context.Context) (*Query, error) {
	conn, err := s.m.Connection(cmpOr(s.cfg.LockConnection, s.cfg.Connection))
	if err != nil {
		return nil, err
	}

	return conn.Table(s.cfg.LockCollection), nil
}

func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

// stored returns value as the cache keeps it: an integer as a number, so
// $inc works, and anything else as text.
func stored(value []byte) any {
	if n, err := strconv.ParseInt(string(value), 10, 64); err == nil {
		return n
	}

	return string(value)
}

func loaded(v bson.RawValue) []byte {
	switch v.Type {
	case bson.TypeInt32, bson.TypeInt64:
		return []byte(strconv.FormatInt(v.AsInt64(), 10))
	case bson.TypeDouble:
		return []byte(strconv.FormatFloat(v.Double(), 'f', -1, 64))
	case bson.TypeString:
		return []byte(v.StringValue())
	case bson.TypeBinary:
		_, data := v.Binary()
		return data
	}

	return nil
}

func expiry(at time.Time, ttl time.Duration) bson.DateTime {
	if ttl <= 0 {
		ttl = tenYears
	}

	return dateTime(at.Add(ttl))
}

// Get returns the value stored under key, or nil when it's missing or
// expired, deleting an expired one.
func (s *CacheStore) Get(ctx context.Context, key string) ([]byte, error) {
	q, err := s.values(ctx)
	if err != nil {
		return nil, err
	}
	docs, err := q.WhereRaw(literalID(key)).Limit(1).Get[bson.Raw](ctx)
	if err != nil || len(docs) == 0 {
		return nil, err
	}
	t := now(ctx)
	if expires, ok := docs[0].Lookup("expires_at").DateTimeOK(); ok && expires <= int64(dateTime(t)) {
		_, err := q.WhereRaw(literalID(key)).WhereLe("expires_at", dateTime(t)).Limit(1).Delete(ctx)
		return nil, err
	}

	return loaded(docs[0].Lookup("value")), nil
}

// GetMany returns the values of keys in order, with nil for missing or
// expired ones, in one query.
func (s *CacheStore) GetMany(ctx context.Context, keys []string) ([][]byte, error) {
	q, err := s.values(ctx)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	docs, err := q.WhereRaw(bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: keys}}}}).WhereGt("expires_at", dateTime(now(ctx))).Get[bson.Raw](ctx)
	if err != nil {
		return nil, err
	}
	found := map[string][]byte{}
	for _, doc := range docs {
		found[doc.Lookup("_id").StringValue()] = loaded(doc.Lookup("value"))
	}
	for i, k := range keys {
		out[i] = found[k]
	}

	return out, nil
}

// Put stores value under key for ttl, or for ten years when ttl isn't
// positive, as Laravel MongoDB's forever does.
func (s *CacheStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	q, err := s.values(ctx)
	if err != nil {
		return err
	}
	conn := q.conn
	_, err = conn.backend.Update(ctx, conn.namespace(q.collection), bson.D{{Key: "_id", Value: key}}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "value", Value: stored(value)},
		{Key: "expires_at", Value: expiry(now(ctx), ttl)},
	}}}, false, true)

	return err
}

// PutMany stores every value for ttl.
func (s *CacheStore) PutMany(ctx context.Context, values map[string][]byte, ttl time.Duration) error {
	for key, value := range values {
		if err := s.Put(ctx, key, value, ttl); err != nil {
			return err
		}
	}

	return nil
}

// CompareAndSwap stores value only when the current value is old, or, when
// old is nil, only when key is missing or expired, as Laravel MongoDB's add
// does with an update pipeline, in one step.
func (s *CacheStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	q, err := s.values(ctx)
	if err != nil {
		return false, err
	}
	t := now(ctx)
	conn, ns := q.conn, q.conn.namespace(q.collection)
	if old == nil {
		expired := bson.D{{Key: "$lte", Value: bson.A{"$expires_at", dateTime(t)}}}
		result, err := conn.backend.Update(ctx, ns, bson.D{{Key: "_id", Value: key}}, bson.A{bson.D{{Key: "$set", Value: bson.D{
			{Key: "value", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: expired},
				{Key: "then", Value: bson.D{{Key: "$literal", Value: stored(value)}}},
				{Key: "else", Value: "$value"},
			}}}},
			{Key: "expires_at", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: expired},
				{Key: "then", Value: expiry(t, ttl)},
				{Key: "else", Value: "$expires_at"},
			}}}},
		}}}}, false, true)
		if backend.IsDuplicateKey(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return result.Upserted > 0 || result.Modified > 0, nil
	}
	result, err := conn.backend.Update(ctx, ns, bson.D{
		{Key: "_id", Value: key},
		{Key: "value", Value: stored(old)},
		{Key: "expires_at", Value: bson.D{{Key: "$gt", Value: dateTime(t)}}},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "value", Value: stored(value)},
		{Key: "expires_at", Value: expiry(t, ttl)},
	}}}, false, false)
	if err != nil {
		return false, err
	}

	return result.Matched > 0, nil
}

// Increment adds by to the integer stored under key without changing its
// expiry, with $inc.
func (s *CacheStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	q, err := s.values(ctx)
	if err != nil {
		return 0, false, err
	}
	conn := q.conn
	doc, err := conn.backend.FindOneAndUpdate(ctx, conn.namespace(q.collection), bson.D{
		{Key: "_id", Value: key},
		{Key: "expires_at", Value: bson.D{{Key: "$gt", Value: dateTime(now(ctx))}}},
	}, bson.D{{Key: "$inc", Value: bson.D{{Key: "value", Value: by}}}}, backend.FindAndModify{
		Projection:  bson.D{{Key: "value", Value: 1}},
		ReturnAfter: true,
	})
	if err != nil {
		if backend.Code(err) == 14 || strings.Contains(err.Error(), "non-numeric") {
			return 0, false, cache.ErrNotInteger
		}
		return 0, false, err
	}
	if doc == nil {
		return 0, false, nil
	}
	v := doc.Lookup("value")
	if v.Type != bson.TypeInt32 && v.Type != bson.TypeInt64 {
		return 0, false, cache.ErrNotInteger
	}

	return v.AsInt64(), true, nil
}

// Forget deletes key.
func (s *CacheStore) Forget(ctx context.Context, key string) error {
	q, err := s.values(ctx)
	if err != nil {
		return err
	}
	_, err = q.WhereRaw(literalID(key)).Limit(1).Delete(ctx)

	return err
}

// Flush deletes every cached value.
func (s *CacheStore) Flush(ctx context.Context) error {
	q, err := s.values(ctx)
	if err != nil {
		return err
	}

	return q.Truncate(ctx)
}

// Prune deletes expired values and locks, for a collection without the
// TTL index that CreateTTLIndexes adds.
func (s *CacheStore) Prune(ctx context.Context) error {
	t := dateTime(now(ctx))
	q, err := s.values(ctx)
	if err != nil {
		return err
	}
	if _, err := q.WhereLe("expires_at", t).Delete(ctx); err != nil {
		return err
	}
	locks, err := s.locks(ctx)
	if err != nil {
		return err
	}
	_, err = locks.WhereLe("expires_at", t).Delete(ctx)

	return err
}

// CreateTTLIndexes indexes expires_at with expireAfterSeconds 0 on the
// value and lock collections, so the server deletes expired documents, as
// Laravel MongoDB's createTTLIndex does. Call it from a migration.
func (s *CacheStore) CreateTTLIndexes(ctx context.Context) error {
	for _, get := range []func(context.Context) (*Query, error){s.values, s.locks} {
		q, err := get(ctx)
		if err != nil {
			return err
		}
		if err := createTTLIndex(ctx, q); err != nil {
			return err
		}
	}

	return nil
}

func createTTLIndex(ctx context.Context, q *Query) error {
	return q.conn.backend.CreateIndex(ctx, q.conn.namespace(q.collection), bson.D{
		{Key: "key", Value: bson.D{{Key: "expires_at", Value: int32(1)}}},
		{Key: "name", Value: "expires_at_1"},
		{Key: "expireAfterSeconds", Value: int32(0)},
	})
}

// AcquireLock takes the named lock for owner, or extends it when owner
// holds it, unless another owner holds an unexpired lock. A ttl of 0 holds
// the lock for a day. Now and then, as LockLottery says, it deletes
// expired locks.
func (s *CacheStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	q, err := s.locks(ctx)
	if err != nil {
		return false, err
	}
	if ttl <= 0 {
		ttl = defaultLockTTL
	}
	t := now(ctx)
	conn, ns := q.conn, q.conn.namespace(q.collection)
	takeable := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "$lte", Value: bson.A{"$expires_at", dateTime(t)}}},
		bson.D{{Key: "$eq", Value: bson.A{"$owner", bson.D{{Key: "$literal", Value: owner}}}}},
	}}}
	doc, err := conn.backend.FindOneAndUpdate(ctx, ns, bson.D{{Key: "_id", Value: name}}, bson.A{bson.D{{Key: "$set", Value: bson.D{
		{Key: "owner", Value: bson.D{{Key: "$cond", Value: bson.D{
			{Key: "if", Value: takeable},
			{Key: "then", Value: bson.D{{Key: "$literal", Value: owner}}},
			{Key: "else", Value: "$owner"},
		}}}},
		{Key: "expires_at", Value: bson.D{{Key: "$cond", Value: bson.D{
			{Key: "if", Value: takeable},
			{Key: "then", Value: dateTime(t.Add(ttl))},
			{Key: "else", Value: "$expires_at"},
		}}}},
	}}}}, backend.FindAndModify{Upsert: true, ReturnAfter: true, Projection: bson.D{{Key: "owner", Value: 1}}})
	if backend.IsDuplicateKey(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if chance, total := s.cfg.LockLottery[0], s.cfg.LockLottery[1]; chance > 0 && total > 0 && rand.IntN(total) < chance {
		if _, err := q.WhereLe("expires_at", dateTime(t)).Delete(ctx); err != nil {
			return false, err
		}
	}

	return doc != nil && doc.Lookup("owner").StringValue() == owner, nil
}

// ReleaseLock deletes the named lock if owner holds it, or whoever holds
// it when owner is empty.
func (s *CacheStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	q, err := s.locks(ctx)
	if err != nil {
		return false, err
	}
	q = q.WhereRaw(literalID(name))
	if owner != "" {
		q = q.WhereEq("owner", owner)
	}
	n, err := q.Limit(1).Delete(ctx)

	return n > 0, err
}

// LockOwner returns the owner of the named lock, or "" when no one holds
// it.
func (s *CacheStore) LockOwner(ctx context.Context, name string) (string, error) {
	q, err := s.locks(ctx)
	if err != nil {
		return "", err
	}
	owners, err := q.WhereRaw(literalID(name)).WhereGe("expires_at", dateTime(now(ctx))).Pluck[string](ctx, "owner")
	if err != nil || len(owners) == 0 {
		return "", err
	}

	return owners[0], nil
}

var (
	_ cache.ManyStore    = (*CacheStore)(nil)
	_ cache.PruningStore = (*CacheStore)(nil)
)
