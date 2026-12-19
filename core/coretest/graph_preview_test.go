package coretest_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/backend/conn"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/require"
)

func TestGraphPreviewInterruptedThenReadAndResume(t *testing.T) {
	e := coretest.New(t, coretest.WithoutAutoSync())
	acc, list, srv, _ := e.AddGraphPreviews(t)
	first, second := list[0].ID, list[1].ID
	before := srv.Requests()
	preview, err := e.Svc.GetMessageText(t.Context(), first)
	require.NoError(t, err)
	require.True(t, preview.Truncated)
	require.Contains(t, preview.Text, "preview only")
	// MCP can quote cached mail but cannot initiate a MIME download.
	_, err = e.Svc.NewDraft(core.WithExternalSource(t.Context(), core.AuditMCP), acc.ID, "reply", first)
	require.ErrorContains(t, err, "still syncing")
	prefetched, err := e.Svc.OpenThread(t.Context(), list[0].ThreadID, first)
	require.NoError(t, err)
	require.True(t, prefetched.Message.BodyPending)
	require.True(t, prefetched.Message.Truncated)
	require.Contains(t, prefetched.Message.Text, "preview only")
	require.Equal(t, before, srv.Requests())
	opened, err := e.Svc.GetMessageLazyImages(t.Context(), first, false)
	require.NoError(t, err)
	require.Equal(t, before+1, srv.Requests())
	require.False(t, opened.BodyPending)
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

func TestGraphPreviewUnavailable(t *testing.T) {
	e := coretest.New(t, coretest.WithoutAutoSync())
	acc, list, srv, oa := e.AddGraphPreviews(t)
	ctx, id := t.Context(), list[0].ID
	preview := func(read func(context.Context, int64, bool) (core.Message, error)) {
		t.Helper()
		m, err := read(ctx, id, false)
		require.NoError(t, err)
		require.True(t, m.Truncated && m.BodyPending)
		require.Contains(t, m.Text, "preview only")
	}
	srv.Throttle(conn.MaxRetries+1, http.StatusTooManyRequests, "1")
	preview(e.Svc.GetMessageLazyImages)
	srv.Throttle(1, http.StatusBadGateway, "")
	preview(e.Svc.GetMessage)
	srv.Throttle(2, http.StatusNotFound, "")
	preview(e.Svc.GetMessageLazyImages)
	_, err := e.Svc.NewDraft(ctx, acc.ID, "forward", id)
	require.ErrorIs(t, err, backend.ErrNotFound)

	requests, tokens := srv.Requests(), oa.TokenRequests()
	srv.RejectAuth()
	preview(e.Svc.GetMessage)
	require.Equal(t, requests+2, srv.Requests(), "exactly one retry after 401")
	require.Equal(t, tokens+1, oa.TokenRequests())
	srv.SetTokenValidator(oa.ValidAccess)
	oa.RevokeAccess()
	oa.RespondNext(http.StatusServiceUnavailable, "unavailable")
	preview(e.Svc.GetMessageLazyImages)

	srv.Offline()
	preview(e.Svc.GetMessage)
	preview(e.Svc.GetMessageLazyImages)
	_, err = e.Svc.NewDraft(ctx, acc.ID, "reply", id)
	require.Error(t, err)
}

func TestGraphPreviewRefreshesRejectedToken(t *testing.T) {
	e := coretest.New(t, coretest.WithoutAutoSync())
	_, list, srv, oa := e.AddGraphPreviews(t)
	requests, tokens := srv.Requests(), oa.TokenRequests()
	oa.RevokeAccess()
	m, err := e.Svc.GetMessage(t.Context(), list[0].ID, false)
	require.NoError(t, err)
	require.False(t, m.BodyPending)
	require.Contains(t, m.Text, "complete message")
	require.Equal(t, requests+2, srv.Requests())
	require.Equal(t, tokens+1, oa.TokenRequests())
}

func TestGraphPreviewAccessAndFailures(t *testing.T) {
	e := coretest.New(t, coretest.WithoutAutoSync())
	acc, list, srv, oa := e.AddGraphPreviews(t)
	ctx, id := t.Context(), list[0].ID
	requests, tokens := srv.Requests(), oa.TokenRequests()
	require.NoError(t, e.Svc.SetMCPScope(ctx, core.MCPScope{Scoped: true}))
	_, err := e.Svc.GetMessageLazyImages(core.WithExternalSource(ctx, core.AuditMCP), id, false)
	require.ErrorContains(t, err, "not found")
	_, err = e.Svc.NewDraft(ctx, acc.ID+1, "forward", id)
	require.Error(t, err)
	require.Equal(t, requests, srv.Requests())

	srv.Throttle(1, http.StatusForbidden, "")
	_, err = e.Svc.GetMessage(ctx, id, false)
	require.ErrorIs(t, err, backend.ErrAuthFailed)
	require.Equal(t, tokens, oa.TokenRequests(), "403 must not refresh")
	require.Equal(t, requests+1, srv.Requests())

	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	srv.SetTokenValidator(func(token string) bool { cancel(); return oa.ValidAccess(token) })
	_, err = e.Svc.GetMessageLazyImages(cancelled, id, false)
	require.ErrorIs(t, err, context.Canceled)
	srv.SetTokenValidator(oa.ValidAccess)

	oa.RevokeAccess()
	oa.RespondNext(http.StatusBadRequest, `{"error":"access_denied"}`)
	_, err = e.Svc.GetMessage(ctx, id, false)
	require.ErrorIs(t, err, auth.ErrAccessDenied)
	oa.GrantScope("Mail.Send offline_access")
	_, err = e.Svc.GetMessage(ctx, id, false)
	require.ErrorIs(t, err, backend.ErrAuthFailed, "missing Mail.ReadWrite consent")

	db, err := store.Open(ctx, filepath.Join(e.DataDir, "godwit.db"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Execute(ctx, `CREATE TRIGGER fail_body BEFORE DELETE ON graph_pending BEGIN SELECT RAISE(ABORT, 'hydrate failed'); END`)
	require.NoError(t, err)
	oa.GrantScope("Mail.ReadWrite Mail.Send offline_access")
	_, err = e.Svc.GetMessage(ctx, id, false)
	require.ErrorContains(t, err, "hydrate failed")
}
