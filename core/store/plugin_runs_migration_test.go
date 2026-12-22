package store_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Opening rule_runs to plugin runs keeps every rule run and its action
// results, and the results still go with their run (#1008).
func TestMigrationPluginRuns(t *testing.T) {
	all := store.Migrations
	i := slices.IndexFunc(all, func(m []string) bool { return strings.Contains(strings.Join(m, "\n"), "rule_runs_new") })
	require.Positive(t, i)
	store.Migrations = all[:i]
	defer func() { store.Migrations = all }()
	path := filepath.Join(t.TempDir(), "runs.db")
	db, err := store.Open(t.Context(), path)
	require.NoError(t, err)
	for _, q := range []string{
		"INSERT INTO accounts(id,email) VALUES (1,'me@example.com')",
		"INSERT INTO messages(id,account_id,date) VALUES (1,1,1000)",
		"INSERT INTO rules(id,position,enabled,doc,created_at,updated_at) VALUES (1,0,1,'{}',0,0)",
		`INSERT INTO rule_runs(id,rule_id,message_id,trigger,state,at,dirs,doc) VALUES (7,1,1,'receive','done',5,'{"a":1}','{"actions":[]}')`,
		`INSERT INTO rule_action_results(run_id,idx,kind,state,prior,result,at) VALUES (7,0,'junk','done','{"from":2}',NULL,5)`,
	} {
		_, err = db.Execute(t.Context(), q)
		require.NoError(t, err, q)
	}
	require.NoError(t, db.Close())

	store.Migrations = all
	db, err = store.Open(t.Context(), path)
	require.NoError(t, err)
	defer db.Close()
	rows, err := db.Query(t.Context(), "SELECT id, rule_id, plugin, message_id, trigger, state, at, dirs, doc FROM rule_runs")
	require.NoError(t, err)
	assert.Equal(t, [][]any{{int64(7), int64(1), nil, int64(1), "receive", "done", int64(5), `{"a":1}`, `{"actions":[]}`}}, rows.Values)
	rows, err = db.Query(t.Context(), "SELECT run_id, idx, kind, state, prior FROM rule_action_results")
	require.NoError(t, err)
	assert.Equal(t, [][]any{{int64(7), int64(0), "junk", "done", `{"from":2}`}}, rows.Values)

	_, err = db.Execute(t.Context(), "INSERT INTO rule_runs(plugin,message_id,trigger,state,at) VALUES ('sieve',1,'receive','done',6)")
	require.NoError(t, err, "a plugin run needs no rule")
	_, err = db.Execute(t.Context(), "INSERT INTO rule_runs(message_id,trigger,state,at) VALUES (1,'receive','done',6)")
	assert.Error(t, err, "a run is a rule's or a plugin's")
	_, err = db.Execute(t.Context(), "INSERT INTO rule_runs(rule_id,plugin,message_id,trigger,state,at) VALUES (1,'sieve',1,'receive','done',6)")
	assert.Error(t, err, "not both")

	_, err = db.Execute(t.Context(), "DELETE FROM rules WHERE id = 1")
	require.NoError(t, err)
	rows, err = db.Query(t.Context(), "SELECT count(*) FROM rule_action_results")
	require.NoError(t, err)
	assert.Equal(t, int64(0), store.Int(rows.Values[0][0]), "results still cascade with their run")
}
