package store_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/require"
)

// A database an earlier, unreleased Google Calendar build wrote its own
// calendar tables into, without a migration of its own, still takes the
// CalDAV calendars' migration: the old tables, a cache of Google's REST API,
// give way to the new ones (ADR 0059).
func TestMigrationCalendarsOverLegacyTables(t *testing.T) {
	all := store.Migrations
	i := slices.IndexFunc(all, func(m []string) bool { return strings.Contains(strings.Join(m, "\n"), "CREATE TABLE calendar_sources") })
	require.Positive(t, i)
	store.Migrations = all[:i]
	defer func() { store.Migrations = all }()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := store.Open(t.Context(), path)
	require.NoError(t, err)
	for _, q := range []string{
		`CREATE TABLE calendar_signins (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE calendars (id INTEGER PRIMARY KEY AUTOINCREMENT,
			signin_id INTEGER NOT NULL REFERENCES calendar_signins(id) ON DELETE CASCADE, google_id TEXT NOT NULL)`,
		`CREATE TABLE calendar_events (id INTEGER PRIMARY KEY AUTOINCREMENT,
			calendar_id INTEGER NOT NULL REFERENCES calendars(id) ON DELETE CASCADE, google_id TEXT NOT NULL,
			start_at INTEGER NOT NULL, end_at INTEGER NOT NULL)`,
		`CREATE INDEX calendar_events_start ON calendar_events(start_at, calendar_id)`,
		`CREATE TABLE calendar_reminder_fires (event_id INTEGER, at INTEGER)`,
		`INSERT INTO calendar_signins(id, name) VALUES (1, 'me@example.com')`,
		`INSERT INTO calendars(id, signin_id, google_id) VALUES (1, 1, 'primary')`,
		`INSERT INTO calendar_events(calendar_id, google_id, start_at, end_at) VALUES (1, 'e1', 1, 2)`,
	} {
		_, err = db.Execute(t.Context(), q)
		require.NoError(t, err, q)
	}
	require.NoError(t, db.Close())

	store.Migrations = all
	db, err = store.Open(t.Context(), path)
	require.NoError(t, err)
	defer db.Close()
	for _, gone := range []string{"calendar_signins", "calendar_reminder_fires"} {
		rows, err := db.Query(t.Context(), "SELECT count(*) FROM sqlite_master WHERE name = ?", gone)
		require.NoError(t, err)
		require.Zero(t, store.Int(rows.Values[0][0]), gone)
	}
	rows, err := db.Query(t.Context(), "SELECT count(*) FROM calendars")
	require.NoError(t, err)
	require.Zero(t, store.Int(rows.Values[0][0]), "the new calendars table starts empty")
	_, err = db.Query(t.Context(), "SELECT source_id FROM calendars")
	require.NoError(t, err, "calendars is the CalDAV one")
}
