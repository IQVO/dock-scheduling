//go:build integration

package postgres_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// This file proves the migration runner over the EMBEDDED files: apply, be
// idempotent, carry the tables, the exclusion constraint and the indexes
// exactly as designed, and go down and up again.

var allTables = []string{
	"dock_appointments", "asn_claims", "dock_calendars", "calendar_operating_hours", "calendar_closures",
	"zones", "doors", "asns", "cutoff_schedules", "cutoffs", "processed_events", "outbox", "idempotency_keys", "carriers",
	"reschedule_plans", "reschedule_plan_rows",
}

// latestMigration is the version of the newest migration pair in migrations/.
const latestMigration = 6

func connect(t *testing.T, url string) (*pgx.Conn, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
	return conn, ctx
}

func tableExists(t *testing.T, conn *pgx.Conn, ctx context.Context, table string) bool {
	t.Helper()
	var reg *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass($1)::text`, "public."+table).Scan(&reg); err != nil {
		t.Fatalf("probe %s: %v", table, err)
	}
	return reg != nil
}

func TestMigrationsApplyAndAreIdempotent(t *testing.T) {
	url := pgtest.EmptyURL(t)
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("second run must be a no-op: %v", err)
	}
	conn, ctx := connect(t, url)
	for _, table := range allTables {
		if !tableExists(t, conn, ctx, table) {
			t.Fatalf("table %s missing after migration", table)
		}
	}
	var version int
	if err := conn.QueryRow(ctx, `SELECT version FROM schema_migrations`).Scan(&version); err != nil || version != latestMigration {
		t.Fatalf("schema_migrations version = %d %v, want %d", version, err, latestMigration)
	}
}

func TestMigrationsCarryTheDesignedBackstops(t *testing.T) {
	conn, ctx := connect(t, pgtest.URL(t)) // applied by the shared template
	var def string
	if err := conn.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'ex_dock_appointments_door_window'`).Scan(&def); err != nil {
		t.Fatalf("exclusion constraint missing: %v", err)
	}
	for _, want := range []string{"EXCLUDE USING gist", "door_code WITH =", "tstzrange(window_start, window_end, '[)'::text) WITH &&", "'BOOKED'", "'CHECKED_IN'", "NOT door_override", "provenance"} {
		if !strings.Contains(def, want) {
			t.Fatalf("door exclusion = %s, want it to contain %q", def, want)
		}
	}
	for _, c := range []struct{ index, want string }{
		{"asn_claims_pkey", "UNIQUE INDEX"},
		{"idx_outbox_attempts_next_attempt", "(attempts, next_attempt_at)"},
		{"idx_dock_appointments_booked_end", "WHERE (state = 'BOOKED'::text)"},
		{"idx_dock_appointments_asns", "USING gin (asn_numbers)"},
	} {
		var indexdef string
		if err := conn.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE indexname = $1`, c.index).Scan(&indexdef); err != nil {
			t.Fatalf("index %s missing: %v", c.index, err)
		}
		if !strings.Contains(indexdef, c.want) {
			t.Fatalf("index %s = %s, want it to contain %q", c.index, indexdef, c.want)
		}
	}
}

func TestMigrationsGoUpDownUp(t *testing.T) {
	url := pgtest.EmptyURL(t)
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatal(err)
	}
	m, err := postgres.Migrator(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Down(); err != nil {
		t.Fatalf("down: %v", err)
	}
	_, _ = m.Close()
	conn, ctx := connect(t, url)
	for _, table := range allTables {
		if tableExists(t, conn, ctx, table) {
			t.Fatalf("table %s survived the down migration", table)
		}
	}
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("up again after down: %v", err)
	}
	for _, table := range allTables {
		if !tableExists(t, conn, ctx, table) {
			t.Fatalf("table %s missing after the second up", table)
		}
	}
}

// Migration 0004 (ADR 0013) is one nullable column: it is there after the
// migration, it refuses a malformed GLN, and its down step removes exactly it,
// leaving the doors table as 0003 had it.
func TestMigration0004AddsTheDoorGLNAndGoesDownCleanly(t *testing.T) {
	url := pgtest.EmptyURL(t)
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatal(err)
	}
	conn, ctx := connect(t, url)
	hasGLN := func() bool {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'doors' AND column_name = 'gln'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if !hasGLN() {
		t.Fatal("doors.gln is missing after the migration")
	}
	if _, err := conn.Exec(ctx, `INSERT INTO doors (door_code, zone_id, dock_flow, gln) VALUES ('D1', 'z', 'Both', '12345')`); err == nil {
		t.Fatal("a GLN that is not 13 digits must be refused")
	}
	if _, err := conn.Exec(ctx, `INSERT INTO doors (door_code, zone_id, dock_flow, gln) VALUES ('D1', 'z', 'Both', '4006381333931')`); err != nil {
		t.Fatalf("a 13-digit GLN: %v", err)
	}
	m, err := postgres.Migrator(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(3); err != nil {
		t.Fatalf("down to 0003: %v", err)
	}
	_, _ = m.Close()
	if hasGLN() {
		t.Fatal("doors.gln survived its down migration")
	}
	var door string
	if err := conn.QueryRow(ctx, `SELECT door_code FROM doors`).Scan(&door); err != nil || door != "D1" {
		t.Fatalf("the down step must keep the door rows: %q %v", door, err)
	}
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("up again after the down step: %v", err)
	}
	if !hasGLN() {
		t.Fatal("doors.gln missing after the second up")
	}
}

// Migration 0005 (ADR 0016) is two new tables: the plan and its rows. The rows
// follow the plan (ON DELETE CASCADE), an unplaced row needs a reason and its
// down step removes exactly the two tables, leaving 0004 as it was.
func TestMigration0005AddsThePlanTablesAndGoesDownCleanly(t *testing.T) {
	url := pgtest.EmptyURL(t)
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatal(err)
	}
	conn, ctx := connect(t, url)
	const planID = "plan-123e4567-e89b-12d3-a456-426614174000"
	if _, err := conn.Exec(ctx, `INSERT INTO reschedule_plans (plan_id, site_id, kind, status, created_at, expires_at, version) VALUES ('plan-1', 'WH1', 'CAPACITY_DROP', 'PROPOSED', now(), now() + interval '1 hour', 1)`); err == nil {
		t.Fatal("a plan id that is not plan-<uuid> must be refused")
	}
	if _, err := conn.Exec(ctx, `INSERT INTO reschedule_plans (plan_id, site_id, kind, status, created_at, expires_at, version) VALUES ($1, 'WH1', 'CAPACITY_DROP', 'APPLIED', now(), now() + interval '1 hour', 1)`, planID); err == nil {
		t.Fatal("an APPLIED plan without an application time must be refused")
	}
	if _, err := conn.Exec(ctx, `INSERT INTO reschedule_plans (plan_id, site_id, kind, status, created_at, expires_at, version) VALUES ($1, 'WH1', 'CAPACITY_DROP', 'PROPOSED', now(), now() + interval '1 hour', 1)`, planID); err != nil {
		t.Fatalf("a proposed plan: %v", err)
	}
	row := `INSERT INTO reschedule_plan_rows (plan_id, position, appointment_id, expected_version, action, from_door, from_start, from_end, reason, status) VALUES ($1, $2, 'appt-1', 1, $3, 'D1', now(), now() + interval '1 hour', $4, $5)`
	if _, err := conn.Exec(ctx, row, planID, 1, "UNPLACED", "", "NOT_PLANNED"); err == nil {
		t.Fatal("an UNPLACED row without a reason must be refused")
	}
	if _, err := conn.Exec(ctx, row, planID, 1, "RESCHEDULE", "", "PENDING"); err == nil {
		t.Fatal("a RESCHEDULE row without a target must be refused")
	}
	if _, err := conn.Exec(ctx, row, planID, 1, "UNPLACED", "NO_SLOT_IN_HORIZON", "NOT_PLANNED"); err != nil {
		t.Fatalf("an unplaced row: %v", err)
	}
	if _, err := conn.Exec(ctx, row, planID, 2, "MARK_NO_SHOW", "", "PENDING"); err != nil {
		t.Fatalf("a mark-no-show row needs no target and no reason: %v", err)
	}
	if _, err := conn.Exec(ctx, row, planID, 3, "DELETE_IT", "", "PENDING"); err == nil {
		t.Fatal("an unknown action must be refused")
	}
	if _, err := conn.Exec(ctx, `DELETE FROM reschedule_plans WHERE plan_id = $1`, planID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM reschedule_plan_rows`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the rows must follow their plan: %d %v", rows, err)
	}
	m, err := postgres.Migrator(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(4); err != nil {
		t.Fatalf("down to 0004: %v", err)
	}
	_, _ = m.Close()
	if tableExists(t, conn, ctx, "reschedule_plans") || tableExists(t, conn, ctx, "reschedule_plan_rows") || !tableExists(t, conn, ctx, "carriers") {
		t.Fatal("the down step must remove exactly the two plan tables")
	}
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("up again after the down step: %v", err)
	}
	if !tableExists(t, conn, ctx, "reschedule_plans") {
		t.Fatal("reschedule_plans missing after the second up")
	}
}

