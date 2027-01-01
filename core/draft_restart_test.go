package core

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/godwit-email/godwit/core/mail"
	"github.com/godwit-email/godwit/core/store"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// Terminate the writer without defers on either side of the transaction.
// Only the test database is shared. All source parts are cached beforehand.
func TestDraftCopiesRestart(t *testing.T) {
	const exitAtCommit = 39
	if dir := os.Getenv("GODWIT_TEST_DRAFT_DIR"); dir != "" {
		keyring.MockInit()
		s, err := New(bg, Options{DataDir: dir, ImageClient: loopbackImageClient()})
		require.NoError(t, err)
		draftCommitHook = func(point string, _ int64) {
			if point == os.Getenv("GODWIT_TEST_DRAFT_CUT") {
				os.Exit(exitAtCommit)
			}
		}
		if os.Getenv("GODWIT_TEST_DRAFT_ACTION") == "restore" {
			_, err = s.SetDraftQuote(bg, 1, true, 2)
		} else {
			source, parseErr := strconv.ParseInt(os.Getenv("GODWIT_TEST_DRAFT_SOURCE"), 10, 64)
			require.NoError(t, parseErr)
			_, err = s.NewDraft(bg, 1, "forward", source)
		}
		t.Fatalf("did not reach draft commit: %v", err)
	}

	for _, action := range []string{"forward", "restore"} {
		for _, cut := range []string{"before", "after"} {
			t.Run(action+"/"+cut, func(t *testing.T) {
				var e *sendEnv
				var d Draft
				var src int64
				var want [][]byte
				if action == "restore" {
					e, d = editedReply(t)
					require.EqualValues(t, 1, d.ID)
					want = [][]byte{logo(t, 1), logo(t, 9)}
				} else {
					e, src = forwardSource(t, true)
					require.EqualValues(t, 1, e.acc.ID)
					want = [][]byte{logo(t, 1), []byte("%PDF-1.5\n"), []byte("%PDF-1.4\n")}
				}
				for _, row := range e.rows(t, "SELECT id FROM attachments") {
					_, _, err := e.s.GetAttachment(bg, store.Int(row[0]))
					require.NoError(t, err)
				}
				require.NoError(t, e.s.Close())
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDraftCopiesRestart$")
				cmd.Env = append(os.Environ(), "GODWIT_TEST_DRAFT_DIR="+e.dir, "GODWIT_TEST_DRAFT_ACTION="+action,
					"GODWIT_TEST_DRAFT_CUT="+cut, fmt.Sprintf("GODWIT_TEST_DRAFT_SOURCE=%d", src))
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, string(out))
				require.Equal(t, exitAtCommit, exit.ExitCode(), string(out))
				require.Len(t, draftFilePaths(t, e), len(want))

				e.reopen(t)
				var got Draft
				switch {
				case cut == "after":
					got, err = e.s.GetDraft(bg, 1)
				case action == "restore":
					requireStoredDraft(t, e, d)
					got, err = e.s.SetDraftQuote(bg, d.ID, true, d.Revision)
				default:
					requireNoDraft(t, e)
					got, err = e.s.NewDraft(bg, e.acc.ID, "forward", src)
					require.Greater(t, got.ID, int64(1), "the abandoned reservation is not reused")
				}
				require.NoError(t, err)
				require.Equal(t, d.Revision+1, got.Revision)
				body, quote, _ := mail.SplitDraft(got.HTML)
				require.Contains(t, quote, "original")
				if action == "restore" {
					require.Contains(t, body, "typed")
				}
				require.NotEmpty(t, mail.CIDs(quote))
				requireStoredDraft(t, e, got)
				requireDraftFiles(t, e.s, got, want...)
			})
		}
	}
}
