package core

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godwit-email/godwit/core/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two PDFs have different contents, so losing one and duplicating
// the other cannot pass a check of the message received over SMTP.
func forwardSource(t *testing.T, image bool) (*sendEnv, int64) {
	t.Helper()
	e := newSendEnv(t, false)
	raw := withAttachments("mixed@example.org", "original", 2)
	raw = strings.Replace(raw, "JVBERi0xLjQK", base64.StdEncoding.EncodeToString([]byte("%PDF-1.5\n")), 1)
	if image {
		setFor(t, &replyImageTimeout, 15*time.Second)
		raw = strings.Replace(raw, "text/plain; charset=utf-8", "text/html", 1)
		raw = strings.Replace(raw, "original\r\n", "<p>original</p><img src=3D\"cid:x\">\r\n"+
			"--XX\r\nContent-Type: image/png\r\nContent-ID: <x>\r\nContent-Disposition: inline; filename=x.png\r\n"+
			"Content-Transfer-Encoding: base64\r\n\r\n"+base64.StdEncoding.EncodeToString(logo(t, 1))+"\r\n", 1)
	}
	e.put(t, "INBOX", raw)
	e.sync(t)
	return e, e.idOf(t, "mixed@example.org")
}

func requireDraftFiles(t *testing.T, s *Service, d Draft, want ...[]byte) {
	t.Helper()
	require.Len(t, d.Attachments, len(want))
	var ids []int64
	for _, a := range d.Attachments {
		ids = append(ids, a.ID)
	}
	files, err := s.DraftAttachmentFiles(bg, d.ID, ids)
	require.NoError(t, err)
	require.Len(t, files, len(want))
	for i, file := range files {
		require.Equal(t, ids[i], file.ID)
		data, err := os.ReadFile(file.Path)
		require.NoError(t, err)
		require.Equal(t, want[i], data, file.Filename)
		require.Equal(t, len(data), d.Attachments[i].Size)
	}
}

func draftFilePaths(t *testing.T, e *sendEnv) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(filepath.Join(e.dir, "drafts"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, path)
		}
		return err
	})
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return paths
}

func requireNoDraft(t *testing.T, e *sendEnv) {
	t.Helper()
	require.Empty(t, draftFilePaths(t, e))
	require.Zero(t, e.count(t, "SELECT count(*) FROM drafts"))
	require.Zero(t, e.count(t, "SELECT count(*) FROM draft_attachments"))
	page, err := e.s.ListDraftsPage(bg, e.acc.ID, "", 0)
	require.NoError(t, err)
	require.Empty(t, page.Drafts)
	counts, err := e.s.DraftCounts(bg)
	require.NoError(t, err)
	require.Zero(t, counts[e.acc.ID])
}

func sentDraft(t *testing.T, e *sendEnv, d Draft) *mail.Parsed {
	t.Helper()
	require.NoError(t, e.s.SendRevision(bg, d.ID, d.Revision))
	e.clock.Advance(UndoSendWindow)
	e.sync(t)
	msgs := e.smtp.Messages()
	require.Len(t, msgs, 1)
	sent, err := mail.Parse(msgs[0].Data)
	require.NoError(t, err)
	return sent
}

// Before publication there is no partial draft to edit. An unrelated
// draft stays writable even while the source account is busy.
func TestNewDraftQuoteConflictPreservesConcurrentEdits(t *testing.T) {
	for _, tc := range []struct {
		name, mode           string
		image, plain, remove bool
	}{
		{"forward", "forward", true, false, false},
		{"pdf only", "forward", false, false, false},
		{"switch to plain", "forward", true, true, false},
		{"forward without quote", "forward", true, false, true},
		{"reply", "reply", true, false, false},
		{"reply without quote", "reply", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, id := forwardSource(t, tc.image)
			unlock, err := e.s.lockAccount(bg, e.acc.ID)
			require.NoError(t, err)
			waiting := make(chan struct{}, 1)
			setFor(t, &beforeLockWait, func(int64) {
				select {
				case waiting <- struct{}{}:
				default:
				}
			})
			ctx := WithUISession(t.Context(), e.s)
			var d Draft
			var createErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				d, createErr = e.s.NewDraft(ctx, e.acc.ID, tc.mode, id)
			}()
			t.Cleanup(func() {
				if unlock != nil {
					unlock()
				}
				<-done
			})
			select {
			case <-waiting:
			case <-done:
				t.Fatalf("creation finished before the fetch waited: %v", createErr)
			case <-time.After(5 * time.Second):
				t.Fatal("fetch did not wait for the account lock")
			}
			requireNoDraft(t, e)
			mine := logo(t, 9)
			file := imageFile(t, "mine.png", mine)
			var other Draft
			var a DraftAttachment
			var rev int64
			edited := make(chan error, 1)
			go func() {
				var err error
				other, err = e.s.NewDraft(ctx, e.acc.ID, "new", 0)
				if err == nil {
					other.HTML = "<p>my saved edit</p>" + other.HTML
					other, err = e.s.SaveDraft(ctx, other)
				}
				if err == nil {
					a, rev, err = e.s.AddAttachmentAt(ctx, other.ID, other.Revision, file, false)
				}
				edited <- err
			}()
			select {
			case err := <-edited:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				unlock()
				unlock = nil
				<-edited
				t.Fatal("editing another draft waited for the download")
			}
			unlock()
			unlock = nil
			<-done
			require.NoError(t, createErr)
			stored, err := e.s.GetDraft(ctx, other.ID)
			require.NoError(t, err)
			assert.Equal(t, other.HTML, stored.HTML)
			assert.Equal(t, rev, stored.Revision)
			assert.Equal(t, []DraftAttachment{a}, stored.Attachments)
			requireDraftFiles(t, e.s, stored, mine)

			require.EqualValues(t, 1, d.Revision)
			var want [][]byte
			if tc.image {
				want = append(want, logo(t, 1))
				require.Len(t, mail.CIDs(d.HTML), 1)
			}
			if tc.mode == "forward" {
				want = append(want, []byte("%PDF-1.5\n"), []byte("%PDF-1.4\n"))
			}
			requireDraftFiles(t, e.s, d, want...)
			_, q, sig := mail.SplitDraft(d.HTML)
			if tc.remove {
				q = ""
				want = want[1:] // the user removed the only inline image
			}
			d.HTML = mail.JoinDraft("<p>edited</p>", q, sig)
			d.To = []string{"recipient@example.org"}
			if tc.plain {
				d.Format = FormatPlain
			}
			d, err = e.s.SaveDraft(ctx, d)
			require.NoError(t, err)
			sent := sentDraft(t, e, d)
			require.Contains(t, sent.Text, "edited")
			require.Equal(t, !tc.remove, strings.Contains(sent.Text, "original"))
			require.Len(t, sent.Attachments, len(want))
			for i, a := range sent.Attachments {
				require.Equal(t, want[i], a.Data)
				assert.Equal(t, tc.image && !tc.remove && !tc.plain && i == 0, a.Inline)
			}
		})
	}
}

