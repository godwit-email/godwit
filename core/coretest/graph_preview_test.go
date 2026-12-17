package coretest_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/core/internal/testmail"
	"github.com/stretchr/testify/require"
)

func TestGraphPreviewInterruptedThenReadAndResume(t *testing.T) {
	e := coretest.New(t, coretest.WithoutAutoSync())
	oa := setupOutlookOAuth(t)
	oa.GrantScope("Mail.ReadWrite Mail.Send offline_access")
	srv := testmail.StartGraph(t)
	srv.SetTokenValidator(oa.ValidAccess)
	const email = "alice@outlook.com"
	for _, folder := range []string{"INBOX", "Sent Items", "Drafts", "Archive", "Deleted Items", "Junk Email"} {
		for i := range 3 {
			srv.Deliver(folder, coretest.Msg("bob@example.com", email, fmt.Sprintf("History %s %d", folder, i), "complete message"))
		}
	}
	flow := completeOAuth(t, e.Svc, oa, email)
	acc, err := e.Svc.AddAccount(t.Context(), graphInput(t, srv, email, flow))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var folders atomic.Int32
	srv.SetAfterFolderDelta(func(string) {
		if folders.Add(1) == 2 {
			cancel()
		}
	})
	require.ErrorIs(t, e.Svc.SyncNow(ctx, acc.ID), context.Canceled)
	srv.SetAfterFolderDelta(nil)
	list, err := e.Svc.Search(t.Context(), acc.ID, "History", 20)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(list), 3)
	first, second := list[0].ID, list[1].ID
	preview, err := e.Svc.GetMessageText(t.Context(), first)
	require.NoError(t, err)
	require.True(t, preview.Truncated)
	require.Contains(t, preview.Text, "preview only")
	// MCP can quote cached mail but cannot initiate a MIME download.
	_, err = e.Svc.NewDraft(core.WithExternalSource(t.Context(), core.AuditMCP), acc.ID, "reply", first)
	require.ErrorContains(t, err, "still syncing")
	opened, err := e.Svc.GetMessageLazyImages(t.Context(), first, false)
	require.NoError(t, err)
	require.False(t, opened.Truncated)
	require.Contains(t, opened.Text, "complete message")
	d, err := e.Svc.NewDraft(t.Context(), acc.ID, "reply", list[2].ID)
	require.NoError(t, err)
	require.Contains(t, d.HTML, "complete message")
	require.NotContains(t, d.HTML, "preview only")
	require.NoError(t, e.Svc.Send(t.Context(), d.ID))
	e.AdvanceClock(core.UndoSendWindow)
	require.NoError(t, e.Svc.SyncNow(t.Context(), acc.ID))
	require.NoError(t, e.Svc.SyncNow(t.Context(), acc.ID))
	require.Len(t, srv.Sent(), 1)
	restored, err := e.Svc.GetMessageText(t.Context(), second)
	require.NoError(t, err)
	require.False(t, restored.Truncated)
	require.Contains(t, restored.Text, "complete message")
}
