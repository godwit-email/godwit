package app

import (
	"slices"
	"testing"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// topRows are the sidebar's rows above its sections, from Starred on.
func (h *harness) topRows() []string {
	ts := h.tt.Texts()
	from := slices.Index(ts, i18n.T("mail.unified.starred"))
	to := slices.Index(ts, i18n.T("mail.other_folders"))
	if from < 0 || to < from {
		return nil
	}
	return ts[from:to]
}

func (h *harness) goView(v core.View) {
	h.t.Helper()
	h.post(func() { h.navigate(Route{Page: PageMail, View: v}) })
	h.waitMail("the view", func() bool { return h.app.mail.view == v && !h.app.mail.list.loading })
}

func (h *harness) subjects() []string {
	var out []string
	for _, it := range h.items() {
		out = append(out, it.Subject)
	}
	slices.Sort(out)
	return out
}

// addFolder makes a folder on the account's server and syncs it.
func (h *harness) addFolder(acc core.Account, name string) {
	h.t.Helper()
	require.NoError(h.t, h.env.IMAP(acc.ID).User.Create(name, nil))
	h.syncNow(acc)
}

// binsHarness is two accounts, each with a mail in Junk and one in Trash.
// The second's Junk is a folder the user gave the role.
func binsHarness(t *testing.T) (*harness, []core.Account) {
	h, accs := mailHarness(t, []coretest.Option{coretest.WithoutAutoSync()}, "alice@example.com", "carol@example.com")
	h.addFolder(accs[0], "Junk")
	h.addFolder(accs[1], "Bulk")
	fs, err := h.env.Svc.ListFolders(t.Context(), accs[1].ID)
	require.NoError(t, err)
	bulk := fs[slices.IndexFunc(fs, func(f core.Folder) bool { return f.Name == "Bulk" })]
	require.NoError(t, h.env.Svc.SetRoleFolder(t.Context(), accs[1].ID, "junk", bulk.ID))
	for i, acc := range accs {
		name := []string{"alice", "carol"}[i]
		h.putSeen(acc, []string{"Junk", "Bulk"}[i], coretest.Msg("bob@example.com", acc.Email, name+" junk", "body", at(h.clock.Now(), 1+i)))
		h.putSeen(acc, "Trash", coretest.Msg("bob@example.com", acc.Email, name+" trash", "body", at(h.clock.Now(), 3+i)))
		h.syncNow(acc)
	}
	h.waitMail("the rows", func() bool { return slices.Contains(h.topRows(), i18n.T("mail.folder.trash")) })
	return h, accs
}

// With one account, the unified Junk and Trash would repeat its own rows.
func TestSidebarNoUnifiedBinsForOneAccount(t *testing.T) {
	h, accs := mailHarness(t, []coretest.Option{coretest.WithoutAutoSync()}, "alice@example.com")
	h.addFolder(accs[0], "Junk")
	h.put(accs[0], "Junk", coretest.Msg("bob@example.com", accs[0].Email, "spam", "body"))
	h.syncNow(accs[0])
	h.waitMail("the junk counted", func() bool { return h.app.mail.roleFolder(accs[0].ID, "junk").Total == 1 })
	assert.NotContains(t, h.topRows(), i18n.T("mail.folder.junk"))
}

// 垃圾邮件 and 已删除 show at the top while some account's holds mail.
func TestSidebarUnifiedBins(t *testing.T) {
	junk, trash := i18n.T("mail.folder.junk"), i18n.T("mail.folder.trash")
	h, accs := mailHarness(t, []coretest.Option{coretest.WithoutAutoSync()}, "alice@example.com", "carol@example.com")
	h.addFolder(accs[0], "Junk")
	h.addFolder(accs[1], "Junk")
	h.waitMail("the sidebar", func() bool { return len(h.topRows()) > 0 && h.app.mail.roleFolder(accs[1].ID, "junk").ID != 0 })
	assert.NotContains(t, h.topRows(), junk, "nothing in it")
	assert.NotContains(t, h.topRows(), trash, "nothing in it")
	h.put(accs[1], "Junk", coretest.Msg("bob@example.com", accs[1].Email, "spam", "body"))
	h.syncNow(accs[1])
	h.waitMail("垃圾邮件", func() bool { return slices.Contains(h.topRows(), junk) })
	assert.NotContains(t, h.topRows(), trash, "nothing in it")

	h.click(junk) // the first: every account's, above the accounts' folders
	h.waitMail("its mail", func() bool { return h.app.route.View == core.View{Unified: "junk"} && len(h.items()) == 1 })
	title, sub := h.app.mail.Title()
	assert.Equal(t, junk, title)
	assert.Equal(t, i18n.Tf("mail.message_count", 1), sub, "no unread count, as an account's")
	require.NoError(t, h.tt.RightClick(junk))
	assert.NotContains(t, h.tt.Menu(), i18n.T("mail.empty_spam"), "emptying several accounts at once is not offered")
}

// A mail's menu, and what the toolbar and the menu bar offer, are the same in
// the unified Junk and Trash as in the account's own.
func TestUnifiedBinsActAsFolders(t *testing.T) {
	h, accs := binsHarness(t)
	for _, role := range []string{"junk", "trash"} {
		subject := "alice " + role
		offers := func(v core.View) (menu []string, s MenuState, leaves []string) {
			h.goView(v)
			h.waitMail("the mail", func() bool { return h.tt.HasText(subject) })
			require.NoError(t, h.tt.RightClick(subject))
			p := h.app.mail
			p.menuListState(&s, h.items()[:1])
			for _, op := range []string{"delete", "junk", "archive", "inbox"} {
				if p.leavesView(op) {
					leaves = append(leaves, op)
				}
			}
			assert.Equal(t, role, p.currentFolderRole())
			assert.Equal(t, folderIcons[role], p.viewIcon())
			assert.False(t, p.canReply(h.items()[0]))
			return h.tt.Menu(), s, leaves
		}
		menu, can, leaves := offers(core.View{FolderID: h.folderOf(accs[0], role).ID})
		allMenu, allCan, allLeaves := offers(core.View{Unified: role})
		assert.NotEmpty(t, menu)
		assert.Equal(t, menu, allMenu, role)
		assert.Equal(t, can.Can, allCan.Can, role)
		assert.Equal(t, leaves, allLeaves, role)
	}
}

// Both accounts' mail lists, and each goes back to its own account's inbox:
// by the menu's action on several rows, and by a drag.
func TestUnifiedBinsBackToInbox(t *testing.T) {
	h, accs := binsHarness(t)
	inbox := []core.Folder{h.folderOf(accs[0], "inbox"), h.folderOf(accs[1], "inbox")}

	h.goView(core.View{Unified: "junk"})
	h.waitMail("both accounts' junk", func() bool { return slices.Equal(h.subjects(), []string{"alice junk", "carol junk"}) })
	h.post(func() { h.app.mail.doAct("inbox", h.items()) })
	h.waitMail("each in its account's inbox", func() bool {
		return len(h.items()) == 0 && h.countIn(inbox[0]) == 1 && h.countIn(inbox[1]) == 1
	})
	h.waitMail("the row hidden", func() bool { return !slices.Contains(h.topRows(), i18n.T("mail.folder.junk")) })

	h.goView(core.View{Unified: "trash"})
	h.waitMail("both accounts' trash", func() bool { return slices.Equal(h.subjects(), []string{"alice trash", "carol trash"}) })
	h.dragMail("carol trash", i18n.T("mail.unified.inbox"))
	h.waitMail("carol's in her inbox", func() bool { return h.countIn(inbox[1]) == 2 && slices.Equal(h.subjects(), []string{"alice trash"}) })
	assert.Equal(t, 1, h.countIn(inbox[0]))
	for _, acc := range accs { // the servers too
		h.syncNow(acc)
	}
	assert.Equal(t, 0, h.countIn(h.folderOf(accs[1], "trash")))
	assert.Equal(t, 1, h.countIn(h.folderOf(accs[0], "trash")))
}

// Delete in the unified Trash is the permanent one: it asks first, then
// deletes the chosen mail of each account, and no other.
func TestUnifiedTrashDeletesPermanently(t *testing.T) {
	h, accs := binsHarness(t)
	h.goView(core.View{Unified: "trash"})
	h.waitMail("both accounts' trash", func() bool { return len(h.items()) == 2 })
	h.post(func() { h.app.mail.doAct("delete", h.items()) })
	h.until("the confirmation", func() bool { return h.app.mail.purgeAsk })
	assert.Len(t, h.items(), 2, "nothing is deleted before it is confirmed")
	h.click(i18n.T("mail.purge.confirm"))
	h.waitMail("both gone", func() bool { return len(h.items()) == 0 })
	for _, acc := range accs {
		assert.Equal(t, 0, h.countIn(h.folderOf(acc, "trash")))
		assert.Equal(t, 1, h.countIn(h.folderOf(acc, "junk")), "Junk stays")
	}
	h.click(i18n.T("compose.undo"))
	h.waitMail("both back", func() bool { return len(h.items()) == 2 })
}

// In a conversation only the mail in the bin moves, and a mail dragged to
// Archive moves there plainly, as from the account's own folder.
func TestUnifiedBinsMoveOnlyTheirMail(t *testing.T) {
	h, accs := mailHarness(t, []coretest.Option{coretest.WithoutAutoSync()}, "alice@example.com", "carol@example.com")
	acc := accs[0]
	h.addFolder(acc, "Junk")
	h.addFolder(accs[1], "Junk")
	h.put(acc, "Archive", coretest.Msg("bob@example.com", acc.Email, "plan", "body", coretest.MessageID("plan@x"), at(h.clock.Now(), 5)))
	h.put(acc, "Trash", coretest.Msg("bob@example.com", acc.Email, "Re: plan", "body", coretest.MessageID("re@x"), coretest.InReplyTo("plan@x"), at(h.clock.Now(), 4)))
	h.syncNow(acc)
	h.waitMail("the folders", func() bool { return slices.Contains(h.topRows(), i18n.T("mail.folder.trash")) })
	h.goView(core.View{Unified: "trash"})
	h.waitMail("the conversation", func() bool { return len(h.items()) == 1 && h.items()[0].Count == 2 })
	h.post(func() { h.app.mail.doAct("inbox", h.items()) })
	h.waitMail("the one mail moved", func() bool { return len(h.items()) == 0 && h.countIn(h.folderOf(acc, "inbox")) == 1 })
	assert.Equal(t, 1, h.countIn(h.folderOf(acc, "archive")), "the mail not in Trash stays")

	d := mailDrag{rows: []mailItem{{Thread: true, ID: 1, AccountID: acc.ID}}, fromView: core.View{Unified: "trash"}}
	assert.False(t, h.app.mail.canDropOnFolder(d, h.folderOf(acc, "trash")), "it is there")
	assert.True(t, h.app.mail.canDropOnFolder(d, h.folderOf(acc, "junk")))
	assert.False(t, h.app.mail.canDropOnFolder(d, h.folderOf(accs[1], "junk")), "another account's")
	assert.True(t, h.app.mail.dropLeavesView(d, h.folderOf(acc, "junk")))
}
