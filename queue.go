package mongodb

import (
	"context"
	"time"

	"go.laravel.com/queue"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// QueueDriver is the mongodb queue driver, after Laravel MongoDB's
// MongoQueue. Each job is a document of the jobs collection with the
// fields of Laravel's jobs table: queue, payload, attempts, reserved,
// reserved_at, available_at and created_at, as Unix seconds. A worker
// reserves the next available job with findOneAndUpdate, so two workers
// never get the same job, and a reservation older than queue.Lease makes
// the job available again. A QueueDriver is safe for concurrent use.
type QueueDriver struct {
	m   *Mongo
	cfg QueueConfig
}

// QueueDriver returns the package's queue driver.
func (m *Mongo) QueueDriver() *QueueDriver {
	return &QueueDriver{m: m, cfg: m.Config().Queue}
}

func (d *QueueDriver) jobs() (*Query, error) {
	conn, err := d.m.Connection(d.cfg.Connection)
	if err != nil {
		return nil, err
	}

	return conn.Table(d.cfg.Collection), nil
}

func unix(t time.Time) int64 { return t.Unix() }

func (d *QueueDriver) job(queueName string, payload []byte, at time.Time, delay time.Duration) bson.D {
	return bson.D{
		{Key: "_id", Value: bson.NewObjectID()},
		{Key: "queue", Value: queueName},
		{Key: "payload", Value: string(payload)},
		{Key: "attempts", Value: int32(0)},
		{Key: "reserved", Value: int32(0)},
		{Key: "reserved_at", Value: nil},
		{Key: "available_at", Value: unix(at.Add(max(delay, 0)))},
		{Key: "created_at", Value: unix(at)},
	}
}

// Push stores payload on queue, available after delay.
func (d *QueueDriver) Push(ctx context.Context, queueName string, payload []byte, delay time.Duration) error {
	q, err := d.jobs()
	if err != nil {
		return err
	}

	return q.conn.backend.Insert(ctx, q.conn.namespace(q.collection), []bson.D{d.job(queueName, payload, now(ctx), delay)})
}

// PushBulk stores payloads on queue in one insert.
func (d *QueueDriver) PushBulk(ctx context.Context, queueName string, payloads [][]byte) error {
	if len(payloads) == 0 {
		return nil
	}
	q, err := d.jobs()
	if err != nil {
		return err
	}
	t := now(ctx)
	docs := make([]bson.D, len(payloads))
	for i, payload := range payloads {
		docs[i] = d.job(queueName, payload, t, 0)
	}

	return q.conn.backend.Insert(ctx, q.conn.namespace(q.collection), docs)
}

// available matches the jobs of queueName a worker may take: available
// now, and not reserved, or reserved longer ago than queue.Lease.
func available(queueName string, at time.Time) bson.D {
	return bson.D{
		{Key: "queue", Value: queueName},
		{Key: "available_at", Value: bson.D{{Key: "$lte", Value: unix(at)}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "reserved_at", Value: nil}},
			bson.D{{Key: "reserved_at", Value: bson.D{{Key: "$lte", Value: unix(at.Add(-queue.Lease))}}}},
		}},
	}
}

// Reserve takes the oldest available job from the first of queues that has
// one, counting an attempt.
func (d *QueueDriver) Reserve(ctx context.Context, queues []string) (queue.Reserved, error) {
	q, err := d.jobs()
	if err != nil {
		return nil, err
	}
	ns := q.conn.namespace(q.collection)
	for _, name := range queues {
		t := now(ctx)
		token := bson.NewObjectID()
		doc, err := q.conn.backend.FindOneAndUpdate(ctx, ns, available(name, t), bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "reserved", Value: int32(1)},
				{Key: "reserved_at", Value: unix(t)},
				{Key: "reservation", Value: token},
			}},
			{Key: "$inc", Value: bson.D{{Key: "attempts", Value: int32(1)}}},
		}, backend.FindAndModify{
			Sort:        bson.D{{Key: "available_at", Value: int32(1)}, {Key: "_id", Value: int32(1)}},
			ReturnAfter: true,
		})
		if err != nil {
			return nil, err
		}
		if doc == nil {
			continue
		}
		return &reservedJob{
			driver:   d,
			id:       doc.Lookup("_id").ObjectID(),
			token:    token,
			queue:    name,
			payload:  []byte(doc.Lookup("payload").StringValue()),
			attempts: int(doc.Lookup("attempts").AsInt64()),
		}, nil
	}

	return nil, nil
}

