package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The scope is stored as given, Settings.MCPScoped follows it, and SetSettings
// with a stale snapshot cannot lift it.
func TestMCPScopeStored(t *testing.T) {
	e := newSyncEnv(t)
	e.sync(t)
	b := e.second(t)
	require.NoError(t, b.s.SyncNow(bg, b.acc.ID))

	sc, err := e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, MCPScope{}, sc, "unscoped by default")

	stale, err := e.s.GetSettings(bg)
	require.NoError(t, err)
	assert.False(t, stale.MCPScoped)

	l, err := e.s.CreateLabel(bg, LabelInput{Name: "Project", Color: "gray", Icon: "folder-3"})
	require.NoError(t, err)
	inbox, archive := b.folderID(t, "INBOX"), b.folderID(t, "Archive")
	want := MCPScope{Scoped: true, Accounts: []MCPScopeAccount{
		{AccountID: e.acc.ID, Whole: true},
		{AccountID: b.acc.ID, FolderIDs: []int64{inbox, archive}, LabelIDs: []int64{l.ID}},
	}}
	require.NoError(t, e.s.SetMCPScope(bg, want))
	got, err := e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	st, err := e.s.GetSettings(bg)
	require.NoError(t, err)
	assert.True(t, st.MCPScoped)
	_, err = e.s.SetSettings(bg, stale)
	require.NoError(t, err)
	st, err = e.s.GetSettings(bg)
	require.NoError(t, err)
	assert.True(t, st.MCPScoped, "only SetMCPScope changes it")

	require.NoError(t, e.s.SetMCPScope(bg, MCPScope{}))
	got, err = e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, MCPScope{}, got)
}

// An account row names the whole account or its folders and labels, never
// both, and a folder must be the account's own.
func TestMCPScopeRejectsMismatch(t *testing.T) {
	e := newSyncEnv(t)
	e.sync(t)
	b := e.second(t)
	require.NoError(t, b.s.SyncNow(bg, b.acc.ID))
	for name, sc := range map[string]MCPScope{
		"another account's folder": {Scoped: true, Accounts: []MCPScopeAccount{{AccountID: e.acc.ID, FolderIDs: []int64{b.folderID(t, "INBOX")}}}},
		"whole and folders":        {Scoped: true, Accounts: []MCPScopeAccount{{AccountID: e.acc.ID, Whole: true, FolderIDs: []int64{e.folderID(t, "INBOX")}}}},
		"no such account":          {Scoped: true, Accounts: []MCPScopeAccount{{AccountID: 999, Whole: true}}},
		"no such label":            {Scoped: true, Accounts: []MCPScopeAccount{{AccountID: e.acc.ID, LabelIDs: []int64{999}}}},
	} {
		assert.Error(t, e.s.SetMCPScope(bg, sc), name)
	}
	got, err := e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, MCPScope{}, got, "nothing written")
}

// The scope only narrows as data changes (ADR 0045): an account added later
// stays out, and a deleted account, folder or label leaves the scope, which
// stays limited when it empties.
func TestMCPScopeNarrowsOnDelete(t *testing.T) {
	e := newSyncEnv(t)
	e.sync(t)
	l, err := e.s.CreateLabel(bg, LabelInput{Name: "Project", Color: "gray", Icon: "folder-3"})
	require.NoError(t, err)
	inbox := e.folderID(t, "INBOX")
	require.NoError(t, e.s.SetMCPScope(bg, MCPScope{Scoped: true, Accounts: []MCPScopeAccount{
		{AccountID: e.acc.ID, FolderIDs: []int64{inbox, e.folderID(t, "Archive")}, LabelIDs: []int64{l.ID}},
	}}))

	b := e.second(t)
	require.NoError(t, e.im.User.Delete("Archive"))
	e.sync(t)
	require.NoError(t, e.s.DeleteLabel(bg, l.ID))
	got, err := e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, MCPScope{Scoped: true, Accounts: []MCPScopeAccount{{AccountID: e.acc.ID, FolderIDs: []int64{inbox}}}}, got)

	require.NoError(t, e.s.RemoveAccount(bg, e.acc.ID))
	got, err = e.s.MCPScope(bg)
	require.NoError(t, err)
	assert.Equal(t, MCPScope{Scoped: true}, got, "nothing, not everything; %d stays out", b.acc.ID)
}
