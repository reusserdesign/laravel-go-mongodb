package mongodb

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"go.laravel.com/console"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Migration changes a MongoDB database once, such as creating a
// collection's indexes with package schema. mongodb:migrate runs the
// pending ones in name order and records each in the migrations
// collection, as Laravel's migrator does with a MongoDB connection. Start
// each name with the time you wrote it, such as
// 2026_12_04_120000_create_users_indexes.
//
// An application with a SQL database may instead change MongoDB from its
// ordinary migrations, since their context reaches this package too.
type Migration struct {
	Name string
	Run  func(ctx context.Context) error
}

// Migrator runs migrations on a connection.
type Migrator struct {
	Connection *Connection
	Migrations []Migration
	// Collection records which migrations ran, migrations unless set.
	Collection string
}

func (m Migrator) records() *Query {
	return m.Connection.Table(cmp.Or(m.Collection, "migrations"))
}

func (m Migrator) check() error {
	seen := map[string]bool{}
	for _, migration := range m.Migrations {
		switch {
		case migration.Name == "":
			return errors.New("mongodb: a migration has no name")
		case migration.Run == nil:
			return fmt.Errorf("mongodb: the migration %s has no Run function", migration.Name)
		case seen[migration.Name]:
			return fmt.Errorf("mongodb: two migrations are named %s", migration.Name)
		}
		seen[migration.Name] = true
	}

	return nil
}

// Ran returns the names of the migrations that ran, with their batches.
func (m Migrator) Ran(ctx context.Context) (map[string]int, error) {
	type record struct {
		Migration string
		Batch     int
	}
	records, err := m.records().Get[record](ctx)
	if err != nil {
		return nil, err
	}
	ran := make(map[string]int, len(records))
	for _, r := range records {
		ran[r.Migration] = r.Batch
	}

	return ran, nil
}

// Pending returns the migrations that haven't run, in name order.
func (m Migrator) Pending(ctx context.Context) ([]Migration, error) {
	if err := m.check(); err != nil {
		return nil, err
	}
	ran, err := m.Ran(ctx)
	if err != nil {
		return nil, err
	}
	var pending []Migration
	for _, migration := range m.Migrations {
		if _, ok := ran[migration.Name]; !ok {
			pending = append(pending, migration)
		}
	}
	slices.SortFunc(pending, func(a, b Migration) int { return strings.Compare(a.Name, b.Name) })

	return pending, nil
}

// Migrate runs the pending migrations in one batch and returns their
// names. It stops at the first that fails; the ones before it stay
// recorded. Each runs with a context whose queries use the migrator's
// connection.
func (m Migrator) Migrate(ctx context.Context) ([]string, error) {
	pending, err := m.Pending(ctx)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	batch, err := m.records().Max[int](ctx, "batch")
	if err != nil {
		return nil, err
	}
	batch++
	var ran []string
	migrationCtx := WithConnection(ctx, m.Connection)
	for _, migration := range pending {
		if err := migration.Run(migrationCtx); err != nil {
			return ran, fmt.Errorf("mongodb: the migration %s failed: %w", migration.Name, err)
		}
		if err := m.records().Insert(ctx, bson.D{{Key: "migration", Value: migration.Name}, {Key: "batch", Value: int32(batch)}}); err != nil {
			return ran, err
		}
		ran = append(ran, migration.Name)
	}

	return ran, nil
}

type migrateCommand struct {
	m          *Mongo
	connection string
}

func (*migrateCommand) Name() string { return "mongodb:migrate" }

func (*migrateCommand) Description() string {
	return "Run the pending MongoDB migrations"
}

// Flags declares --database, the connection to migrate.
func (c *migrateCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.connection, "database", "", "The MongoDB connection to migrate")
}

func (m *Mongo) migrator(name string) (Migrator, error) {
	conn, err := m.Connection(name)
	if err != nil {
		return Migrator{}, err
	}
	cfg := m.Config()

	return Migrator{Connection: conn, Migrations: cfg.Migrations, Collection: cfg.MigrationsCollection}, nil
}

func (c *migrateCommand) Run(ctx context.Context, out *console.Console) error {
	migrator, err := c.m.migrator(c.connection)
	if err != nil {
		return err
	}
	ran, err := migrator.Migrate(ctx)
	for _, name := range ran {
		out.Step(name)
	}
	if err != nil {
		return err
	}
	if len(ran) == 0 {
		out.Info("Nothing to migrate.")
		return nil
	}
	out.Successf("Ran %d migration(s).", len(ran))

	return nil
}

type migrateStatusCommand struct {
	m          *Mongo
	connection string
}

func (*migrateStatusCommand) Name() string { return "mongodb:migrate:status" }

func (*migrateStatusCommand) Description() string {
	return "Show the status of each MongoDB migration"
}

// Flags declares --database, the connection to show.
func (c *migrateStatusCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.connection, "database", "", "The MongoDB connection to show")
}

func (c *migrateStatusCommand) Run(ctx context.Context, out *console.Console) error {
	migrator, err := c.m.migrator(c.connection)
	if err != nil {
		return err
	}
	if err := migrator.check(); err != nil {
		return err
	}
	ran, err := migrator.Ran(ctx)
	if err != nil {
		return err
	}
	if len(migrator.Migrations) == 0 {
		out.Info("No migrations found.")
		return nil
	}
	migrations := slices.Clone(migrator.Migrations)
	slices.SortFunc(migrations, func(a, b Migration) int { return strings.Compare(a.Name, b.Name) })
	rows := make([][]string, 0, len(migrations))
	for _, migration := range migrations {
		status := "Pending"
		if batch, ok := ran[migration.Name]; ok {
			status = fmt.Sprintf("Ran (batch %d)", batch)
		}
		rows = append(rows, []string{migration.Name, status})
	}
	out.Table([]string{"Migration", "Status"}, rows)

	return nil
}
