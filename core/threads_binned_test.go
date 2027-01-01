package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The unified Junk and Trash hold what every account's Junk or Trash row
// does: the folder the user gave the role before the one detected with it,
// one per account, without mail being purged, and to the mcp role only what
// its scope gives.
func TestUnifiedJunkAndTrash(t *testing.T) {
	s := newMailContextService(t)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := s.db.Execute(t.Context(), q, args...)
		require.NoError(t, err, q)
	}
	exec(`INSERT INTO accounts(id, email) VALUES (2, 'b@x'), (3, 'c@x')`)
	exec(`INSERT INTO folders(id, account_id, name, role, role_override) VALUES
		(11, 1, 'Junk', 'junk', ''), (12, 1, 'Trash', 'trash', ''),
		(20, 2, 'INBOX', 'inbox', ''), (21, 2, 'Spam', 'junk', ''), (22, 2, 'Bulk', '', 'junk'),
		(23, 2, 'Trash', 'trash', ''), (24, 2, 'Deleted Items', 'trash', ''),
		(31, 3, 'Junk', 'junk', 'none'), (32, 3, 'Trash', 'trash', '')`)
	for id, m := range map[int]struct{ acc, folder int }{
		1: {1, 1}, 2: {1, 11}, 3: {1, 12},
		4: {2, 20}, 5: {2, 21}, 6: {2, 22}, 7: {2, 23}, 8: {2, 24},
		9: {3, 31}, 10: {3, 32}, 11: {1, 11}, 12: {2, 23},
	} {
		exec(`INSERT INTO threads(id, account_id, last_date) VALUES (?, ?, ?)`, id, m.acc, id*10)
		exec(`INSERT INTO messages(id, account_id, thread_id, message_id, flags, date) VALUES (?, ?, ?, ?, '', ?)`, id, m.acc, id, id, id*10)
		exec(`INSERT INTO message_locations(message_id, folder_id, shown, entered_at, date) VALUES (?, ?, 1, 0, ?)`, id, m.folder, id*10)
	}
	exec(`INSERT INTO ops(account_id, message_id, kind, state) VALUES (1, 11, 'purge', 'pending'), (2, 12, 'purge', 'pending')`)

	mcp := WithExternalSource(t.Context(), AuditMCP)
	list := func(external bool, role string) []int64 {
		t.Helper()
		ctx := t.Context()
		if external {
			ctx = mcp
		}
		threads, err := s.ListThreads(ctx, View{Unified: role}, "", 50)
		require.NoError(t, err)
		messages, err := s.ListMessages(ctx, View{Unified: role}, "", 50)
		require.NoError(t, err)
		var ids, mids []int64
		for _, it := range threads.Items {
			ids = append(ids, it.ID)
		}
		for _, m := range messages.Items {
			mids = append(mids, m.ID)
		}
		assert.Equal(t, ids, mids, "%s lists the same mail either way", role)
		return ids
	}
	assert.Equal(t, []int64{6, 2}, list(false, "junk"), "Bulk, which the user chose, not Spam; the third account has none")
	assert.Equal(t, []int64{10, 7, 3}, list(false, "trash"), "one Trash per account")

	for _, role := range []string{"junk", "trash"} { // the counts its rows show
		total := 0
		for _, acc := range []int64{1, 2, 3} {
			fs, err := s.ListFolders(t.Context(), acc)
			require.NoError(t, err)
			for _, f := range fs {
				if f.Role == role {
					total += f.Total
				}
			}
		}
		assert.Len(t, list(false, role), total, role)
	}

	require.NoError(t, s.SetMCPScope(t.Context(), MCPScope{Scoped: true, Accounts: []MCPScopeAccount{{AccountID: 1, Whole: true}, {AccountID: 2, FolderIDs: []int64{20}}}}))
	assert.Equal(t, []int64{2}, list(true, "junk"), "Bulk is outside the scope")
	assert.Equal(t, []int64{3}, list(true, "trash"))
	assert.Equal(t, []int64{6, 2}, list(false, "junk"), "the user's own view has no scope")

	exec(`UPDATE folders SET role_override = 'none' WHERE role = 'junk' OR role_override = 'junk'`)
	assert.Empty(t, list(false, "junk"), "no account has a Junk")

	_, err := s.ListThreads(t.Context(), View{Unified: "junk", FolderID: 11}, "", 50)
	assert.Error(t, err, "a view is one of them")
}
