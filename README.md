# MongoDB for Laravel for Go

MongoDB for [Laravel for Go](https://go.laravel.com), after [Laravel MongoDB](https://github.com/mongodb/laravel-mongodb) (`mongodb/laravel-mongodb`): connections configured from the environment, a fluent query builder that writes MongoDB queries, aggregation pipelines and Atlas Search, document models with relationships and embedded documents, a schema builder for collections and indexes, migrations, and a `mongodb` cache store, session store, queue connection and search engine. It runs on the official [MongoDB Go driver v2](https://github.com/mongodb/mongo-go-driver).

Tests run without a server: package `mongodbtest` keeps databases in memory and runs the queries the package writes.

## Install

```shell
go get github.com/reusserdesign/laravel-go-mongodb
```

In `bootstrap/app.go`, install the package:

```go
import mongodb "github.com/reusserdesign/laravel-go-mongodb"

Packages: []laravel.Package{
	mongodb.New(),
},
```

and point it at a deployment in `.env`:

```ini
MONGODB_URI=mongodb://127.0.0.1:27017/laravel
```

The package connects on first use, so an application starts without a reachable server.

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `MONGODB_URI` | none | The connection string of the `mongodb` connection, such as `mongodb+srv://user:pass@cluster.mongodb.net/shop` |
| `MONGODB_DATABASE` | the URI's path | The database. With a URI and neither, the application doesn't start. |
| `MONGODB_CONNECTION` | `mongodb` | The connection queries use unless they name one |
| `MONGODB_CACHE_CONNECTION`, `MONGODB_CACHE_LOCK_CONNECTION` | the default connection | Where the cache store keeps values and locks |
| `DB_CACHE_TABLE`, `DB_CACHE_LOCK_TABLE` | `cache`, `cache_locks` | The cache store's collections (the framework's settings) |
| `MONGODB_CACHE_LOCK_LOTTERY` | `2,100` | The chance that acquiring a lock deletes expired locks |
| `SESSION_CONNECTION`, `SESSION_TABLE` | the default connection, `sessions` | Where the session store keeps sessions (the framework's settings) |
| `MONGODB_QUEUE_CONNECTION`, `MONGODB_QUEUE_COLLECTION`, `MONGODB_QUEUE` | the default connection, `jobs`, `default` | The queue connection's jobs |
| `MONGODB_SEARCH_CONNECTION` | the default connection | The database of the search engine's collections |
| `MONGODB_MIGRATIONS_COLLECTION` | `migrations` | Which migrations ran |

Add connections, client options, search index definitions and migrations in code:

```go
mongodb.New(func(cfg *mongodb.Config) {
	cfg.Connections["archive"] = mongodb.ConnectionConfig{
		URI:     os.Getenv("ARCHIVE_MONGODB_URI"),
		Options: []*options.ClientOptions{options.Client().SetServerAPIOptions(options.ServerAPI(options.ServerAPIVersion1))},
	}
	cfg.Migrations = migrations.Mongo
})
```

`ConnectionConfig.Client` takes a `*mongo.Client` the application connected itself, such as one with auto encryption.

## Queries

`mongodb.Table` (or `mongodb.Collection`) starts a query, which finds the connection through the context it runs with, as `DB::table` does. Methods follow Laravel's query builder, and reads decode into structs, maps or `bson.D`:

```go
users, err := mongodb.Table("users").
	WhereGt("votes", 100).
	OrWhere("name", "like", "T%").
	WhereIn("role", []string{"admin", "editor"}).
	OrderByDesc("created_at").
	Limit(10).
	Get[models.User](r)

count, err := mongodb.Table("users").WhereNull("deleted_at").Count(r)
total, err := mongodb.Table("orders").Sum[int](r, "items.*.price")
emails, err := mongodb.Table("users").Pluck[string](r, "email")
user, err := mongodb.Table("users").Find[bson.M](r, "5f3e2c1b9a8d7e6f5a4b3c2d")
```

Where takes Laravel MongoDB's operators: `=`, `!=`, `<`, `<=`, `>`, `>=`, `like`, `not like`, `regex` (a delimited string such as `/^jo/i`, or a `bson.Regex`), `exists`, `type`, `mod`, `size`, `all`, `elemmatch`, `near`, `geowithin` and `geointersects`. There are also `WhereBetween`, `WhereNotBetween`, `WhereExists`, `WhereLike`, `WhereRegex`, `WhereDate`, `WhereYear`, `WhereMonth`, `WhereDay`, `WhereTime`, `WhereGroup`, `WhereNot` and `WhereRaw(bson.D)`. As in Laravel MongoDB, `id` means `_id`, and a 24 hex digit string compared with an `_id` is an ObjectID.

Writes:

```go
id, err := mongodb.Table("users").InsertGetID(r, bson.M{"name": "John"})
n, err := mongodb.Table("users").WhereEq("_id", id).Update(r, mongodb.Values{
	"name":  "Johnny",
	"$push": bson.M{"tags": "vip"},
})
_, err = users.Increment(r, "votes", 5)
_, err = users.Push(r, "tags", []string{"a", "b"}) // PushUnique uses $addToSet
_, err = users.Pull(r, "tags", "a")
_, err = users.Unset(r, "legacy_field")
_, err = users.Upsert(r, rows, []string{"email"}, "name")
```

`GroupBy` with `Get` or `AggregateByGroup` compiles to a pipeline, `Distinct("country").Get[string]` returns distinct values, and `ToMQL` returns the command a query runs. `Aggregate()` builds any pipeline after the query's clauses:

```go
totals, err := mongodb.Table("orders").WhereEq("status", "paid").Aggregate().
	Group(bson.D{{"_id", "$customer_id"}, {"total", bson.D{{"$sum", "$amount"}}}}).
	Sort(bson.D{{"total", -1}}).
	Get[Total](r)
```

Atlas Search and Vector Search:

```go
posts, err := mongodb.Table("posts").Search[Post](r, bson.D{
	{"text", bson.D{{"query", "coffee"}, {"path", "title"}, {"fuzzy", bson.D{}}}},
})
similar, err := mongodb.Table("posts").VectorSearch[Post](r, mongodb.VectorSearch{
	Index: "vector", Path: "embedding", QueryVector: embedding, Limit: 5,
})
titles, err := mongodb.Table("posts").Autocomplete(r, "title", "cof")
```

`mongodb.Transaction(ctx, fn)` runs `fn` in a transaction (on a replica set or sharded cluster), and `Raw` hands a query's driver collection to a function for anything else.

## Models

Package `document` maps structs to documents, as Laravel MongoDB's models do. The `ID` field is `_id`: a `string` ID is stored as an ObjectID and read back as hex, `bson.ObjectID` and `uuid.UUID` (stored as a UUID binary) work too. `CreatedAt` and `UpdatedAt` are stamped, and a `DeletedAt *time.Time` field turns on soft deletes. Keys are each field's name in snake case unless a `bson` or `db` tag names it.

```go
type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	RoleIDs   []string  `json:"role_ids" bson:"role_ids"`
	Address   *Address  `json:"address" model:"embeds_one"`
	Posts     []Post    `json:"posts,omitzero" model:"has_many"`
	Roles     []Role    `json:"roles,omitzero" model:"belongs_to_many"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

err := document.Create(r, &user)
users, err := document.Query[User]().WhereGt("votes", 10).With("posts", "roles").Get(r)
err = document.Update(r, &user, mongodb.Values{"name": "Taylor"})
err = document.Push(r, &user, "tags", "vip")
err = document.Attach(r, &user, "roles", roleID) // Detach, Sync
err = document.SaveEmbedded(r, &user, "address", &Address{City: "Milwaukee"})
err = document.Delete(r, &post) // soft deletes; Restore, ForceDelete
```

Relationships are `belongs_to`, `has_one`, `has_many`, `belongs_to_many` (arrays of IDs on both sides, such as `role_ids` and `user_ids`, as Laravel MongoDB keeps them), `embeds_one` and `embeds_many`, with the `foreign_key`, `owner_key`, `local_key` and `related_key` options. `With("posts.user")` loads nested relationships. Embedded documents get an ObjectID and timestamps, are updated in place with the positional operator, and are removed with `DestroyEmbedded`.

The collection is the struct's name in snake case, made plural, unless it has a `CollectionName` (or `TableName`) method, and `ConnectionName` picks another connection. Models may implement go.laravel.com/model's `Creating`, `Updating` and `Deleting` hooks, and `SchemaVersioned` (`CurrentSchemaVersion` and `MigrateSchema`), as with the `HasSchemaVersion` trait.

## Schema and migrations

Package `schema` creates collections and indexes:

```go
err := schema.Create(ctx, "users", func(c *schema.Blueprint) {
	c.Unique("email")
	c.Index("country", "created_at").Name("country_created")
	c.SparseAndUnique("username")
	c.Expire("verified_at", 3600) // a TTL index
	c.Geospatial("2dsphere", "location")
	c.VectorSearchIndex(bson.D{{"fields", bson.A{bson.D{
		{"type", "vector"}, {"path", "embedding"}, {"numDimensions", 1536}, {"similarity", "cosine"},
	}}}}, "vector")
})
```

It also has `Table`, `Drop`, `Rename`, `DropAllCollections`, `HasCollection`, `HasColumn(s)`, `HasIndex`, `Collections`, `Columns` (sampled), `Indexes`, `DropIndex`, `RenameColumn`, `JSONSchema`, `SearchIndex` and `Capped`.

`mongodb:migrate` runs `Config.Migrations` (each a `mongodb.Migration` with a `Name` and `Run`), recording them in the `migrations` collection. An application with a SQL database may call `schema` from its ordinary migrations instead.

The cache and session stores and the cache locks expire documents themselves, and also take TTL indexes so the server deletes them, as `createTTLIndex` does in PHP. Add them in a migration:

```go
m := mongodb.From(ctx)
if err := m.CacheStore().CreateTTLIndexes(ctx); err != nil {
	return err
}
return m.SessionStore(0).CreateTTLIndex(ctx)
```

## Cache, sessions, queues and search

| Setting | |
| --- | --- |
| `CACHE_STORE=mongodb` | Values and atomic locks, with `$inc` increments and single-command `Add` and lock acquisition |
| `SESSION_DRIVER=mongodb` | One document per session, with the user, IP address and user agent |
| `QUEUE_CONNECTION=mongodb` | Jobs reserved with `findOneAndUpdate`, so each goes to one worker; run them with `laravel queue:work mongodb` |
| `SEARCH_ENGINE=mongodb` | Laravel's search over Atlas Search, as the Scout engine does: a collection per index, `laravel search:index` creates its `scout` search index (and a `scout_vector` index for embedded models), and searches without terms work on any MongoDB |

## Commands

| Command | |
| --- | --- |
| `mongodb:migrate [--database=name]` | Run the pending MongoDB migrations |
| `mongodb:migrate:status [--database=name]` | Show which migrations ran |

## Testing an application

Install the package with `mongodbtest.Memory()` (or `mongodbtest.Database(t)`, which uses a fresh database on `LARAVEL_GO_MONGODB_TEST_URI`'s server when it's set) and the application's MongoDB code runs in memory:

```go
client := laraveltest.New(t, laravel.Options{
	Packages: []laravel.Package{mongodb.New(mongodbtest.Database(t))},
})
```

`mongodbtest.Context(t)` returns a context with a connection of its own, for code that runs outside an application. The in-memory backend runs the query and update operators, update pipelines, aggregation stages and unique indexes the package writes, and rolls transactions back; commands that need a server, such as `$search`, return an error wrapping `mongodb.ErrUnsupported`.

## Differences from Laravel MongoDB

- Models are plain structs with package functions, as go.laravel.com/model's are, not classes: no magic attributes, dirty tracking or casts beyond Go types. Field types are the casts: `string` IDs and fields tagged `bson:",objectid"` are ObjectIDs, `uuid.UUID` is a UUID binary (`BinaryUuid`), `time.Time` is a BSON date.
- `and` binds tighter than `or`, as in SQL: `a and b or c` is `(a and b) or c`. The PHP builder flattens mixed clauses into `{$and: [a, b], $or: [c]}`. `WhereNotBetween` excludes its bounds.
- `Aggregate()` puts the query's clauses in a leading `$match`, where the PHP builder refuses them, and Atlas searches filter with them after the `$search` stage.
- MongoDB migrations run with `mongodb:migrate`, since the framework's `migrate` runs on a SQL database.
- The queue keeps Unix-second times and Laravel's job fields, plus a `reservation` token so a worker whose lease ran out can't delete a job another worker took over. Failed jobs go to the framework's failed jobs store.
- The search engine searches the model's text fields (or every field without any), counts with `total` rather than `lowerBound`, and adds semantic searches through Vector Search. It doesn't keep Scout's soft delete metadata.
- Not ported: hybrid SQL-to-MongoDB relationships (`HybridRelations`), morph relationships, Queryable Encryption commands, the GridFS filesystem, the batch repository, the validation presence verifier, `MassPrunable`, and the Laravel Boost tools.

## Testing this package

```shell
go test ./...
```

The tests use the in-memory backend. To run them on a server too, which also checks that the in-memory backend agrees with it, name it in `LARAVEL_GO_MONGODB_TEST_URI`; each test gets a database of its own that it drops:

```shell
LARAVEL_GO_MONGODB_TEST_URI=mongodb://127.0.0.1:27017 go test ./...
```

Transaction tests skip on a server that isn't a replica set.
