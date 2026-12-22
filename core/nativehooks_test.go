package core

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godwit-email/godwit/core/plugins"
	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nativeReceived is one message.received call as the fake library recorded it.
type nativeReceived struct {
	Message struct {
		ID          int64    `json:"id"`
		AccountID   int64    `json:"accountId"`
		Subject     string   `json:"subject"`
		From        string   `json:"from"`
		Deleted     bool     `json:"deleted"`
		FolderRoles []string `json:"folderRoles"`
	} `json:"message"`
	Key     string `json:"idempotencyKey"`
	Source  string `json:"source"`
	RawPath string `json:"rawPath"`
	Raw     string `json:"raw"`
	Mode    string `json:"mode"`
}

// startNativeHookPlugin installs, grants and enables a native plugin
// handling message.received (plugins.FakeNativeOpener), its calls recorded
// at the returned path + ".message.received". extra is merged into the fake
// library; describe, if set, replaces its describe.
func startNativeHookPlugin(t *testing.T, s *Service, name string, extra, describe map[string]any) string {
	t.Helper()
	return startNativeEventPlugin(t, s, name, []string{"message.received"}, extra, describe)
}

// startNativeEventPlugin is startNativeHookPlugin for the events given.
func startNativeEventPlugin(t *testing.T, s *Service, name string, evs []string, extra, describe map[string]any) string {
	t.Helper()
	s.SetNativeHostForTest("GODWIT_CORETEST_NATIVE=1")
	record := filepath.Join(t.TempDir(), "record")
	dir := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	evJSON, err := json.Marshal(evs)
	require.NoError(t, err)
	m := fmt.Sprintf(`{"name":%q,"version":"1.0.0","description":"x","native":{"abi":1},"events":%s}`, name, evJSON)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(m), 0o600))
	if describe == nil {
		describe = map[string]any{"name": name, "version": "1.0.0", "abi": 1, "events": evs}
	}
	lib := map[string]any{"describe": describe, "record": record}
	for k, v := range extra {
		lib[k] = v
	}
	b, err := json.Marshal(lib)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, plugins.LibraryName()), b, 0o600))
	_, err = s.InstallPlugin(t.Context(), dir)
	require.NoError(t, err)
	require.NoError(t, s.GrantPermission(t.Context(), name))
	require.NoError(t, s.SetPluginEnabled(t.Context(), name, true))
	return record
}

func nativeCalls(t *testing.T, record string) []nativeReceived {
	t.Helper()
	return nativeCallsOf(t, record, "message.received")
}

// nativeCallsOf is the recorded calls of method.
func nativeCallsOf(t *testing.T, record, method string) []nativeReceived {
	t.Helper()
	f, err := os.Open(record + "." + method)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	defer f.Close()
	var out []nativeReceived
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r nativeReceived
		require.NoError(t, json.Unmarshal(sc.Bytes(), &r))
		out = append(out, r)
	}
	return out
}

func waitNativeCalls(t *testing.T, record string, n int) []nativeReceived {
	t.Helper()
	require.Eventually(t, func() bool { return len(nativeCalls(t, record)) >= n }, 10*time.Second, 10*time.Millisecond)
	return nativeCalls(t, record)
}

func pluginState(t *testing.T, s *Service, name string) (enabled bool, failures int64) {
	t.Helper()
	rows, err := s.db.Query(bg, "SELECT enabled, failures FROM plugins WHERE name = ?", name)
	require.NoError(t, err)
	require.Len(t, rows.Values, 1)
	return store.Int(rows.Values[0][0]) != 0, store.Int(rows.Values[0][1])
}

func TestNativeHookReceivesRawMessage(t *testing.T) {
	e := newSyncedEnv(t)
	record := startNativeHookPlugin(t, e.s, "sieve", nil, nil)
	e.newMail(t, "new@x", "cheap pills")
	e.sync(t)

	got := waitNativeCalls(t, record, 1)
	require.Len(t, got, 1)
	seq := store.Int(e.rows(t, "SELECT seq FROM events_log")[0][0])
	c := got[0]
	assert.Equal(t, e.idOf(t, "new@x"), c.Message.ID)
	assert.Equal(t, e.acc.ID, c.Message.AccountID)
	assert.Equal(t, "cheap pills", c.Message.Subject)
	assert.Equal(t, []string{"inbox"}, c.Message.FolderRoles)
	assert.Equal(t, fmt.Sprintf("sieve:%d", seq), c.Key)
	assert.Contains(t, c.Raw, "Message-ID: <new@x>", "the full original, headers included")
	assert.Contains(t, c.Raw, "Subject: cheap pills")
	assert.Equal(t, "-r--------", c.Mode, "read-only, the user's alone")
	assert.True(t, strings.HasPrefix(c.RawPath, e.s.nativeRawDir("sieve")+string(filepath.Separator)))
	require.Eventually(t, func() bool { return cursor(t, e.s, "sieve") == seq }, 5*time.Second, 10*time.Millisecond)
	assert.NoFileExists(t, c.RawPath, "removed once the call is done")
	assert.True(t, holdsMail(t, e.s, "sieve"))
}

