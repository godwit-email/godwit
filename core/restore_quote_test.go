package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/godwit-email/godwit/core/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func editedReply(t *testing.T) (*sendEnv, Draft) {
	t.Helper()
	e, id := twoQuoteImages(t)
	st, err := e.s.GetSettings(bg)
	require.NoError(t, err)
	st.OmitReplyQuote = true
	_, err = e.s.SetSettings(bg, st)
	require.NoError(t, err)
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.NoError(t, err)
	d.HTML = "<p>typed</p>" + d.HTML
	d, err = e.s.SaveDraft(bg, d)
	require.NoError(t, err)
	require.EqualValues(t, 2, d.Revision)
	require.Empty(t, d.Attachments)
	return e, d
}

func requireStoredDraft(t *testing.T, e *sendEnv, want Draft) {
	t.Helper()
	got, err := e.s.GetDraft(bg, want.ID)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Len(t, draftFilePaths(t, e), len(want.Attachments))
}

func requireRestored(t *testing.T, e *sendEnv, d Draft) Draft {
	t.Helper()
	got, err := e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
	require.NoError(t, err)
	require.Equal(t, d.Revision+1, got.Revision)
	body, quote, sig := mail.SplitDraft(got.HTML)
	require.Equal(t, d.HTML, mail.JoinDraft(body, "", sig))
	require.Contains(t, quote, "original")
	require.Len(t, mail.CIDs(quote), 2)
	requireStoredDraft(t, e, got)
	return got
}

func TestRestoreQuoteFailureIsRetryable(t *testing.T) {
	for _, failure := range []string{"second file", "insert", "update"} {
		t.Run(failure, func(t *testing.T) {
			e, d := editedReply(t)
			var blocked *string
			if failure == "second file" {
				blocked = blockSecondCopy(t)
			} else {
				action := "INSERT ON draft_attachments"
				if failure == "update" {
					action = "UPDATE OF body_html ON drafts"
				}
				_, err := e.s.db.Execute(bg, "CREATE TRIGGER fail_quote BEFORE "+action+" BEGIN SELECT RAISE(ABORT, 'disk full'); END")
				require.NoError(t, err)
			}
			_, err := e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
			if blocked != nil {
				var rename *os.LinkError
				require.ErrorAs(t, err, &rename)
				require.Equal(t, *blocked, rename.New)
			} else {
				require.ErrorContains(t, err, "disk full")
				_, err = e.s.db.Execute(bg, "DROP TRIGGER fail_quote")
				require.NoError(t, err)
			}
			requireStoredDraft(t, e, d)
			got := requireRestored(t, e, d)
			requireDraftFiles(t, e.s, got, logo(t, 1), logo(t, 9))
			sent := sentDraft(t, e, got)
			assert.Contains(t, sent.Text, "typed")
			assert.Contains(t, sent.Text, "original")
			require.Len(t, sent.Attachments, 2)
			for i, a := range sent.Attachments {
				assert.True(t, a.Inline)
				assert.Equal(t, got.Attachments[i].ContentID, a.ContentID)
				assert.Equal(t, logo(t, []uint8{1, 9}[i]), a.Data)
			}
		})
	}
}

