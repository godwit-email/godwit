package core

import (
	"context"
	"github.com/godwit-email/godwit/core/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// requireQuoteDropsBad replies to a mail quoting a bad image x next to a good
// one: the reply is built with the good image only, and x is gone from the quote.
func requireQuoteDropsBad(t *testing.T, html string, bad []byte) {
	t.Helper()
	parts := map[string][]byte{"ok": logo(t, 9)}
	if bad != nil {
		parts["x"] = bad
	}
	e, id := quotedFixture(t, html+`<img src="cid:ok">`, parts)
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.NoError(t, err)
	require.Len(t, d.Attachments, 1, "only the good image is copied")
	assert.Equal(t, []string{d.Attachments[0].ContentID}, mail.CIDs(d.HTML))
	assert.NotContains(t, d.HTML, "cid:x")
	assert.Equal(t, 1, e.count(t, "SELECT count(*) FROM drafts"))
}

func TestReplyDuringSyncDoesNotWaitForInlineImage(t *testing.T) {
	prev := replyImageTimeout
	e, id := quotedFixture(t, `<p>question</p><img src="cid:x">`, map[string][]byte{"x": logo(t, 1)})
	replyImageTimeout = prev // keep the production 1.5s cap for this test
	unlock, err := e.s.lockAccount(bg, e.acc.ID)
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d, err := e.s.NewDraft(ctx, e.acc.ID, "reply", id)
	require.NoError(t, err)
	require.Contains(t, d.HTML, "question")
	require.NotContains(t, d.HTML, "cid:x")
	require.Empty(t, d.Attachments)
}

func TestOmitReplyQuote(t *testing.T) {
	e, id := quotedFixture(t, `<p>original</p><img src="cid:x">`, map[string][]byte{"x": logo(t, 1)})
	st, err := e.s.GetSettings(bg)
	require.NoError(t, err)
	assert.False(t, st.OmitReplyQuote)
	st.OmitReplyQuote = true
	_, err = e.s.SetSettings(bg, st)
	require.NoError(t, err)

	for _, mode := range []string{"reply", "reply_all"} {
		d, err := e.s.NewDraft(bg, e.acc.ID, mode, id)
		require.NoError(t, err)
		ed, quote, sig := mail.SplitDraft(d.HTML)
		assert.Empty(t, quote)
		assert.Empty(t, d.Attachments)
		assert.NotEmpty(t, d.To)
		assert.Equal(t, id, d.SourceMessageID)

		with, err := e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
		require.NoError(t, err)
		body, q, signature := mail.SplitDraft(with.HTML)
		assert.Equal(t, ed, body)
		assert.Equal(t, sig, signature)
		assert.Contains(t, q, "original")
		require.Len(t, with.Attachments, 1)
		assert.Equal(t, []string{with.Attachments[0].ContentID}, mail.CIDs(q))
		_, err = e.s.SetDraftQuote(bg, d.ID, false, d.Revision)
		assert.ErrorIs(t, err, ErrStaleDraft)

		// Both orders must keep a quoted image out of the outgoing files.
		if mode == "reply_all" {
			with.Format = FormatPlain
			with, err = e.s.SaveDraft(bg, with)
			require.NoError(t, err)
		}
		without, err := e.s.SetDraftQuote(bg, d.ID, false, with.Revision)
		require.NoError(t, err)
		assert.Equal(t, plainDraft(d.HTML), plainDraft(without.HTML))
		assert.Equal(t, d.To, without.To)
		assert.Equal(t, d.Subject, without.Subject)
		assert.Equal(t, d.SourceMessageID, without.SourceMessageID)
		without.Format = FormatPlain
		plain, err := e.s.SaveDraft(bg, without)
		require.NoError(t, err)
		out, err := e.s.prepareOutgoing(bg, plain.ID, plain, nil)
		require.NoError(t, err)
		sent, err := mail.Parse(out.raw)
		require.NoError(t, err)
		assert.Empty(t, sent.Attachments, "a removed quote's image must never become a file")
		assert.NotContains(t, sent.Text, "original")
		assert.Empty(t, sent.HTML)
		assert.Equal(t, "image-fixture@example.org", sent.InReplyTo)
	}
	fwd, err := e.s.NewDraft(bg, e.acc.ID, "forward", id)
	require.NoError(t, err)
	assert.Contains(t, fwd.HTML, "original")
	assert.Len(t, fwd.Attachments, 1)
	_, err = e.s.SetDraftQuote(bg, fwd.ID, false, fwd.Revision)
	assert.Error(t, err)
}

func TestPlainOutgoingQuotedImages(t *testing.T) {
	for _, tc := range []struct {
		name, mode  string
		startsPlain bool
		wantFile    bool
	}{
		{name: "forward switched to plain", mode: "forward", wantFile: true},
		{name: "forward starts plain", mode: "forward", startsPlain: true, wantFile: true},
		{name: "reply switched to plain", mode: "reply"},
		{name: "reply all switched to plain", mode: "reply_all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := logo(t, 1)
			e, id := quotedFixture(t, `<p>original</p><img src="cid:x">`, map[string][]byte{"x": image})
			if tc.startsPlain {
				st, err := e.s.GetSettings(bg)
				require.NoError(t, err)
				st.ComposeFormat = FormatPlain
				_, err = e.s.SetSettings(bg, st)
				require.NoError(t, err)
			}
			d, err := e.s.NewDraft(bg, e.acc.ID, tc.mode, id)
			require.NoError(t, err)
			require.Len(t, d.Attachments, 1)
			if tc.startsPlain {
				require.Equal(t, FormatPlain, d.Format)
				require.Empty(t, d.Attachments[0].ContentID)
				d.Format = "" // keep the stored format when saving recipients
			} else {
				require.Equal(t, FormatHTML, d.Format)
				require.NotEmpty(t, d.Attachments[0].ContentID)
				d.Format = FormatPlain
			}
			d.To = []string{"bob@example.org"}
			d.Mode = "" // updates can omit the stored mode
			d, err = e.s.SaveDraft(bg, d)
			require.NoError(t, err)
			require.NoError(t, e.s.Send(bg, d.ID))
			e.clock.Advance(UndoSendWindow)
			e.sync(t)
			messages := e.smtp.Messages()
			require.Len(t, messages, 1)
			sent, err := mail.Parse(messages[0].Data)
			require.NoError(t, err)
			assert.Contains(t, sent.Text, "original")
			assert.Empty(t, sent.HTML)
			if tc.wantFile {
				require.Len(t, sent.Attachments, 1)
				a := sent.Attachments[0]
				assert.False(t, a.Inline)
				assert.Empty(t, a.ContentID)
				assert.NotEmpty(t, a.Filename)
				assert.Equal(t, "image/png", a.ContentType)
				assert.Equal(t, image, a.Data)
			} else {
				assert.Empty(t, sent.Attachments)
			}
		})
	}
}