func TestNativeHookDeliversMailMissedWhileOff(t *testing.T) {
	e := newSyncedEnv(t)
	record := startNativeHookPlugin(t, e.s, "sieve", nil, nil)
	require.NoError(t, e.s.SetPluginEnabled(bg, "sieve", false))
	e.newMail(t, "while-off@x", "while off")
	e.sync(t)
	time.Sleep(200 * time.Millisecond)
	assert.Empty(t, nativeCalls(t, record))

	require.NoError(t, e.s.SetPluginEnabled(bg, "sieve", true))
	got := waitNativeCalls(t, record, 1)
	assert.Equal(t, e.idOf(t, "while-off@x"), got[0].Message.ID)
}

func TestNativeHookErrorEnvelopes(t *testing.T) {
	t.Run("retryable: tried again, not counted", func(t *testing.T) {
		e := newSyncedEnv(t)
		record := startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedError": "rate_limited", "receivedRetryable": true}, nil)
		before := cursor(t, e.s, "sieve")
		e.newMail(t, "new@x", "s")
		e.sync(t)
		waitNativeCalls(t, record, 2) // the first try and one after a 2 s backoff
		enabled, failures := pluginState(t, e.s, "sieve")
		assert.True(t, enabled)
		assert.Zero(t, failures)
		assert.Equal(t, before, cursor(t, e.s, "sieve"), "not delivered yet")
	})
	t.Run("not retryable: answered, skipped", func(t *testing.T) {
		e := newSyncedEnv(t)
		record := startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedError": "invalid_request"}, nil)
		e.newMail(t, "new@x", "s")
		e.sync(t)
		waitNativeCalls(t, record, 1)
		seq := store.Int(e.rows(t, "SELECT seq FROM events_log")[0][0])
		require.Eventually(t, func() bool { return cursor(t, e.s, "sieve") == seq }, 5*time.Second, 10*time.Millisecond)
		_, failures := pluginState(t, e.s, "sieve")
		assert.Zero(t, failures)
	})
}

