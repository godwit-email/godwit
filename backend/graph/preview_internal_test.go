package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreviewHeaders(t *testing.T) {
	var m graphMessage
	require.NoError(t, json.Unmarshal([]byte(`{
		"internetMessageId":"<other>","subject":"other",
		"from":{"emailAddress":{"address":"other@example.org"}},
		"toRecipients":[null,{}, {"emailAddress":{"name":"Smith, Pat","address":"pat@example.org"}}],
		"replyTo":[{"emailAddress":{"address":"reply@example.org"}}],
		"internetMessageHeaders":[
			{"name":"MESSAGE-ID","value":" <id@example.org> "},
			{"name":"References","value":"<older>\r\n <parent@example.org>"},
			{"name":"in-reply-to","value":"<parent@example.org>"},
			{"name":"Subject","value":"=?UTF-8?Q?Caf=C3=A9?="},
			{"name":"From","value":"Pat <from@example.org>"},
			{"name":"To","value":"invalid"},
			{"name":"Cc","value":"A <a@example.org>, b@example.org"},
			{"name":"Date","value":"Wed, 01 Jan 2025 00:00:00 +0000"}
		]}`), &m))
	content := m.previewContent()
	require.NotNil(t, content)
	assert.Equal(t, 2025, content.Date.Year())
	assert.Equal(t, &backend.Preview{
		MessageID: "id@example.org", Subject: "Café", From: "Pat <from@example.org>", ReplyTo: "reply@example.org",
		To: []string{`"Smith, Pat" <pat@example.org>`}, Cc: []string{"A <a@example.org>", "b@example.org"},
		References: []string{"older", "parent@example.org"}, InReplyTo: "parent@example.org",
	}, content.Preview)
}

func TestPreviewSyncModes(t *testing.T) {
	const body = `{"@odata.deltaLink":"/done","value":[{
		"id":"a","internetMessageId":"<a@example.org>","subject":"Subject",
		"receivedDateTime":"2025-01-01T00:00:00Z","bodyPreview":"snippet","hasAttachments":true,
		"from":{"emailAddress":{"name":"Pat","address":"a@example.org"}},
		"isRead":true,"isDraft":false,"flag":{"flagStatus":"flagged"},"categories":["z","a"]
	}]}`
	for _, mode := range []string{"initial", "widened", "arrival", "older", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			preview := mode == "initial" || mode == "widened"
			var calls atomic.Int32
			c := linkClient(nil)
			c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/$value") {
					calls.Add(1)
					return importResponse(200, "Subject: MIME\r\n\r\ntext"), nil
				}
				if r.URL.Path == "/v1.0/cursor" && mode == "widened" {
					return importResponse(200, `{"@odata.deltaLink":"/done"}`), nil
				}
				fields := r.URL.Query().Get("$select")
				assert.Equal(t, preview, strings.Contains(fields, "bodyPreview"))
				assert.Equal(t, preview, strings.Contains(fields, "internetMessageHeaders"))
				return importResponse(200, body), nil
			})
			r := &Receiver{c}
			req := backend.SyncRequest{PreviewFirst: mode != "disabled"}
			if mode == "widened" || mode == "arrival" || mode == "older" {
				w := backend.Window{}
				if mode == "widened" {
					w.Newest = 1
				}
				req.Folders = map[backend.FolderRef]backend.FolderState{"f": {Synced: true, Cursor: folderCursor{Delta: "/cursor", Window: &w}.encode()}}
			}
			var changes []backend.Change
			commit := func(p backend.Page) error { changes = append(changes, p.Changes...); return nil }
			if mode == "older" {
				req.Older, req.Only = 1, []backend.FolderRef{"f"}
				_, err := r.Sync(t.Context(), req, commit)
				require.NoError(t, err)
			} else {
				require.NoError(t, r.syncFolder(t.Context(), req, "f", commit))
			}
			require.Len(t, changes, 1)
			m := changes[0].(backend.MessageAppeared)
			assert.Equal(t, mode != "arrival", m.Backfill)
			assert.Equal(t, backend.Flags{Seen: true, Flagged: true, Keywords: []string{"a", "z"}}, m.Flags)
			require.NotNil(t, m.Content)
			assert.Equal(t, 2025, m.Content.Date.Year())
			if preview {
				assert.Zero(t, calls.Load())
				assert.Nil(t, m.Content.Structure)
				assert.Equal(t, &backend.Preview{MessageID: "a@example.org", Subject: "Subject", From: "Pat <a@example.org>", HasAttachments: true, Snippet: "snippet"}, m.Content.Preview)
			} else {
				assert.EqualValues(t, 1, calls.Load())
				assert.Nil(t, m.Content.Preview)
				assert.NotNil(t, m.Content.Structure)
			}
		})
	}
}

func TestPreviewSparseAndKnown(t *testing.T) {
	r := importReceiver(t, "", func(_ context.Context, id string) (*http.Response, error) {
		assert.Equal(t, "sparse", id)
		return importResponse(200, "Subject: fallback\r\n\r\nbody"), nil
	})
	m := graphMessage{ID: "a", InternetMessageID: "a@example.org"}
	m.From.EmailAddress.Address = "a@example.org"
	page := messagePage{backfill: true, known: map[string]bool{"known": true}, held: map[backend.MessageRef]bool{"held": true}}
	err := r.importMessages(t.Context(), backend.SyncRequest{PreviewFirst: true}, []graphMessage{m, {ID: "sparse"}, m, {ID: "known"}, {ID: "held"}}, &page)
	require.NoError(t, err)
	require.Len(t, page.changes, 4)
	assert.NotNil(t, page.changes[0].(backend.MessageAppeared).Content.Preview)
	assert.NotNil(t, page.changes[1].(backend.MessageAppeared).Content.Structure)
	assert.Nil(t, page.changes[2].(backend.MessageAppeared).Content)
	assert.Nil(t, page.changes[3].(backend.MessageAppeared).Content)
}

func TestFetchBodies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var active atomic.Int32
		r := importReceiver(t, "", func(_ context.Context, id string) (*http.Response, error) {
			active.Add(1)
			defer active.Add(-1)
			time.Sleep(time.Second)
			switch id {
			case "gone":
				return importResponse(404, ""), nil
			case "error":
				return importResponse(400, ""), nil
			}
			return importResponse(200, "Subject: "+id+"\r\n\r\nbody"), nil
		})
		req := backend.SyncRequest{HeaderFields: []string{"Subject"}, TextBytes: 2, TextParts: func(p *backend.Part) []backend.PartRef { return []backend.PartRef{p.Ref} }}
		var got map[string]*backend.Content
		done := make(chan error, 1)
		go func() {
			var err error
			got, err = r.FetchBodies(t.Context(), []string{"a", "b", "c", "d", "e", "gone"}, req)
			done <- err
		}()
		synctest.Wait()
		assert.EqualValues(t, 4, active.Load())
		require.NoError(t, <-done)
		require.Len(t, got, 5)
		assert.NotContains(t, got, "gone")
		for id, content := range got {
			assert.Contains(t, string(content.Header), "Subject: "+id)
			assert.Equal(t, "bo", string(content.Text["1"]))
			assert.True(t, content.Date.IsZero())
		}
		partial, err := r.FetchBodies(t.Context(), []string{"error", "ok"}, req)
		assert.True(t, isStatus(err, 400))
		require.Len(t, partial, 1)
		assert.NotNil(t, partial["ok"])
	})
}