func TestRestoreQuoteReusesOnlyExistingFiles(t *testing.T) {
	e, d := editedReply(t)
	mine, err := e.s.AddAttachment(bg, d.ID, imageFile(t, "mine.png", logo(t, 1)), true)
	require.NoError(t, err)
	d, err = e.s.GetDraft(bg, d.ID)
	require.NoError(t, err)
	d.HTML = `<img src="cid:` + mine.ContentID + `">` + d.HTML
	d, err = e.s.SaveDraft(bg, d)
	require.NoError(t, err)
	paths := draftFilePaths(t, e)
	require.Len(t, paths, 1)
	// Old versions could leave an attachment row without a path, or a
	// path with no file. Neither should mask a good copy of the same CID.
	_, _, cid, err := inlineImage(logo(t, 9))
	require.NoError(t, err)
	_, err = e.s.db.Execute(bg, `INSERT INTO draft_attachments(draft_id, cid, path) VALUES (?, ?, NULL), (?, ?, ?)`,
		d.ID, mine.ContentID, d.ID, cid, filepath.Join(e.s.draftDir(d.ID), "missing"))
	require.NoError(t, err)
	// Replacing broken rows, saving the body and adding the missing
	// image must roll back together. The user's file stays in place.
	before, err := e.s.GetDraft(bg, d.ID)
	require.NoError(t, err)
	_, err = e.s.db.Execute(bg, "CREATE TRIGGER fail_insert BEFORE INSERT ON draft_attachments BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	require.NoError(t, err)
	_, err = e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
	require.ErrorContains(t, err, "disk full")
	unchanged, err := e.s.GetDraft(bg, d.ID)
	require.NoError(t, err)
	require.Equal(t, before, unchanged)
	require.Equal(t, paths, draftFilePaths(t, e))
	_, err = e.s.db.Execute(bg, "DROP TRIGGER fail_insert")
	require.NoError(t, err)
	got := requireRestored(t, e, d)
	requireDraftFiles(t, e.s, got, logo(t, 1), logo(t, 9))
	assert.Equal(t, mine, got.Attachments[0])
	assert.Contains(t, draftFilePaths(t, e), paths[0])
	assert.Equal(t, cid, got.Attachments[1].ContentID)
	sent := sentDraft(t, e, got)
	require.Len(t, sent.Attachments, 2)
	require.ElementsMatch(t, [][]byte{logo(t, 1), logo(t, 9)}, [][]byte{sent.Attachments[0].Data, sent.Attachments[1].Data})
}

func TestRestoreQuoteInterleaved(t *testing.T) {
	for _, action := range []string{"save", "add", "remove", "after save", "after remove quote", "queue", "undo", "failed queue", "source gone", "delete"} {
		t.Run(action, func(t *testing.T) {
			e, d := editedReply(t)
			file := imageFile(t, "mine.png", logo(t, 4))
			if action != "add" {
				_, err := e.s.AddAttachment(bg, d.ID, file, false)
				require.NoError(t, err)
				d, err = e.s.GetDraft(bg, d.ID)
				require.NoError(t, err)
			}
			at := "before"
			if action == "after save" || action == "after remove quote" {
				at = "after"
			}
			var want Draft
			var queued int64
			setFor(t, &draftCommitHook, func(point string, id int64) {
				if point != at {
					return
				}
				stored, err := e.s.GetDraft(bg, id)
				require.NoError(t, err)
				if at == "before" {
					require.Equal(t, d, stored)
				}
				switch action {
				case "save", "after save":
					stored.HTML = "<p>another edit</p>" + stored.HTML
					_, err = e.s.SaveDraft(bg, stored)
				case "after remove quote":
					_, err = e.s.SetDraftQuote(bg, id, false, stored.Revision)
				case "add":
					_, _, err = e.s.AddAttachmentAt(bg, id, stored.Revision, file, false)
				case "remove":
					err = e.s.RemoveAttachment(bg, id, stored.Attachments[0].ID)
				case "queue", "undo":
					require.NoError(t, e.s.SendRevision(bg, id, d.Revision))
					items, err := e.s.ListOutbox(bg, e.acc.ID)
					require.NoError(t, err)
					require.Len(t, items, 1)
					queued = items[0].ID
					if action == "undo" {
						require.NoError(t, e.s.CancelOutbox(bg, queued))
					}
				case "failed queue":
					_, err = e.s.db.Execute(bg, "CREATE TRIGGER fail_queue BEFORE INSERT ON outbox BEGIN SELECT RAISE(ABORT, 'queue failed'); END")
					require.NoError(t, err)
					require.ErrorContains(t, e.s.SendRevision(bg, id, d.Revision), "queue failed")
				case "source gone":
					_, err = e.s.db.Execute(bg, "DELETE FROM messages WHERE id = ?", d.SourceMessageID)
				case "delete":
					require.NoError(t, e.s.DeleteDraft(bg, id))
					return
				}
				require.NoError(t, err)
				want, err = e.s.GetDraft(bg, id)
				require.NoError(t, err)
			})
			got, err := e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
			draftCommitHook = nil
			require.Empty(t, e.s.draftOps)
			switch action {
			case "delete":
				require.ErrorContains(t, err, "not found")
				requireNoDraft(t, e)
				return
			case "source gone":
				require.ErrorContains(t, err, fmt.Sprintf("message %d not found", d.SourceMessageID))
				require.Zero(t, want.SourceMessageID)
			case "failed queue":
				require.NoError(t, err)
				require.Equal(t, d.Revision+1, got.Revision)
				requireDraftFiles(t, e.s, got, logo(t, 4), logo(t, 1), logo(t, 9))
				require.Zero(t, e.count(t, "SELECT count(*) FROM outbox"))
				return
			default:
				require.ErrorIs(t, err, ErrStaleDraft)
			}
			requireStoredDraft(t, e, want)
			switch action {
			case "remove":
				require.Empty(t, want.Attachments)
			case "after save", "after remove quote":
				requireDraftFiles(t, e.s, want, logo(t, 4), logo(t, 1), logo(t, 9))
				if action == "after remove quote" {
					sent := sentDraft(t, e, want)
					require.NotContains(t, sent.Text, "original")
					require.Contains(t, sent.Text, "typed")
					require.Len(t, sent.Attachments, 1)
					require.Equal(t, logo(t, 4), sent.Attachments[0].Data)
				}
			default:
				requireDraftFiles(t, e.s, want, logo(t, 4))
			}
			if action == "queue" || action == "undo" {
				require.Equal(t, d, want)
				if action == "queue" {
					require.Equal(t, "queued", e.state(t))
					require.NoError(t, e.s.CancelOutbox(bg, queued))
				}
				requireStoredDraft(t, e, d)
				requireRestored(t, e, d)
			}
		})
	}
}

func TestDraftCommitBoundary(t *testing.T) {
	for _, restore := range []bool{false, true} {
		for _, cut := range []string{"between files", "before", "after", "read error"} {
			t.Run(fmt.Sprintf("restore=%t/%s", restore, cut), func(t *testing.T) {
				var e *sendEnv
				var d Draft
				var source, id int64
				if restore {
					e, d = editedReply(t)
				} else {
					e, source = twoQuoteImages(t)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if cut == "between files" {
					write := stageDraftCopy
					setFor(t, &stageDraftCopy, func(path string, c draftCopy) (stagedDraftFile, error) {
						f, err := write(path, c)
						require.NoError(t, err)
						cancel()
						return f, nil
					})
				}
				setFor(t, &draftCommitHook, func(point string, draftID int64) {
					id = draftID
					if point == cut {
						cancel()
					}
					if point == "after" && cut == "read error" {
						_, err := e.s.db.Execute(bg, "ALTER TABLE draft_attachments RENAME TO unavailable")
						require.NoError(t, err)
					}
				})
				var got Draft
				var err error
				if restore {
					got, err = e.s.SetDraftQuote(ctx, d.ID, true, d.Revision)
				} else {
					got, err = e.s.NewDraft(ctx, e.acc.ID, "reply", source)
				}
				if cut == "before" || cut == "between files" {
					require.ErrorIs(t, err, context.Canceled)
					if restore {
						requireStoredDraft(t, e, d)
					} else {
						requireNoDraft(t, e)
					}
					return
				}
				if cut == "read error" {
					require.ErrorContains(t, err, fmt.Sprintf("draft %d", id))
					_, err = e.s.db.Execute(bg, "ALTER TABLE unavailable RENAME TO draft_attachments")
					require.NoError(t, err)
					got, err = e.s.GetDraft(bg, id)
				}
				require.NoError(t, err)
				require.Equal(t, d.Revision+1, got.Revision)
				require.Equal(t, 1, e.count(t, "SELECT count(*) FROM drafts"))
				requireStoredDraft(t, e, got)
				requireDraftFiles(t, e.s, got, logo(t, 1), logo(t, 9))
			})
		}
	}
}

// Hold the account as a sync would. Both restores must release editMu
// during the fetch, and enqueue must revoke both even if undone at once.
func TestRestoreQuoteWhileAccountBusy(t *testing.T) {
	for _, action := range []string{"save", "undo", "cancel"} {
		t.Run(action, func(t *testing.T) {
			e, d := editedReply(t)
			unlock, err := e.s.lockAccount(bg, e.acc.ID)
			require.NoError(t, err)
			waiting := make(chan struct{}, 2)
			setFor(t, &beforeLockWait, func(int64) {
				select {
				case waiting <- struct{}{}:
				default:
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 2)
			var wg sync.WaitGroup
			t.Cleanup(func() {
				if unlock != nil {
					unlock()
				}
				wg.Wait()
			})
			for range 2 {
				wg.Go(func() {
					_, err := e.s.SetDraftQuote(ctx, d.ID, true, d.Revision)
					done <- err
				})
				select {
				case <-waiting:
				case err := <-done:
					t.Fatalf("restore finished before the download: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("restore did not wait for the account")
				}
			}
			want := d
			switch action {
			case "save":
				want.HTML = "<p>user edit</p>" + want.HTML
				want, err = e.s.SaveDraft(bg, want)
				require.NoError(t, err)
			case "undo":
				require.NoError(t, e.s.SendRevision(bg, d.ID, d.Revision))
				items, err := e.s.ListOutbox(bg, e.acc.ID)
				require.NoError(t, err)
				require.Len(t, items, 1)
				require.NoError(t, e.s.CancelOutbox(bg, items[0].ID))
			case "cancel":
				cancel()
			}
			unlock()
			unlock = nil
			for range 2 {
				if action == "cancel" {
					require.ErrorIs(t, <-done, context.Canceled)
				} else {
					require.ErrorIs(t, <-done, ErrStaleDraft)
				}
			}
			requireStoredDraft(t, e, want)
			requireRestored(t, e, want)
		})
	}
}
