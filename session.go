package mongodb

import (
	"context"
	"time"

	"go.laravel.com/session"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// SessionStore is the mongodb session store, after Laravel MongoDB's
// MongoDbSessionHandler. Each session is a document of the sessions
// collection: {_id: id, payload (binary), last_activity, expires_at,
// user_id, ip_address, user_agent}. A SessionStore is safe for concurrent
// use.
type SessionStore struct {
	m        *Mongo
	cfg      SessionConfig
	lifetime time.Duration
}

// SessionStore returns the package's session store, which
// SESSION_DRIVER=mongodb selects, keeping idle sessions for lifetime.
func (m *Mongo) SessionStore(lifetime time.Duration) *SessionStore {
	return &SessionStore{m: m, cfg: m.Config().Session, lifetime: lifetime}
}

func (s *SessionStore) sessions() (*Query, error) {
	conn, err := s.m.Connection(s.cfg.Connection)
	if err != nil {
		return nil, err
	}

	return conn.Table(s.cfg.Collection), nil
}

// Read returns the payload of the session id, or nil when there's no
// unexpired session.
func (s *SessionStore) Read(ctx context.Context, id string) ([]byte, error) {
	q, err := s.sessions()
	if err != nil {
		return nil, err
	}
	docs, err := q.WhereRaw(literalID(id)).WhereGe("expires_at", dateTime(now(ctx))).Limit(1).Get[bson.Raw](ctx)
	if err != nil || len(docs) == 0 {
		return nil, err
	}
	payload := loaded(docs[0].Lookup("payload"))
	if payload == nil {
		payload = []byte{}
	}

	return payload, nil
}

// Write stores the payload of the session id. For a session that existed
// when the request started, it updates the document only if it still
// exists, so a session destroyed meanwhile stays destroyed.
func (s *SessionStore) Write(ctx context.Context, id string, payload []byte, write session.Write) error {
	q, err := s.sessions()
	if err != nil {
		return err
	}
	t := now(ctx)
	var userID any
	if write.UserID != "" {
		userID = write.UserID
	}
	doc := bson.D{
		{Key: "payload", Value: bson.Binary{Data: payload}},
		{Key: "last_activity", Value: dateTime(t)},
		{Key: "expires_at", Value: dateTime(t.Add(s.lifetime))},
		{Key: "user_id", Value: userID},
		{Key: "ip_address", Value: write.IP},
		{Key: "user_agent", Value: write.UserAgent},
	}
	_, err = q.conn.backend.Replace(ctx, q.conn.namespace(q.collection), literalID(id), doc, !write.Existing)

	return err
}

// Destroy deletes the session id.
func (s *SessionStore) Destroy(ctx context.Context, id string) error {
	q, err := s.sessions()
	if err != nil {
		return err
	}
	_, err = q.WhereRaw(literalID(id)).Limit(1).Delete(ctx)

	return err
}

// CollectGarbage deletes the sessions idle longer than the lifetime, for a
// collection without the TTL index that CreateTTLIndex adds.
func (s *SessionStore) CollectGarbage(ctx context.Context) error {
	q, err := s.sessions()
	if err != nil {
		return err
	}
	_, err = q.WhereLt("last_activity", dateTime(now(ctx).Add(-s.lifetime))).Delete(ctx)

	return err
}

// DestroyOthers deletes the sessions of userID other than except, such as
// after a password change.
func (s *SessionStore) DestroyOthers(ctx context.Context, userID, except string) error {
	q, err := s.sessions()
	if err != nil {
		return err
	}
	_, err = q.WhereEq("user_id", userID).WhereRaw(bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: except}}}}).Delete(ctx)

	return err
}

// CreateTTLIndex indexes expires_at with expireAfterSeconds 0, so the
// server deletes expired sessions, as Laravel MongoDB's createTTLIndex
// does. Call it from a migration.
func (s *SessionStore) CreateTTLIndex(ctx context.Context) error {
	q, err := s.sessions()
	if err != nil {
		return err
	}

	return createTTLIndex(ctx, q)
}

var (
	_ session.Store            = (*SessionStore)(nil)
	_ session.GarbageCollector = (*SessionStore)(nil)
	_ session.UserSessions     = (*SessionStore)(nil)
)