func twoQuoteImages(t *testing.T) (*sendEnv, int64) {
	t.Helper()
	return quotedFixture(t, `<p>original</p><img src="cid:a"><img src="cid:b">`, map[string][]byte{
		"a": logo(t, 1), "b": logo(t, 9),
	})
}

// Block the real atomic rename on the second destination, once.
func blockSecondCopy(t *testing.T) *string {
	t.Helper()
	var blocked string
	n, write := 0, stageDraftCopy
	setFor(t, &stageDraftCopy, func(path string, c draftCopy) (stagedDraftFile, error) {
		n++
		if n == 2 {
			blocked = path
			require.NoError(t, os.Mkdir(path, 0o700))
		}
		return write(path, c)
	})
	return &blocked
}

func TestQuoteSecondImageStorageFailureRollsBack(t *testing.T) {
	e, id := twoQuoteImages(t)
	blocked := blockSecondCopy(t)
	_, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	var rename *os.LinkError
	require.ErrorAs(t, err, &rename)
	require.Equal(t, *blocked, rename.New)
	requireNoDraft(t, e)
	require.NoDirExists(t, filepath.Dir(*blocked))
	d, err := e.s.NewDraft(bg, e.acc.ID, "reply", id)
	require.NoError(t, err)
	require.EqualValues(t, 1, d.Revision)
	requireDraftFiles(t, e.s, d, logo(t, 1), logo(t, 9))
}

// The first forward owns its ID even before publication. An ordinary
// SaveDraft can take the next ID while the files are being staged.
func TestNewDraftReservation(t *testing.T) {
	e, id := forwardSource(t, true)
	var other Draft
	setFor(t, &draftCommitHook, func(point string, reserved int64) {
		if point != "before" {
			return
		}
		require.Len(t, draftFilePaths(t, e), 3)
		_, err := e.s.GetDraft(bg, reserved)
		require.ErrorIs(t, err, errDraftNotFound)
		page, err := e.s.ListDraftsPage(bg, e.acc.ID, "", 0)
		require.NoError(t, err)
		require.Empty(t, page.Drafts)
		counts, err := e.s.DraftCounts(bg)
		require.NoError(t, err)
		require.Zero(t, counts[e.acc.ID])
		other, err = e.s.SaveDraft(bg, Draft{AccountID: e.acc.ID, Mode: "new", HTML: "<p>mine</p>"})
		require.NoError(t, err)
		require.Greater(t, other.ID, reserved)
	})
	d, err := e.s.NewDraft(bg, e.acc.ID, "forward", id)
	require.NoError(t, err)
	requireDraftFiles(t, e.s, d, logo(t, 1), []byte("%PDF-1.5\n"), []byte("%PDF-1.4\n"))
	got, err := e.s.GetDraft(bg, other.ID)
	require.NoError(t, err)
	require.Equal(t, other, got)
}

func TestNewDraftPublishFailure(t *testing.T) {
	for _, action := range []string{"source gone", "insert", "second file"} {
		t.Run(action, func(t *testing.T) {
			e, id := forwardSource(t, false)
			switch action {
			case "source gone":
				setFor(t, &draftCommitHook, func(point string, _ int64) {
					if point == "before" {
						_, err := e.s.db.Execute(bg, "DELETE FROM messages WHERE id = ?", id)
						require.NoError(t, err)
					}
				})
			case "insert":
				_, err := e.s.db.Execute(bg, "CREATE TRIGGER fail_draft BEFORE INSERT ON drafts BEGIN SELECT RAISE(ABORT, 'draft failed'); END")
				require.NoError(t, err)
			case "second file":
				blockSecondCopy(t)
			}
			_, err := e.s.NewDraft(bg, e.acc.ID, "forward", id)
			switch action {
			case "source gone":
				require.ErrorContains(t, err, "not found")
			case "insert":
				require.ErrorContains(t, err, "draft failed")
			case "second file":
				var rename *os.LinkError
				require.ErrorAs(t, err, &rename)
			}
			requireNoDraft(t, e)
		})
	}
}
