package mongodb_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/session"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/schema"
)

func TestTheCacheStore(t *testing.T) {
	client := newApp(t, nil, laraveltest.Env(map[string]string{"CACHE_STORE": "mongodb"})).Freeze()
	ctx := client.Context()

	if err := cache.Put(ctx, "name", "Taylor", time.Minute); err != nil {
		t.Fatal(err)
	}
	name, ok, err := cache.Get[string](ctx, "name")
	if err != nil || !ok || name != "Taylor" {
		t.Fatalf("get %q %v %v", name, ok, err)
	}
	doc, err := mongodb.Table("cache").First[bson.M](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["expires_at"].(bson.DateTime); !ok || doc["value"] != `"Taylor"` {
		t.Errorf("stored %v", doc)
	}

	added, err := cache.Add(ctx, "name", "Abigail", time.Minute)
	if err != nil || added {
		t.Errorf("add over a value %v %v", added, err)
	}
	added, err = cache.Add(ctx, "fresh", "Abigail", time.Minute)
	if err != nil || !added {
		t.Errorf("add %v %v", added, err)
	}

	if err := cache.Put(ctx, "count", 5, time.Minute); err != nil {
		t.Fatal(err)
	}
	n, ok, err := cache.Increment(ctx, "count", 3)
	if err != nil || !ok || n != 8 {
		t.Errorf("increment %d %v %v", n, ok, err)
	}
	if _, ok, err := cache.Increment(ctx, "missing", 1); err != nil || ok {
		t.Errorf("increment of a missing key %v %v", ok, err)
	}
	if _, _, err := cache.Increment(ctx, "name", 1); !errors.Is(err, cache.ErrNotInteger) {
		t.Errorf("increment of text: %v", err)
	}

	many, err := cache.Many[string](ctx, "name", "fresh", "missing")
	if err != nil || len(many) != 2 || many["fresh"] != "Abigail" {
		t.Errorf("many %v %v", many, err)
	}
	if err := cache.PutMany(ctx, map[string]any{"a": "1", "b": "2"}, time.Minute); err != nil {
		t.Fatal(err)
	}

	client.Travel(2 * time.Minute)
	if _, ok, _ := cache.Get[string](ctx, "name"); ok {
		t.Error("an expired value was read")
	}
	added, err = cache.Add(ctx, "name", "Abigail", time.Minute)
	if err != nil || !added {
		t.Errorf("add over an expired value %v %v", added, err)
	}
	store := mongodb.From(ctx).CacheStore()
	if err := store.Put(ctx, "forever", []byte(`"yes"`), 0); err != nil {
		t.Fatal(err)
	}
	client.Travel(365 * 24 * time.Hour)
	if v, _ := store.Get(ctx, "forever"); string(v) != `"yes"` {
		t.Error("a value stored forever expired")
	}
	if err := store.Forget(ctx, "forever"); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Get(ctx, "forever"); v != nil {
		t.Error("forget didn't")
	}
	if err := mongodb.From(ctx).CacheStore().Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if left, _ := mongodb.Table("cache").Count(ctx); left != 0 {
		t.Errorf("%d values left after prune", left)
	}
	if err := cache.Put(ctx, "x", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if left, _ := mongodb.Table("cache").Count(ctx); left != 0 {
		t.Errorf("%d values left after flush", left)
	}
}

func TestTheCacheStoreCompareAndSwap(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	store := mongodb.From(ctx).CacheStore()
	ok, err := store.CompareAndSwap(ctx, "k", nil, []byte("1"), time.Minute)
	if err != nil || !ok {
		t.Fatalf("swap into nothing %v %v", ok, err)
	}
	if ok, _ := store.CompareAndSwap(ctx, "k", []byte("2"), []byte("3"), time.Minute); ok {
		t.Error("swapped from a wrong value")
	}
	if ok, err := store.CompareAndSwap(ctx, "k", []byte("1"), []byte("hello"), time.Minute); err != nil || !ok {
		t.Errorf("swap %v %v", ok, err)
	}
	if v, _ := store.Get(ctx, "k"); string(v) != "hello" {
		t.Errorf("value %q", v)
	}
	if many, _ := store.GetMany(ctx, nil); len(many) != 0 {
		t.Error("get many of nothing")
	}
}

func TestCacheLocks(t *testing.T) {
	client := newApp(t, func(cfg *mongodb.Config) { cfg.Cache.LockLottery = [2]int{1, 1} },
		laraveltest.Env(map[string]string{"CACHE_STORE": "mongodb"})).Freeze()
	ctx := client.Context()

	first := cache.Lock("report", time.Minute)
	got, err := first.Acquire(ctx)
	if err != nil || !got {
		t.Fatalf("acquire %v %v", got, err)
	}
	second := cache.Lock("report", time.Minute)
	if got, _ := second.Acquire(ctx); got {
		t.Error("a second owner got the lock")
	}
	if owned, _ := first.IsOwned(ctx); !owned {
		t.Error("the first owner doesn't own the lock")
	}
	if locked, _ := second.IsLocked(ctx); !locked {
		t.Error("the lock isn't locked")
	}
	if refreshed, err := first.Refresh(ctx); err != nil || !refreshed {
		t.Errorf("refresh %v %v", refreshed, err)
	}
	client.Travel(2 * time.Minute)
	if got, _ := second.Acquire(ctx); !got {
		t.Error("an expired lock wasn't taken over")
	}
	store := mongodb.From(ctx).CacheStore()
	if got, err := store.AcquireLock(ctx, "report", "owner", time.Minute); err != nil || !got {
		t.Fatalf("store acquire %v %v", got, err)
	}
	if owner, _ := store.LockOwner(ctx, "report"); owner != "owner" {
		t.Errorf("owner %q", owner)
	}
	if released, _ := store.ReleaseLock(ctx, "report", "someone-else"); released {
		t.Error("released another owner's lock")
	}
	if released, err := store.ReleaseLock(ctx, "report", ""); err != nil || !released {
		t.Errorf("force release %v %v", released, err)
	}
	if owner, _ := store.LockOwner(ctx, "report"); owner != "" {
		t.Errorf("owner after release %q", owner)
	}
	if got, err := store.AcquireLock(ctx, "daily", "me", 0); err != nil || !got {
		t.Errorf("acquire without ttl %v %v", got, err)
	}
	client.Travel(23 * time.Hour)
	if owner, _ := store.LockOwner(ctx, "daily"); owner != "me" {
		t.Errorf("a lock without ttl expired early: %q", owner)
	}
}

func TestTTLIndexes(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	m := mongodb.From(ctx)
	if err := m.CacheStore().CreateTTLIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.SessionStore(time.Hour).CreateTTLIndex(ctx); err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{"cache", "cache_locks", "sessions"} {
		indexes, err := schema.Indexes(ctx, collection)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(indexes, func(ix schema.IndexInfo) bool { return ix.Type == "ttl" }) {
			t.Errorf("%s has no TTL index: %+v", collection, indexes)
		}
	}
}

func TestTheSessionStore(t *testing.T) {
	client := newApp(t, nil).Freeze()
	ctx := client.Context()
	store := mongodb.From(ctx).SessionStore(time.Hour)

	if payload, err := store.Read(ctx, "missing"); err != nil || payload != nil {
		t.Errorf("read missing %q %v", payload, err)
	}
	write := session.Write{IP: "127.0.0.1", UserAgent: "Go", UserID: "42"}
	if err := store.Write(ctx, "abc", []byte("payload"), write); err != nil {
		t.Fatal(err)
	}
	payload, err := store.Read(ctx, "abc")
	if err != nil || string(payload) != "payload" {
		t.Fatalf("read %q %v", payload, err)
	}
	doc, _ := mongodb.Table("sessions").First[bson.M](ctx)
	if doc["user_id"] != "42" || doc["ip_address"] != "127.0.0.1" || doc["user_agent"] != "Go" {
		t.Errorf("stored %v", doc)
	}
	if _, ok := doc["payload"].(bson.Binary); !ok {
		t.Errorf("payload is %T", doc["payload"])
	}

	if err := store.Destroy(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, "abc", []byte("again"), session.Write{Existing: true}); err != nil {
		t.Fatal(err)
	}
	if payload, _ := store.Read(ctx, "abc"); payload != nil {
		t.Error("writing an existing session resurrected a destroyed one")
	}

	if err := store.Write(ctx, "one", []byte("1"), session.Write{UserID: "7"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, "two", []byte("2"), session.Write{UserID: "7"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, "guest", []byte("g"), session.Write{}); err != nil {
		t.Fatal(err)
	}
	if err := store.DestroyOthers(ctx, "7", "two"); err != nil {
		t.Fatal(err)
	}
	if p, _ := store.Read(ctx, "one"); p != nil {
		t.Error("the other session survived")
	}
	if p, _ := store.Read(ctx, "two"); string(p) != "2" {
		t.Error("the current session was destroyed")
	}

	client.Travel(2 * time.Hour)
	if p, _ := store.Read(ctx, "two"); p != nil {
		t.Error("an expired session was read")
	}
	if err := store.CollectGarbage(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("sessions").Count(ctx); n != 0 {
		t.Errorf("%d sessions left after garbage collection", n)
	}
}

func TestSessionsThroughTheApplication(t *testing.T) {
	client := newApp(t, nil, laraveltest.Env(map[string]string{"SESSION_DRIVER": "mongodb", "SESSION_TABLE": "web_sessions"}))
	ctx := client.Context()
	store := mongodb.From(ctx).SessionStore(time.Hour)
	if err := store.Write(ctx, "x", []byte("y"), session.Write{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("web_sessions").Count(ctx); n != 1 {
		t.Errorf("SESSION_TABLE wasn't used: %d", n)
	}
}

func TestTheQueueDriver(t *testing.T) {
	client := newApp(t, nil).Freeze()
	ctx := client.Context()
	driver := mongodb.From(ctx).QueueDriver()

	if err := driver.Push(ctx, "default", []byte("first"), 0); err != nil {
		t.Fatal(err)
	}
	if err := driver.Push(ctx, "default", []byte("later"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := driver.PushBulk(ctx, "emails", [][]byte{[]byte("a"), []byte("b")}); err != nil {
		t.Fatal(err)
	}
	sizes, err := driver.Sizes(ctx, "default")
	if err != nil || sizes.Pending != 1 || sizes.Delayed != 1 || sizes.Reserved != 0 || sizes.OldestPending.IsZero() {
		t.Fatalf("sizes %+v %v", sizes, err)
	}

	job, err := driver.Reserve(ctx, []string{"high", "default"})
	if err != nil || job == nil {
		t.Fatalf("reserve %v %v", job, err)
	}
	if job.Queue() != "default" || string(job.Payload()) != "first" || job.Attempts() != 1 {
		t.Errorf("job %s %s %d", job.Queue(), job.Payload(), job.Attempts())
	}
	if again, _ := driver.Reserve(ctx, []string{"default"}); again != nil {
		t.Error("a reserved or delayed job was reserved")
	}
	if renewed, err := job.Renew(ctx); err != nil || !renewed {
		t.Errorf("renew %v %v", renewed, err)
	}
	if released, err := job.Release(ctx, 0); err != nil || !released {
		t.Errorf("release %v %v", released, err)
	}
	retried, err := driver.Reserve(ctx, []string{"default"})
	if err != nil || retried == nil || retried.Attempts() != 2 {
		t.Fatalf("retry %v %v", retried, err)
	}
	if held, _ := job.Delete(ctx); held {
		t.Error("the first reservation still held the job")
	}

	client.Travel(queue.Lease + time.Second)
	expired, err := driver.Reserve(ctx, []string{"default"})
	if err != nil || expired == nil || string(expired.Payload()) != "first" || expired.Attempts() != 3 {
		t.Fatalf("an expired reservation wasn't taken over: %v %v", expired, err)
	}
	if held, _ := retried.Renew(ctx); held {
		t.Error("the expired reservation renewed")
	}
	if held, err := expired.Delete(ctx); err != nil || !held {
		t.Errorf("delete %v %v", held, err)
	}
	later, err := driver.Reserve(ctx, []string{"default"})
	if err != nil || later == nil || string(later.Payload()) != "later" {
		t.Fatalf("the delayed job %v %v", later, err)
	}
	sizes, _ = driver.Sizes(ctx, "default")
	if sizes.Reserved != 1 || sizes.Pending != 0 {
		t.Errorf("sizes %+v", sizes)
	}
	cleared, err := driver.Clear(ctx, "emails")
	if err != nil || cleared != 2 {
		t.Errorf("clear %d %v", cleared, err)
	}
	if err := driver.PushBulk(ctx, "x", nil); err != nil {
		t.Error(err)
	}
}

type recordJob struct {
	Note string `json:"note"`
}

func (j recordJob) Handle(ctx context.Context) error {
	return mongodb.Table("notes").Insert(ctx, bson.M{"note": j.Note})
}

func TestQueuedJobsRunThroughTheConnection(t *testing.T) {
	client := newApp(t, nil, laraveltest.Env(map[string]string{"QUEUE_CONNECTION": "mongodb"}), laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
		options.Jobs = []any{recordJob{}}
	}))
	ctx := client.Context()
	if _, err := queue.Dispatch(ctx, recordJob{Note: "hello"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := mongodb.Table("jobs").WhereEq("queue", "default").Count(ctx); n != 1 {
		t.Fatalf("%d jobs stored", n)
	}
	client.Command("queue:work mongodb --stop-when-empty").AssertSuccessful()
	if n, _ := mongodb.Table("notes").WhereEq("note", "hello").Count(ctx); n != 1 {
		t.Errorf("the job didn't run: %d notes", n)
	}
	if n, _ := mongodb.Table("jobs").Count(ctx); n != 0 {
		t.Errorf("%d jobs left", n)
	}
}