func TestNativeHookDescribeMustNameEvents(t *testing.T) {
	e := newSyncedEnv(t)
	s := e.s
	s.SetNativeHostForTest("GODWIT_CORETEST_NATIVE=1")
	dir := filepath.Join(t.TempDir(), "sieve")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.json"),
		[]byte(`{"name":"sieve","version":"1.0.0","description":"x","native":{"abi":1},"events":["message.received"]}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, plugins.LibraryName()),
		[]byte(`{"describe":{"name":"sieve","version":"1.0.0","abi":1}}`), 0o600))
	_, err := s.InstallPlugin(bg, dir)
	require.NoError(t, err)
	require.NoError(t, s.GrantPermission(bg, "sieve"))
	err = s.SetPluginEnabled(bg, "sieve", true)
	require.Error(t, err, "a library that does not echo its events does not start")
	assert.Contains(t, err.Error(), `events [], not ["message.received"]`, "the error names what differs")
}

func holdsMail(t *testing.T, s *Service, name string) bool {
	t.Helper()
	rows, err := s.db.Query(bg, "SELECT holds_mail FROM plugins WHERE name = ?", name)
	require.NoError(t, err)
	require.Len(t, rows.Values, 1)
	return store.Int(rows.Values[0][0]) != 0
}

// A verdict's actions are applied as a run of the plugin's, which
// UndoRuleRun undoes.
func TestNativeVerdictJunkAndUndo(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	record := startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedResult": json.RawMessage(`{"actions":[{"kind":"junk"},{"kind":"read"}]}`)}, nil)
	e.newMail(t, "spam@x", "cheap pills")
	e.sync(t)
	waitNativeCalls(t, record, 1)
	require.Eventually(t, func() bool {
		return e.count(t, "SELECT count(*) FROM rule_runs WHERE plugin = 'sieve' AND state = 'done'") == 1
	}, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "spam@x"))

	assert.Equal(t, [][]any{{e.idOf(t, "spam@x"), "junk", RuleActionDone}, {e.idOf(t, "spam@x"), "read", RuleActionDone}},
		e.rows(t, "SELECT r.message_id, a.kind, a.state FROM rule_runs r JOIN rule_action_results a ON a.run_id = r.id WHERE r.plugin = 'sieve' ORDER BY a.idx"))
	runID := int64(e.count(t, "SELECT id FROM rule_runs WHERE plugin = 'sieve'"))
	counts, err := e.s.RuleHitCounts(bg)
	require.NoError(t, err)
	assert.Empty(t, counts, "a plugin's run is no rule's hit")

	assert.Empty(t, junkEventRows(t, e), "the verdict's own move is no correction")

	kept, err := e.s.UndoRuleRun(WithUISession(bg, e.s), runID)
	require.NoError(t, err)
	assert.Zero(t, kept)
	assert.Equal(t, e.folderID(t, "INBOX"), e.folderOf(t, "spam@x"))
	assert.Equal(t, [][]any{{RuleRunUndone}}, e.rows(t, "SELECT state FROM rule_runs WHERE plugin = 'sieve'"))
	assert.Equal(t, [][]any{{"message.unjunked", e.idOf(t, "spam@x"), MoveByUser}}, junkEventRows(t, e),
		"taking it back out of Junk is the user's correction")
}

// Delivered again (a crash before the cursor moved), the event finds the
// plugin's run and does its actions no second time.
func TestNativeVerdictOnceAcrossRedelivery(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	var crashed atomic.Bool
	setPluginHook(t, func(stage, name string) error {
		if stage == "hook.advance" && crashed.CompareAndSwap(false, true) {
			return fmt.Errorf("crash")
		}
		return nil
	})
	record := startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedResult": json.RawMessage(`{"actions":[{"kind":"junk"}]}`)}, nil)
	e.newMail(t, "spam@x", "s")
	e.sync(t)
	waitNativeCalls(t, record, 1)
	require.Eventually(t, func() bool { return e.count(t, "SELECT count(*) FROM rule_runs WHERE state = 'done'") == 1 }, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, e.s.SetPluginEnabled(bg, "sieve", false))
	require.NoError(t, e.s.SetPluginEnabled(bg, "sieve", true))
	waitNativeCalls(t, record, 2)
	seq := store.Int(e.rows(t, "SELECT seq FROM events_log")[0][0])
	require.Eventually(t, func() bool { return cursor(t, e.s, "sieve") == seq }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, e.count(t, "SELECT count(*) FROM rule_runs"))
	assert.Equal(t, 1, e.count(t, "SELECT count(*) FROM rule_action_results"))
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "spam@x"))
}

// A verdict outside the local actions is a broken answer: nothing is done,
// and it counts as the plugin's failure.
func TestNativeVerdictRejected(t *testing.T) {
	for name, result := range map[string]string{
		"forward":       `{"actions":[{"kind":"forward","to":"x@example.com"}]}`,
		"unknown kind":  `{"actions":[{"kind":"block"}]}`,
		"label no slug": `{"actions":[{"kind":"label"}]}`,
		"junk labeled":  `{"actions":[{"kind":"junk","label":"x"}]}`,
		"not an object": `["junk"]`,
		"unknown field": `{"verdict":"spam"}`,
		"too many":      `{"actions":[` + strings.Repeat(`{"kind":"read"},`, maxVerdictActions) + `{"kind":"read"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseVerdict(json.RawMessage(result))
			assert.ErrorIs(t, err, plugins.ErrNativeABI)
		})
	}
	for _, ok := range []string{``, `null`, `{}`, `{"actions":[]}`, `{"actions":[{"kind":"label","label":"spam"},{"kind":"trash"}]}`} {
		_, err := parseVerdict(json.RawMessage(ok))
		assert.NoError(t, err, ok)
	}

	e := newSyncedEnv(t)
	record := startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedResult": json.RawMessage(`{"actions":[{"kind":"forward"}]}`)}, nil)
	e.newMail(t, "spam@x", "s")
	e.sync(t)
	waitNativeCalls(t, record, 1)
	require.Eventually(t, func() bool { _, f := pluginState(t, e.s, "sieve"); return f >= 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Zero(t, e.count(t, "SELECT count(*) FROM rule_runs"))
	assert.Equal(t, e.folderID(t, "INBOX"), e.folderOf(t, "spam@x"))
}

// message.junked takes no verdict: actions in its answer are a failure, and
// nothing is applied.
func TestNativeJunkedNoActions(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	record := startNativeEventPlugin(t, e.s, "sieve", []string{"message.junked"},
		map[string]any{"eventResult": json.RawMessage(`{"actions":[{"kind":"trash"}]}`)}, nil)
	require.NoError(t, e.s.MoveToRole(WithUISession(bg, e.s), []int64{e.idOf(t, "old@x")}, "junk"))
	require.Eventually(t, func() bool { return len(nativeCallsOf(t, record, "message.junked")) >= 1 }, 10*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { _, f := pluginState(t, e.s, "sieve"); return f >= 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Zero(t, e.count(t, "SELECT count(*) FROM rule_runs"))
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "old@x"))
	assert.Empty(t, nativeCalls(t, record), "message.received is not declared")
}

// junkEventRows are the junk events logged, as type, message and source.
func junkEventRows(t *testing.T, e *syncEnv) [][]any {
	t.Helper()
	return e.rows(t, "SELECT type, message_id, source FROM events_log WHERE type IN ('message.junked', 'message.unjunked') ORDER BY seq")
}

// A move into Junk and out of it, made in the interface, is logged with the
// move; out of Junk to Trash is not a correction and logs nothing.
func TestJunkEventsFromTheInterface(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	ui := WithUISession(bg, e.s)
	id := e.idOf(t, "old@x")
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "junk"))
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "old@x"))
	require.NoError(t, e.s.MoveFrom(ui, []int64{id}, e.folderID(t, "Junk"), e.folderID(t, "INBOX")))
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "junk"))
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "junk")) // already there: no second event
	require.NoError(t, e.s.Delete(ui, []int64{id}))
	assert.Equal(t, [][]any{
		{"message.junked", id, MoveByUser},
		{"message.unjunked", id, MoveByUser},
		{"message.junked", id, MoveByUser},
	}, junkEventRows(t, e))
}

