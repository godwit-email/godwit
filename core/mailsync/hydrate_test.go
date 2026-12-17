package mailsync_test

import (
	"testing"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/core/mailsync"
	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func previewEnv(t *testing.T) (*env, int64) {
	e := newEnv(t)
	e.fake.OnSync = func(req backend.SyncRequest, commit func(backend.Page) error) (bool, error) {
		assert.False(t, req.PreviewFirst, "direct Sync has no hydration worker")
		return false, commit(backend.Page{Changes: []backend.Change{
			backend.FolderUpdated{Folder: backend.Folder{Ref: "in", Name: "INBOX", Role: "inbox"}},
			backend.MessageAppeared{Location: backend.Location{Folder: "in", Ref: "ref", ServerID: "server"}, Backfill: true,
				Content: &backend.Content{Date: time.Unix(100, 0), Preview: &backend.Preview{
					MessageID: "msg@x", Subject: "Preview", From: "alice@x", To: []string{"me@x"},
					InReplyTo: "parent@x", References: []string{"parent@x"}, Snippet: "summaryonly", HasAttachments: true,
				}}},
		}})
	}
	e.sync()
	return e, e.id("msg@x")
}

func TestGraphPreviewHydrate(t *testing.T) {
	e, id := previewEnv(t)
	assert.Empty(t, received(e.events()))
	assert.Empty(t, e.rows("SELECT * FROM message_imports"))
	assert.Empty(t, e.rows("SELECT * FROM events_log WHERE type = 'message.received'"))
	assert.Empty(t, e.rows("SELECT * FROM attachments"))
	assert.Equal(t, [][]any{{id, "Preview", "alice@x", `["me@x"]`, "parent@x", "summaryonly", int64(100), int64(1), int64(1)}},
		e.rows(`SELECT m.id, subject, from_addr, to_addrs, refs, snippet, date, body_truncated, has_attachments
			FROM messages m JOIN graph_pending g ON m.id = g.message_id WHERE labeled_at > 0 AND security_scanned_at IS NULL`))
	assert.Equal(t, [][]any{{id}}, e.rows("SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'summaryonly'"))
	e.queueFlags("msg@x", `\Seen`, `\Seen`)
	content := &backend.Content{Date: time.Unix(200, 0), Size: 400,
		Header: []byte("Authentication-Results: receiver-service.test; dkim=pass header.d=company.example\r\nReceived: from sender.invalid by mx.receiver-service.test; Thu, 29 Oct 2026 00:00:00 +0000\r\n" +
			"Message-ID: <msg@x>\r\nFrom: a@company.example\r\nSubject: Complete\r\nReferences: <parent@x> <other@x>\r\n\r\n"),
		Structure: &backend.Part{ContentType: "multipart/mixed", Children: []backend.Part{
			{Ref: "1", ContentType: "text/html"},
			{Ref: "2", ContentType: "application/pdf", Disposition: "attachment", DispositionParams: map[string]string{"filename": "info.pdf"}},
		}},
		Text: map[backend.PartRef][]byte{"1": []byte("<p>actualtext</p>")},
	}
	require.NoError(t, mailsync.Hydrate(e.ctx, e.db, id, "stale", content))
	require.Error(t, mailsync.Hydrate(e.ctx, e.db, id, "server", &backend.Content{Preview: &backend.Preview{}}))
	// Abort late in the transaction: headers, body, FTS and marker all roll back.
	_, err := e.db.Execute(e.ctx, `CREATE TRIGGER fail_body BEFORE DELETE ON graph_pending BEGIN SELECT RAISE(ABORT, 'retry'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, mailsync.Hydrate(e.ctx, e.db, id, "server", content), "retry")
	assert.Empty(t, e.rows("SELECT * FROM attachments"))
	assert.Equal(t, [][]any{{id}}, e.rows("SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'summaryonly'"))
	_, err = e.db.Execute(e.ctx, "DROP TRIGGER fail_body")
	require.NoError(t, err)
	require.NoError(t, mailsync.Hydrate(e.ctx, e.db, id, "server", content))
	require.NoError(t, mailsync.Hydrate(e.ctx, e.db, id, "server", &backend.Content{Raw: raw("unexpected@x")}))
	assert.Empty(t, e.rows("SELECT * FROM graph_pending"))
	assert.Equal(t, [][]any{{id, `\Seen`, "Complete", int64(400), int64(0), "<p>actualtext</p>", int64(200), int64(200), int64(200), "verified_domain"}},
		e.rows(`SELECT m.id, m.flags, m.subject, m.size, m.body_truncated, b.body_html, m.date, l.date, t.last_date, m.security_status FROM messages m
			JOIN message_bodies b ON b.message_id = m.id JOIN message_locations l ON l.message_id = m.id JOIN threads t ON t.id = m.thread_id`))
	assert.Contains(t, e.rows("SELECT auth_results FROM messages")[0][0], "dkim=pass")
	assert.Equal(t, [][]any{{id, "2", "info.pdf"}}, e.rows("SELECT message_id, part, filename FROM attachments"))
	assert.Empty(t, e.rows("SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'summaryonly'"))
	assert.Equal(t, [][]any{{id}}, e.rows("SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'actualtext'"))
	assert.Len(t, e.rows("SELECT * FROM thread_refs WHERE message_id_hdr = 'other@x'"), 1)
}

func TestGraphPendingReopenAndCascade(t *testing.T) {
	e, id := previewEnv(t)
	path := store.Str(e.rows("PRAGMA database_list")[0][2])
	require.NoError(t, e.db.Close())
	db, err := store.Open(e.ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	e.db = db
	assert.Equal(t, [][]any{{id}}, e.rows("SELECT message_id FROM graph_pending"))
	_, err = e.db.Execute(e.ctx, "DELETE FROM messages WHERE id = ?", id)
	require.NoError(t, err)
	assert.Empty(t, e.rows("SELECT * FROM graph_pending"))
	require.NoError(t, mailsync.Hydrate(e.ctx, e.db, id, "server", &backend.Content{Raw: raw("msg@x")}))
	assert.Empty(t, e.rows("SELECT * FROM message_bodies"))
}