// Migration 0006 (ADR 0016, YF-33) adds the opt-in late-arrival policy to the
// calendar: two columns defaulting to 0 (OFF), a check that holds them to the
// rule of the aggregate, and a down step that removes exactly them.
func TestMigration0006AddsThePolicyColumnsOffByDefaultAndGoesDownCleanly(t *testing.T) {
	url := pgtest.EmptyURL(t)
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatal(err)
	}
	conn, ctx := connect(t, url)
	insert := `INSERT INTO dock_calendars (site_id, max_window_minutes, slot_granularity_minutes, arrival_tolerance_minutes, no_show_grace_minutes, version) VALUES ($1, 240, 15, 15, 60, 1)`
	if _, err := conn.Exec(ctx, insert, "WH1"); err != nil {
		t.Fatalf("a calendar written by the 0005 binary: %v", err)
	}
	var grace, after int
	if err := conn.QueryRow(ctx, `SELECT late_arrival_grace_minutes, no_show_after_minutes FROM dock_calendars WHERE site_id = 'WH1'`).Scan(&grace, &after); err != nil || grace != 0 || after != 0 {
		t.Fatalf("the policy must default to OFF: %d %d %v", grace, after, err)
	}
	update := `UPDATE dock_calendars SET late_arrival_grace_minutes = $1, no_show_after_minutes = $2 WHERE site_id = 'WH1'`
	for _, bad := range [][2]int{{-1, 0}, {1441, 0}, {30, 1441}, {0, 45}, {30, 20}} {
		if _, err := conn.Exec(ctx, update, bad[0], bad[1]); err == nil {
			t.Errorf("policy %v must be refused", bad)
		}
	}
	for _, good := range [][2]int{{30, 0}, {30, 30}, {30, 90}, {1440, 1440}, {0, 0}} {
		if _, err := conn.Exec(ctx, update, good[0], good[1]); err != nil {
			t.Errorf("policy %v: %v", good, err)
		}
	}
	m, err := postgres.Migrator(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(5); err != nil {
		t.Fatalf("down to 0005: %v", err)
	}
	_, _ = m.Close()
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'dock_calendars' AND column_name IN ('late_arrival_grace_minutes', 'no_show_after_minutes')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the down step must remove both columns: %d %v", n, err)
	}
	if !tableExists(t, conn, ctx, "reschedule_plans") {
		t.Fatal("the down step must leave 0005 alone")
	}
	if err := postgres.RunMigrations(url); err != nil {
		t.Fatalf("up again after the down step: %v", err)
	}
}