func TestQuotedImagesMissingIsDropped(t *testing.T) {
	requireQuoteDropsBad(t, `<img src="cid:x">`, nil)
}

func TestNewDraftQuoteConflictPreservesConcurrentEdits(t *testing.T) {
	for _, mode := range []string{"forward", "reply"} {
		t.Run(mode, func(t *testing.T) {
			e, id := quotedFixture(t, `<p>original</p><img src="cid:x">`, map[string][]byte{"x": logo(t, 1)})
			file := imageFile(t, "mine.png", logo(t, 9))
			unlock, err := e.s.lockAccount(bg, e.acc.ID)
			require.NoError(t, err)
			waiting := make(chan struct{}, 1)
			setFor(t, &beforeLockWait, func(int64) {
				select {
				case waiting <- struct{}{}:
				default:
				}
			})
			done := make(chan error, 1)
			go func() { _, err := e.s.NewDraft(t.Context(), e.acc.ID, mode, id); done <- err }()
			defer func() {
				if unlock != nil {
					unlock()
					<-done
				}
			}()
			select {
			case <-waiting:
			case err := <-done:
				unlock()
				unlock = nil
				t.Fatalf("draft creation finished before the image fetch waited: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("image fetch did not wait for the account lock")
			}

			ctx := WithUISession(bg, e.s)
			page, err := e.s.ListDraftsPage(ctx, e.acc.ID, "", 0)
			require.NoError(t, err)
			require.Len(t, page.Drafts, 1)
			d := page.Drafts[0]
			d.HTML = "<p>my saved edit</p>" + d.HTML
			d, err = e.s.SaveDraft(ctx, d)
			require.NoError(t, err)
			a, revision, err := e.s.AddAttachmentAt(ctx, d.ID, d.Revision, file, false)
			require.NoError(t, err)
			unlock()
			unlock = nil
			require.ErrorIs(t, <-done, ErrStaleDraft)

			stored, err := e.s.GetDraft(ctx, d.ID)
			require.NoError(t, err)
			assert.Equal(t, d.HTML, stored.HTML)
			assert.Equal(t, revision, stored.Revision)
			assert.Equal(t, []DraftAttachment{a}, stored.Attachments)
			files, err := e.s.DraftAttachmentFiles(ctx, d.ID, []int64{a.ID})
			require.NoError(t, err)
			require.Len(t, files, 1)
			data, err := os.ReadFile(files[0].Path)
			require.NoError(t, err)
			assert.Equal(t, logo(t, 9), data)
		})
	}
}

func TestQuoteSecondImageStorageFailureRollsBack(t *testing.T) {
	e, id := quotedFixture(t, `<img src="cid:a"><img src="cid:b">`, map[string][]byte{
		"a": logo(t, 1), "b": logo(t, 9),
	})
	// The first image writes normally. A directory at the second attachment's
	// destination makes the real atomic file rename fail.
	dir := e.s.draftDir(1)
	blocked := filepath.Join(dir, "2")
	require.NoError(t, os.MkdirAll(blocked, 0o700))
	_, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	var rename *os.LinkError
	require.ErrorAs(t, err, &rename)
	require.Equal(t, blocked, rename.New)
	assert.Zero(t, e.count(t, "SELECT count(*) FROM drafts"))
	assert.Zero(t, e.count(t, "SELECT count(*) FROM draft_attachments"))
	_, err = os.Stat(dir)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestQuotedImagesStorageFailureRollsBack(t *testing.T) {
	e, id := quotedFixture(t, `<img src="cid:x">`, map[string][]byte{"x": logo(t, 1)})
	_, err := e.s.db.Execute(bg, "CREATE TRIGGER fail_quote BEFORE INSERT ON draft_attachments BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	require.NoError(t, err)
	_, err = e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.ErrorContains(t, err, "disk full")
	assert.Zero(t, e.count(t, "SELECT count(*) FROM drafts"))
	assert.Zero(t, e.count(t, "SELECT count(*) FROM draft_attachments"))
}

func TestQuotedImagesIgnoreHiddenReferences(t *testing.T) {
	e := newSendEnv(t, false)
	raw := "From: a@example.org\r\nTo: alice@example.com\r\nMessage-ID: <hidden-quote@example.org>\r\nSubject: X\r\nContent-Type: text/html\r\n\r\n<div style=\"display:none\"><img src=\"cid:missing\"></div><p>visible</p>"
	e.put(t, "INBOX", raw)
	e.sync(t)
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", e.idOf(t, "hidden-quote@example.org"))
	require.NoError(t, err)
	assert.Empty(t, d.Attachments)
	assert.Contains(t, d.HTML, "visible")
}

// Images only the read-only quote shows do not keep an untouched reply; one in the body does.
func TestQuotedImagesDoNotKeepUntouchedReply(t *testing.T) {
	e, id := quotedFixture(t, `<img src="cid:x">`, map[string][]byte{"x": logo(t, 1)})
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.NoError(t, err)
	require.Len(t, d.Attachments, 1)
	deleted, err := e.s.DeleteDraftIfEmpty(bg, d.ID, d.Revision)
	require.NoError(t, err)
	assert.True(t, deleted)

	d, err = e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.NoError(t, err)
	_, q, sig := mail.SplitDraft(d.HTML)
	d.HTML = mail.JoinDraft(`<p><img src="cid:`+d.Attachments[0].ContentID+`"></p>`, q, sig)
	d, err = e.s.SaveDraft(bg, d)
	require.NoError(t, err)
	deleted, err = e.s.DeleteDraftIfEmpty(bg, d.ID, d.Revision)
	require.NoError(t, err)
	assert.False(t, deleted, "an image the user put in the body is theirs")
}