// Clear deletes every job on queue.
func (d *QueueDriver) Clear(ctx context.Context, queueName string) (int64, error) {
	q, err := d.jobs()
	if err != nil {
		return 0, err
	}

	return q.WhereEq("queue", queueName).Delete(ctx)
}

// Sizes counts queue's pending, delayed and reserved jobs.
func (d *QueueDriver) Sizes(ctx context.Context, queueName string) (queue.Sizes, error) {
	q, err := d.jobs()
	if err != nil {
		return queue.Sizes{}, err
	}
	t := now(ctx)
	jobs := q.WhereEq("queue", queueName)
	var sizes queue.Sizes
	pending, err := jobs.WhereRaw(available(queueName, t)).Count(ctx)
	if err != nil {
		return sizes, err
	}
	delayed, err := jobs.WhereNull("reserved_at").WhereGt("available_at", unix(t)).Count(ctx)
	if err != nil {
		return sizes, err
	}
	reserved, err := jobs.WhereGt("reserved_at", unix(t.Add(-queue.Lease))).Count(ctx)
	if err != nil {
		return sizes, err
	}
	sizes = queue.Sizes{Pending: int64(pending), Delayed: int64(delayed), Reserved: int64(reserved)}
	if pending > 0 {
		oldest, err := jobs.WhereRaw(available(queueName, t)).Min[int64](ctx, "created_at")
		if err != nil {
			return sizes, err
		}
		sizes.OldestPending = time.Unix(oldest, 0)
	}

	return sizes, nil
}

// Close disconnects the package's connections when the application
// closes its queue connections.
func (d *QueueDriver) Close() error {
	return d.m.Close(context.Background())
}

type reservedJob struct {
	driver   *QueueDriver
	id       bson.ObjectID
	token    bson.ObjectID
	queue    string
	payload  []byte
	attempts int
}

func (j *reservedJob) Queue() string   { return j.queue }
func (j *reservedJob) Payload() []byte { return j.payload }
func (j *reservedJob) Attempts() int   { return j.attempts }

func (j *reservedJob) mine() (*Query, error) {
	q, err := j.driver.jobs()
	if err != nil {
		return nil, err
	}

	return q.WhereRaw(bson.D{{Key: "_id", Value: j.id}, {Key: "reservation", Value: j.token}}), nil
}

// Renew extends the reservation and reports whether the worker still
// holds the job.
func (j *reservedJob) Renew(ctx context.Context) (bool, error) {
	q, err := j.mine()
	if err != nil {
		return false, err
	}
	result, err := q.conn.backend.Update(ctx, q.conn.namespace(q.collection), bson.D{{Key: "_id", Value: j.id}, {Key: "reservation", Value: j.token}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "reserved_at", Value: unix(now(ctx))}}}}, false, false)

	return result.Matched > 0, err
}

// Delete deletes the job if the worker still holds it.
func (j *reservedJob) Delete(ctx context.Context) (bool, error) {
	q, err := j.mine()
	if err != nil {
		return false, err
	}
	n, err := q.Limit(1).Delete(ctx)

	return n > 0, err
}

// Release makes the job available again after delay, keeping its
// attempts, if the worker still holds it.
func (j *reservedJob) Release(ctx context.Context, delay time.Duration) (bool, error) {
	q, err := j.mine()
	if err != nil {
		return false, err
	}
	result, err := q.conn.backend.Update(ctx, q.conn.namespace(q.collection), bson.D{{Key: "_id", Value: j.id}, {Key: "reservation", Value: j.token}},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "reserved", Value: int32(0)},
				{Key: "reserved_at", Value: nil},
				{Key: "available_at", Value: unix(now(ctx).Add(max(delay, 0)))},
			}},
			{Key: "$unset", Value: bson.D{{Key: "reservation", Value: ""}}},
		}, false, false)

	return result.Matched > 0, err
}

var (
	_ queue.Driver     = (*QueueDriver)(nil)
	_ queue.BulkPusher = (*QueueDriver)(nil)
	_ queue.Sizer      = (*QueueDriver)(nil)
)