// Each event says who moved: a Wit batch, a Local API program, Godwit itself.
func TestJunkEventsSource(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	id := e.idOf(t, "old@x")
	require.NoError(t, e.s.batchApply(WithUISession(bg, e.s), "mark_as_spam", []int64{id}))
	require.NoError(t, e.s.MoveFrom(WithExternalSource(bg, AuditLocalAPI), []int64{id}, 0, e.folderID(t, "INBOX")))
	require.NoError(t, e.s.MoveToRole(bg, []int64{id}, "junk"))
	assert.Equal(t, [][]any{
		{"message.junked", id, MoveByWit},
		{"message.unjunked", id, AuditLocalAPI},
		{"message.junked", id, nil},
	}, junkEventRows(t, e))
}

// A plugin's junk verdict moves the message without a junk event: a filter
// never learns from its own verdicts.
func TestJunkEventsNotFromVerdicts(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	startNativeHookPlugin(t, e.s, "sieve", map[string]any{"receivedResult": json.RawMessage(`{"actions":[{"kind":"junk"}]}`)}, nil)
	e.newMail(t, "spam@x", "s")
	e.sync(t)
	require.Eventually(t, func() bool { return e.count(t, "SELECT count(*) FROM rule_runs WHERE state = 'done'") == 1 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "spam@x"))
	assert.Empty(t, junkEventRows(t, e))
}

// A plugin that declares message.junked gets the user's move with who made
// it and the original.
func TestNativeJunkedDelivered(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	record := startNativeEventPlugin(t, e.s, "sieve", []string{"message.junked", "message.unjunked"}, nil, nil)
	id := e.idOf(t, "old@x")
	ui := WithUISession(bg, e.s)
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "junk"))
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "inbox"))
	require.Eventually(t, func() bool { return len(nativeCallsOf(t, record, "message.unjunked")) == 1 }, 10*time.Second, 10*time.Millisecond)
	j := nativeCallsOf(t, record, "message.junked")
	require.Len(t, j, 1)
	assert.Equal(t, id, j[0].Message.ID)
	assert.Equal(t, "manual", j[0].Source)
	assert.Equal(t, []string{"junk"}, j[0].Message.FolderRoles, "where it is when delivered")
	assert.Contains(t, j[0].Raw, "Message-ID: <old@x>")
	u := nativeCallsOf(t, record, "message.unjunked")[0]
	assert.Equal(t, "manual", u.Source)
}

// Archiving out of Junk is a correction (unjunked); the list's undo puts the
// message back in Junk and takes it back (junked).
func TestJunkEventsArchiveUndo(t *testing.T) {
	e := newSyncedEnv(t)
	require.NoError(t, e.im.User.Create("Junk", nil))
	e.sync(t)
	ui := WithUISession(bg, e.s)
	id := e.idOf(t, "old@x")
	require.NoError(t, e.s.MoveToRole(ui, []int64{id}, "junk"))
	undo, err := e.s.ArchiveMessages(ui, []int64{id}, 0)
	require.NoError(t, err)
	assert.Equal(t, e.folderID(t, "Archive"), e.folderOf(t, "old@x"))
	require.NoError(t, e.s.UndoArchiveThreads(ui, undo))
	assert.Equal(t, e.folderID(t, "Junk"), e.folderOf(t, "old@x"))
	assert.Equal(t, [][]any{
		{"message.junked", id, MoveByUser},
		{"message.unjunked", id, MoveByUser},
		{"message.junked", id, MoveByUser},
	}, junkEventRows(t, e))
}
