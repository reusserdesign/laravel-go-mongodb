package document_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/document"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
)

type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Votes     int       `json:"votes"`
	RoleIDs   []string  `json:"role_ids" bson:"role_ids"`
	Address   *Address  `json:"address" model:"embeds_one"`
	Addresses []Address `json:"addresses" model:"embeds_many"`
	Posts     []Post    `json:"posts,omitzero" model:"has_many"`
	Profile   *Profile  `json:"profile,omitzero" model:"has_one"`
	Roles     []Role    `json:"roles,omitzero" model:"belongs_to_many"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	creating int
}

func (u *User) Creating(context.Context) error {
	u.creating++
	if u.Name == "invalid" {
		return errors.New("invalid name")
	}

	return nil
}

func (u *User) Updating(_ context.Context, values db.Values) error {
	if name, ok := values["name"].(string); ok && name == "locked" {
		return errors.New("locked")
	}

	return nil
}

type Address struct {
	ID        string    `json:"id"`
	City      string    `json:"city"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Post struct {
	ID        bson.ObjectID `json:"id"`
	UserID    string        `json:"user_id"`
	Title     string        `json:"title"`
	Tags      []string      `json:"tags"`
	Comments  []*Comment    `json:"comments" model:"embeds_many"`
	User      *User         `json:"user,omitzero" model:"belongs_to"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	DeletedAt *time.Time    `json:"deleted_at"`
}

func (u *Post) Deleting(context.Context) error {
	if u.Title == "keep" {
		return errors.New("kept")
	}

	return nil
}

type Comment struct {
	ID   bson.ObjectID `json:"id"`
	Body string        `json:"body"`
}

type Profile struct {
	ID     string `json:"id"`
	UserID string `json:"user_id" bson:"user_id,objectid"`
	Bio    string `json:"bio"`
}

type Role struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	UserIDs []string `json:"user_ids" bson:"user_ids"`
	Users   []User   `json:"users,omitzero" model:"belongs_to_many"`
}

type Item struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func (Item) CollectionName() string { return "inventory" }

type Versioned struct {
	ID            string `json:"id"`
	FullName      string `json:"full_name"`
	First, Last   string
	SchemaVersion int `json:"schema_version"`
}

func (*Versioned) CurrentSchemaVersion() int { return 2 }

func (v *Versioned) MigrateSchema(from int) {
	if from < 2 {
		v.FullName = v.First + " " + v.Last
	}
}

func TestCreateFindAndSave(t *testing.T) {
	ctx := mongodbtest.Context(t)
	u := User{Name: "John", Email: "john@example.com"}
	if err := document.Create(ctx, &u); err != nil {
		t.Fatal(err)
	}
	if len(u.ID) != 24 || u.CreatedAt.IsZero() || !u.CreatedAt.Equal(u.UpdatedAt) || u.creating != 1 {
		t.Fatalf("created %+v", u)
	}
	raw, err := mongodb.Table("users").First[bson.M](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["_id"].(bson.ObjectID); !ok {
		t.Errorf("the string ID is stored as an ObjectID, got %T", raw["_id"])
	}
	if _, ok := raw["created_at"].(bson.DateTime); !ok {
		t.Errorf("created_at is %T", raw["created_at"])
	}

	found, err := document.Find[User](ctx, u.ID)
	if err != nil || found.Name != "John" || !found.CreatedAt.Equal(u.CreatedAt) {
		t.Fatalf("find %+v, %v", found, err)
	}
	if !document.Is(&u, &found) {
		t.Error("Is says they differ")
	}

	found.Name = "Johnny"
	before := found.UpdatedAt
	time.Sleep(2 * time.Millisecond)
	if err := document.Save(ctx, &found); err != nil {
		t.Fatal(err)
	}
	fresh, err := document.Fresh(ctx, &found)
	if err != nil || fresh.Name != "Johnny" || !fresh.UpdatedAt.After(before) {
		t.Errorf("saved %+v, %v", fresh, err)
	}

	_, err = document.Find[User](ctx, bson.NewObjectID().Hex())
	var notFound *db.NotFoundError
	if !errors.As(err, &notFound) || notFound.Table != "users" {
		t.Errorf("find missing: %v", err)
	}
	if err := document.Create(ctx, &User{Name: "invalid"}); err == nil {
		t.Error("the creating hook didn't stop the insert")
	}
	if err := document.Save(ctx, &User{Name: "new"}); err != nil {
		t.Errorf("save of a new model: %v", err)
	}
	if n, _ := document.Query[User]().Count(ctx); n != 2 {
		t.Errorf("count %d", n)
	}
}

func TestUpdateIncrementAndArrays(t *testing.T) {
	ctx := mongodbtest.Context(t)
	u := User{Name: "Jane"}
	if err := document.Create(ctx, &u); err != nil {
		t.Fatal(err)
	}
	if err := document.Update(ctx, &u, mongodb.Values{"email": "jane@example.com"}); err != nil {
		t.Fatal(err)
	}
	if u.Email != "jane@example.com" {
		t.Errorf("email %q", u.Email)
	}
	if err := document.Update(ctx, &u, mongodb.Values{"name": "locked"}); err == nil {
		t.Error("the updating hook didn't stop the update")
	}
	if err := document.Increment(ctx, &u, "votes", 3); err != nil {
		t.Fatal(err)
	}
	if err := document.Decrement(ctx, &u, "votes", 1); err != nil {
		t.Fatal(err)
	}
	if u.Votes != 2 {
		t.Errorf("votes %d", u.Votes)
	}
	raw, _ := mongodb.Table("users").First[bson.M](ctx)
	if _, ok := raw["votes"].(int64); !ok {
		if _, ok := raw["votes"].(int32); !ok {
			t.Errorf("votes became %T", raw["votes"])
		}
	}

	p := Post{Title: "Hello"}
	if err := document.Create(ctx, &p); err != nil {
		t.Fatal(err)
	}
	if err := document.Push(ctx, &p, "tags", []string{"go", "mongo"}); err != nil {
		t.Fatal(err)
	}
	if err := document.PushUnique(ctx, &p, "tags", "go"); err != nil {
		t.Fatal(err)
	}
	if err := document.Pull(ctx, &p, "tags", "mongo"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Tags, []string{"go"}) {
		t.Errorf("tags %v", p.Tags)
	}
	if err := document.Unset(ctx, &p, "tags"); err != nil {
		t.Fatal(err)
	}
	if p.Tags != nil {
		t.Errorf("tags after unset %v", p.Tags)
	}
	if err := document.Update(ctx, &Post{}, mongodb.Values{"title": "x"}); err == nil {
		t.Error("updating a model without an ID worked")
	}

	n, err := document.Query[User]().WhereEq("name", "Jane").Update(ctx, mongodb.Values{"votes": 10})
	if err != nil || n != 1 {
		t.Errorf("builder update %d, %v", n, err)
	}
	if _, err := document.Query[User]().Increment(ctx, "votes", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := document.Query[User]().Decrement(ctx, "votes", 1); err != nil {
		t.Fatal(err)
	}
	votes, err := document.Query[User]().Value[int](ctx, "votes")
	if err != nil || votes != 14 {
		t.Errorf("votes %d, %v", votes, err)
	}
}

func TestSoftDeletes(t *testing.T) {
	ctx := mongodbtest.Context(t)
	posts := []Post{{Title: "a"}, {Title: "b"}, {Title: "keep"}}
	if err := document.CreateMany(ctx, posts); err != nil {
		t.Fatal(err)
	}
	if err := document.Delete(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	if !document.Trashed(&posts[0]) || posts[0].DeletedAt == nil {
		t.Error("the deleted post isn't trashed")
	}
	if err := document.Delete(ctx, &posts[2]); err == nil {
		t.Error("the deleting hook didn't stop the delete")
	}
	count := func(b *document.Builder[Post]) int {
		t.Helper()
		n, err := b.Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(document.Query[Post]()) != 2 || count(document.Query[Post]().WithTrashed()) != 3 || count(document.Query[Post]().OnlyTrashed()) != 1 {
		t.Error("the soft delete scope is wrong")
	}
	if _, err := document.Find[Post](ctx, posts[0].ID); err == nil {
		t.Error("found a soft deleted post")
	}
	if err := document.Restore(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	if document.Trashed(&posts[0]) || count(document.Query[Post]()) != 3 {
		t.Error("restore didn't restore")
	}
	n, err := document.Query[Post]().WhereIn("title", []string{"a", "b"}).Delete(ctx)
	if err != nil || n != 2 || count(document.Query[Post]().OnlyTrashed()) != 2 {
		t.Errorf("builder delete %d, %v", n, err)
	}
	if n, _ := document.Query[Post]().Restore(ctx); n != 2 {
		t.Errorf("builder restore %d", n)
	}
	if _, err := document.Destroy[Post](ctx, posts[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := document.ForceDelete(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	if count(document.Query[Post]().WithTrashed()) != 2 {
		t.Error("force delete left the document")
	}
	if n, _ := document.Query[Post]().ForceDelete(ctx); n != 2 || count(document.Query[Post]().WithTrashed()) != 0 {
		t.Errorf("builder force delete %d", n)
	}
	if err := document.Restore(ctx, &User{ID: bson.NewObjectID().Hex()}); err == nil {
		t.Error("restored a model without soft deletes")
	}
	if _, err := document.Destroy[Post](ctx); err != nil {
		t.Error(err)
	}
}

func TestBelongsToAndHasMany(t *testing.T) {
	ctx := mongodbtest.Context(t)
	john, jane := User{Name: "John"}, User{Name: "Jane"}
	for _, u := range []*User{&john, &jane} {
		if err := document.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []Post{{Title: "one", UserID: john.ID}, {Title: "two", UserID: john.ID}, {Title: "three", UserID: jane.ID}} {
		if err := document.Create(ctx, &p); err != nil {
			t.Fatal(err)
		}
	}
	profile := Profile{Bio: "hi"}
	if err := document.CreateRelated(ctx, &john, "profile", &profile); err != nil {
		t.Fatal(err)
	}
	if profile.UserID != john.ID {
		t.Errorf("profile user %q", profile.UserID)
	}
	created := Post{Title: "four"}
	if err := document.CreateRelated(ctx, &jane, "posts", &created); err != nil {
		t.Fatal(err)
	}

	posts, err := document.Query[Post]().With("user").OrderBy("title").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range posts {
		if p.User == nil || p.User.ID != p.UserID {
			t.Errorf("post %s has user %+v", p.Title, p.User)
		}
	}

	users, err := document.Query[User]().With("posts", "profile", "posts.user").OrderBy("name").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || len(users[0].Posts) != 2 || len(users[1].Posts) != 2 {
		t.Fatalf("users %+v", users)
	}
	if users[1].Profile == nil || users[1].Profile.Bio != "hi" || users[0].Profile != nil {
		t.Errorf("profiles %+v %+v", users[0].Profile, users[1].Profile)
	}
	if users[0].Posts[0].User == nil || users[0].Posts[0].User.Name != "Jane" {
		t.Errorf("nested user %+v", users[0].Posts[0].User)
	}

	if err := document.Load(ctx, &jane, "posts"); err != nil {
		t.Fatal(err)
	}
	if len(jane.Posts) != 2 {
		t.Errorf("loaded %d posts", len(jane.Posts))
	}
	all := []User{john, jane}
	if err := document.LoadMany(ctx, all, "profile"); err != nil {
		t.Fatal(err)
	}
	if all[0].Profile == nil {
		t.Error("LoadMany didn't load the profile")
	}
	if _, err := document.Query[User]().With("nope").Get(ctx); err == nil {
		t.Error("loading an unknown relationship worked")
	}
	if err := document.CreateRelated(ctx, &john, "posts", &Profile{}); err == nil {
		t.Error("created a profile as a post")
	}
}

func TestBelongsToMany(t *testing.T) {
	ctx := mongodbtest.Context(t)
	u := User{Name: "John"}
	if err := document.Create(ctx, &u); err != nil {
		t.Fatal(err)
	}
	admin, editor, viewer := Role{Name: "admin"}, Role{Name: "editor"}, Role{Name: "viewer"}
	if err := document.CreateMany(ctx, []Role{admin, editor}); err != nil {
		t.Fatal(err)
	}
	roles, _ := document.Query[Role]().OrderBy("name").Get(ctx)
	admin, editor = roles[0], roles[1]
	if err := document.Attach(ctx, &u, "roles", admin.ID, editor.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.RoleIDs, []string{admin.ID, editor.ID}) {
		t.Errorf("role ids %v", u.RoleIDs)
	}
	if err := document.CreateRelated(ctx, &u, "roles", &viewer); err != nil {
		t.Fatal(err)
	}
	if err := document.Load(ctx, &u, "roles"); err != nil {
		t.Fatal(err)
	}
	if len(u.Roles) != 3 {
		t.Fatalf("roles %+v", u.Roles)
	}
	fresh, _ := document.Query[Role]().With("users").Find(ctx, admin.ID)
	if !slices.Equal(fresh.UserIDs, []string{u.ID}) || len(fresh.Users) != 1 || fresh.Users[0].Name != "John" {
		t.Errorf("admin %+v", fresh)
	}
	if err := document.Detach(ctx, &u, "roles", editor.ID); err != nil {
		t.Fatal(err)
	}
	if err := document.Sync(ctx, &u, "roles", admin.ID, editor.ID); err != nil {
		t.Fatal(err)
	}
	slices.Sort(u.RoleIDs)
	want := []string{admin.ID, editor.ID}
	slices.Sort(want)
	if !slices.Equal(u.RoleIDs, want) {
		t.Errorf("synced %v, want %v", u.RoleIDs, want)
	}
	if fresh, _ := document.Find[Role](ctx, viewer.ID); len(fresh.UserIDs) != 0 {
		t.Errorf("viewer still has users %v", fresh.UserIDs)
	}
	if err := document.Detach(ctx, &u, "roles"); err != nil {
		t.Fatal(err)
	}
	if len(u.RoleIDs) != 0 {
		t.Errorf("detach all left %v", u.RoleIDs)
	}
	if err := document.Attach(ctx, &u, "posts", "x"); err == nil {
		t.Error("attached through has_many")
	}
}

func TestEmbeddedDocuments(t *testing.T) {
	ctx := mongodbtest.Context(t)
	u := User{Name: "John"}
	if err := document.Create(ctx, &u); err != nil {
		t.Fatal(err)
	}
	home := Address{City: "Milwaukee"}
	if err := document.SaveEmbedded(ctx, &u, "addresses", &home); err != nil {
		t.Fatal(err)
	}
	work := Address{City: "Madison"}
	if err := document.SaveEmbedded(ctx, &u, "addresses", &work); err != nil {
		t.Fatal(err)
	}
	if len(home.ID) != 24 || home.CreatedAt.IsZero() || len(u.Addresses) != 2 {
		t.Fatalf("home %+v, addresses %+v", home, u.Addresses)
	}
	home.City = "Brookfield"
	if err := document.SaveEmbedded(ctx, &u, "addresses", &home); err != nil {
		t.Fatal(err)
	}
	fresh, _ := document.Fresh(ctx, &u)
	if len(fresh.Addresses) != 2 || fresh.Addresses[0].City != "Brookfield" || fresh.Addresses[1].City != "Madison" || fresh.Addresses[0].ID != home.ID {
		t.Fatalf("addresses %+v", fresh.Addresses)
	}
	if u.Addresses[0].City != "Brookfield" {
		t.Errorf("the parent's field wasn't updated: %+v", u.Addresses)
	}
	found, err := document.Query[User]().WhereEq("addresses.city", "Madison").First(ctx)
	if err != nil || found.ID != u.ID {
		t.Errorf("query embedded %v", err)
	}
	if err := document.DestroyEmbedded(ctx, &u, "addresses", home.ID); err != nil {
		t.Fatal(err)
	}
	fresh, _ = document.Fresh(ctx, &u)
	if len(fresh.Addresses) != 1 || len(u.Addresses) != 1 || fresh.Addresses[0].City != "Madison" {
		t.Errorf("after destroy %+v / %+v", fresh.Addresses, u.Addresses)
	}
	if err := document.DestroyEmbedded(ctx, &u, "addresses"); err != nil {
		t.Fatal(err)
	}
	if fresh, _ := document.Fresh(ctx, &u); len(fresh.Addresses) != 0 {
		t.Errorf("destroy all left %+v", fresh.Addresses)
	}

	if err := document.SaveEmbedded(ctx, &u, "address", &Address{City: "Chicago"}); err != nil {
		t.Fatal(err)
	}
	if fresh, _ := document.Fresh(ctx, &u); fresh.Address == nil || fresh.Address.City != "Chicago" {
		t.Errorf("embeds one %+v", fresh.Address)
	}
	if err := document.DestroyEmbedded(ctx, &u, "address"); err != nil {
		t.Fatal(err)
	}
	if fresh, _ := document.Fresh(ctx, &u); fresh.Address != nil || u.Address != nil {
		t.Errorf("dissociate left %+v", fresh.Address)
	}

	p := Post{Title: "Hi"}
	if err := document.Create(ctx, &p); err != nil {
		t.Fatal(err)
	}
	c := Comment{Body: "first"}
	if err := document.CreateRelated(ctx, &p, "comments", &c); err != nil {
		t.Fatal(err)
	}
	if c.ID.IsZero() || len(p.Comments) != 1 || p.Comments[0].Body != "first" {
		t.Errorf("comment %+v, %+v", c, p.Comments)
	}
	if err := document.SaveEmbedded(ctx, &p, "comments", &Address{}); err == nil {
		t.Error("embedded an address as a comment")
	}
	if err := document.SaveEmbedded(ctx, &u, "posts", &Post{}); err == nil {
		t.Error("embedded through has_many")
	}
}

func TestQueriesAndPagination(t *testing.T) {
	ctx := mongodbtest.Context(t)
	for i := range 12 {
		if err := document.Create(ctx, &User{Name: string(rune('a' + i)), Votes: i}); err != nil {
			t.Fatal(err)
		}
	}
	users := document.Query[User]()
	page, err := users.OrderBy("votes").Paginate(ctx, pagination.Page{Number: 2, Size: 5})
	if err != nil || page.Total() != 12 || len(page.Items()) != 5 || page.Items()[0].Votes != 5 {
		t.Fatalf("page %v, %v", page, err)
	}
	simple, err := users.OrderBy("votes").SimplePaginate(ctx, pagination.Page{Number: 3, Size: 5})
	if err != nil || simple.HasMorePages() || len(simple.Items()) != 2 {
		t.Errorf("simple %v, %v", simple, err)
	}
	high, err := users.Where("votes", ">=", 10).OrWhereEq("name", "a").Pluck[string](ctx, "name")
	slices.Sort(high)
	if err != nil || !slices.Equal(high, []string{"a", "k", "l"}) {
		t.Errorf("pluck %v, %v", high, err)
	}
	sum, _ := users.Sum[int](ctx, "votes")
	avg, _ := users.Avg[float64](ctx, "votes")
	least, _ := users.Min[int](ctx, "votes")
	most, _ := users.Max[int](ctx, "votes")
	if sum != 66 || avg != 5.5 || least != 0 || most != 11 {
		t.Errorf("aggregates %d %v %d %d", sum, avg, least, most)
	}
	seen := 0
	for _, err := range users.WhereGroup(func(b *document.Builder[User]) *document.Builder[User] {
		return b.WhereLt("votes", 3).OrWhereGt("votes", 9)
	}).Cursor(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		seen++
	}
	if seen != 5 {
		t.Errorf("cursor saw %d", seen)
	}
	sole, err := users.WhereEq("votes", 4).Sole(ctx)
	if err != nil || sole.Name != "e" {
		t.Errorf("sole %v, %v", sole.Name, err)
	}
	exists, _ := users.WhereEq("votes", 99).Exists(ctx)
	if exists {
		t.Error("exists")
	}
	many, err := document.FindMany[User](ctx, []string{sole.ID})
	if err != nil || len(many) != 1 {
		t.Errorf("find many %v, %v", many, err)
	}
	all, err := document.All[User](ctx)
	if err != nil || len(all) != 12 || len(document.IDs(all)) != 12 {
		t.Errorf("all %d, %v", len(all), err)
	}
	type total struct {
		Total int
	}
	agg, err := users.WhereLt("votes", 3).Aggregate().Group(bson.D{{Key: "_id", Value: nil}, {Key: "total", Value: bson.D{{Key: "$sum", Value: "$votes"}}}}).First[total](ctx)
	if err != nil || agg.Total != 3 {
		t.Errorf("aggregate %+v, %v", agg, err)
	}
}

func TestFirstOrCreateAndUpdateOrCreate(t *testing.T) {
	ctx := mongodbtest.Context(t)
	u, created, err := document.FirstOrCreate[User](ctx, mongodb.Values{"email": "a@example.com"}, mongodb.Values{"name": "A"})
	if err != nil || !created || u.Name != "A" || u.ID == "" {
		t.Fatalf("first or create %+v %v %v", u, created, err)
	}
	again, created, err := document.FirstOrCreate[User](ctx, mongodb.Values{"email": "a@example.com"}, mongodb.Values{"name": "B"})
	if err != nil || created || again.ID != u.ID || again.Name != "A" {
		t.Errorf("second %+v %v %v", again, created, err)
	}
	updated, created, err := document.UpdateOrCreate[User](ctx, mongodb.Values{"email": "a@example.com"}, mongodb.Values{"name": "C"})
	if err != nil || created || updated.Name != "C" {
		t.Errorf("update or create %+v %v %v", updated, created, err)
	}
}

func TestUUIDKeysAndCollectionNames(t *testing.T) {
	ctx := mongodbtest.Context(t)
	item := Item{Name: "mug"}
	if err := document.Create(ctx, &item); err != nil {
		t.Fatal(err)
	}
	if item.ID == (uuid.UUID{}) {
		t.Fatal("no UUID")
	}
	raw, err := mongodb.Table("inventory").First[bson.M](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bin, ok := raw["_id"].(bson.Binary); !ok || bin.Subtype != bson.TypeBinaryUUID {
		t.Errorf("the UUID is stored as %T %v", raw["_id"], raw["_id"])
	}
	found, err := document.Find[Item](ctx, item.ID)
	if err != nil || found.Name != "mug" {
		t.Errorf("find by UUID %+v, %v", found, err)
	}
}

func TestSchemaVersions(t *testing.T) {
	ctx := mongodbtest.Context(t)
	if err := mongodb.Table("versioneds").Insert(ctx, bson.M{"first": "Ada", "last": "Lovelace", "schema_version": 1}); err != nil {
		t.Fatal(err)
	}
	old, err := document.Query[Versioned]().First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if old.FullName != "Ada Lovelace" || old.SchemaVersion != 2 {
		t.Errorf("migrated %+v", old)
	}
	if err := document.Save(ctx, &old); err != nil {
		t.Fatal(err)
	}
	if v, _ := mongodb.Table("versioneds").Value[int](ctx, "schema_version"); v != 2 {
		t.Errorf("stored version %d", v)
	}
	fresh := Versioned{First: "Grace"}
	if err := document.Create(ctx, &fresh); err != nil || fresh.SchemaVersion != 2 {
		t.Errorf("new model version %d, %v", fresh.SchemaVersion, err)
	}
}

func TestModelErrors(t *testing.T) {
	ctx := mongodbtest.Context(t)
	type NoID struct{ Name string }
	if _, err := document.Query[NoID]().Get(ctx); err == nil {
		t.Error("a model without an ID worked")
	}
	if err := document.Create[User](ctx, nil); err == nil {
		t.Error("created nil")
	}
	type IntKey struct {
		ID   int
		Name string
	}
	if err := document.Create(ctx, &IntKey{}); err == nil {
		t.Error("generated an int key")
	}
	if err := document.Create(ctx, &IntKey{ID: 7, Name: "seven"}); err != nil {
		t.Errorf("an explicit int key: %v", err)
	}
	if found, err := document.Find[IntKey](ctx, 7); err != nil || found.Name != "seven" {
		t.Errorf("find int key %+v, %v", found, err)
	}
}
