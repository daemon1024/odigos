package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"slices"
	"testing"

	migratelib "github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"

	"github.com/odigos-io/odigos/insights/internal/db/postgres/migrate"
	"github.com/odigos-io/odigos/insights/internal/db/postgres/pgtest"
)

// migrator moves the schema to any version. It reads the files Apply embeds
// from disk, since pgtest imports this package and rules out an internal test.
func migrator(t *testing.T, dsn string) *migratelib.Migrate {
	t.Helper()
	src, err := iofs.New(os.DirFS("."), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{})
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	m, err := migratelib.NewWithInstance("iofs", src, "pgx5", driver)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	// Closing the migrator closes db.
	t.Cleanup(func() { _, _ = m.Close() })
	return m
}

func wantVersion(t *testing.T, m *migratelib.Migrate, want uint) {
	t.Helper()
	v, dirty, err := m.Version()
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if v != want || dirty {
		t.Fatalf("schema at version %d (dirty %t), want %d, not dirty", v, dirty, want)
	}
}

func queryStrings(t *testing.T, conn *pgx.Conn, query string, args ...any) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	return out
}

// catalog lists the columns, indexes and constraints of the schemas the
// migrations write to, one line each.
func catalog(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	var out []string
	out = append(out, queryStrings(t, conn, `
SELECT concat_ws(' ', 'column', table_schema, table_name, ordinal_position, column_name,
                 data_type, datetime_precision, is_nullable, column_default)
FROM information_schema.columns
WHERE table_schema IN ('public', 'adk')
ORDER BY table_schema, table_name, ordinal_position`)...)
	out = append(out, queryStrings(t, conn, `
SELECT concat_ws(' ', 'index', schemaname, indexdef)
FROM pg_indexes
WHERE schemaname IN ('public', 'adk')
ORDER BY schemaname, indexname`)...)
	out = append(out, queryStrings(t, conn, `
SELECT concat_ws(' ', 'constraint', n.nspname, c.conrelid::regclass, c.conname, pg_get_constraintdef(c.oid))
FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace
WHERE n.nspname IN ('public', 'adk')
ORDER BY n.nspname, c.conrelid::regclass::text, c.conname`)...)
	return out
}

func diffLines(t *testing.T, before, after []string) {
	t.Helper()
	for _, l := range before {
		if !slices.Contains(after, l) {
			t.Errorf("gone: %s", l)
		}
	}
	for _, l := range after {
		if !slices.Contains(before, l) {
			t.Errorf("new: %s", l)
		}
	}
	if !t.Failed() && !slices.Equal(before, after) {
		t.Errorf("same lines in another order")
	}
}

func TestMigrateDownAndUp(t *testing.T) {
	dsn := pgtest.NewEmptyDatabase(t)
	conn := pgtest.Connect(t, dsn)
	m := migrator(t, dsn)
	empty := catalog(t, conn)
	if err := migrate.Apply(dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := m.Up(); !errors.Is(err, migratelib.ErrNoChange) {
		t.Fatalf("up after migrate: %v, want no change", err)
	}
	latestVersion, _, err := m.Version()
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	wantVersion(t, m, latestVersion)
	latest := catalog(t, conn)

	if err := m.Down(); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if _, _, err := m.Version(); !errors.Is(err, migratelib.ErrNilVersion) {
		t.Errorf("version after down: %v, want none", err)
	}
	diffLines(t, empty, catalog(t, conn))
	if got := queryStrings(t, conn, `SELECT nspname::text FROM pg_namespace WHERE nspname = 'adk'`); len(got) > 0 {
		t.Error("schema adk left after migrating down to 0")
	}

	if err := m.Up(); err != nil {
		t.Fatalf("up again: %v", err)
	}
	wantVersion(t, m, latestVersion)
	diffLines(t, latest, catalog(t, conn))
}

// The definitions are compared whole: the statements of the repository and
// the one-open-run-per-workload guarantee depend on the exact predicates.
func TestInterrogationIndexes(t *testing.T) {
	conn := pgtest.Connect(t, pgtest.NewDatabase(t))

	want := map[string]string{
		"interrogation_open_workload_idx": `CREATE UNIQUE INDEX interrogation_open_workload_idx ON adk.sessions USING btree (((state ->> 'workload'::text))) ` +
			`WHERE ((app_name = 'interrogation'::text) AND ((state ->> 'open'::text) = 'true'::text))`,
		"interrogation_created_idx":    `CREATE INDEX interrogation_created_idx ON adk.sessions USING btree (app_name, create_time DESC, id DESC)`,
		"events_session_timestamp_idx": `CREATE INDEX events_session_timestamp_idx ON adk.events USING btree (app_name, user_id, session_id, "timestamp")`,
		"interrogation_requested_probes_interrogation_idx": `CREATE INDEX interrogation_requested_probes_interrogation_idx ` +
			`ON public.interrogation_requested_probes USING btree (interrogation_id)`,
		"interrogation_requested_probes_workload_idx": `CREATE INDEX interrogation_requested_probes_workload_idx ` +
			`ON public.interrogation_requested_probes USING btree (namespace, workload_kind, workload_name) ` +
			`WHERE (in_rule OR being_placed OR (state = ANY (ARRAY['approved'::text, 'kept'::text])))`,
	}
	names := slices.Collect(maps.Keys(want))
	rows, err := conn.Query(context.Background(), `SELECT indexname::text, indexdef FROM pg_indexes WHERE indexname = ANY($1)`, names)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var name, def string
	if _, err := pgx.ForEachRow(rows, []any{&name, &def}, func() error {
		got[name] = def
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for n, w := range want {
		if g, ok := got[n]; !ok {
			t.Errorf("index %s missing", n)
		} else if g != w {
			t.Errorf("index %s:\n got %s\nwant %s", n, g, w)
		}
	}
}
