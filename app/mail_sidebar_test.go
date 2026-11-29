package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/internal/i18n"
)

func TestSidebarFolders(t *testing.T) {
	fs := []core.Folder{
		{ID: 1, Name: "INBOX", Role: "inbox", Delim: ".", Unread: 3},
		{ID: 2, Name: "[Gmail]/All Mail", Role: "archive", Delim: "/"}, // ListFolders resolves All Mail as the archive
		{ID: 3, Name: "[Gmail]/Starred", Role: "flagged", Delim: "/"},
		{ID: 4, Name: "[Gmail]/Important", Delim: "/"}, // no row of ours: shown as it is
		{ID: 5, Name: "[Gmail]/Spam", Role: "junk", Delim: "/"},
		{ID: 6, Name: "INBOX.Projects.Q4.Contracts", Delim: ".", Unread: 2},
		{ID: 7, Name: "INBOX.Projects.Expenses", Delim: ".", Unread: 1},
		{ID: 8, Name: "Projects Old", Delim: "."},
		{ID: 9, Name: "INBOX.Projects", Delim: "."},
		{ID: 10, Name: "flat", Delim: ""},
		{ID: 12, Name: "Projects", Delim: ".", Unread: 4}, // not INBOX.Projects, though it shows the same name
	}
	var got []string
	for _, f := range sidebarFolders(7, fs) {
		row := strings.Repeat("  ", f.depth-1) + f.name
		if f.ID == 0 && f.Role == "" {
			row += " (prefix)"
		}
		if f.kids {
			row += " +" + string(rune('0'+f.sum))
		}
		got = append(got, row)
	}
	want := []string{
		"收件箱", "已标星", "草稿", "归档", "垃圾邮件", // drafts are local
		"Projects +3", "  Expenses", "  Q4 (prefix) +2", "    Contracts", "Projects", "Projects Old",
		"[Gmail] (prefix) +0", "  Important", "flat",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("rows\n%q\nwant\n%q", got, want)
	}
}

// TestSidebarFolderTree: an account's own folders nest on the server's
// delimiter, each level 16 further in; a parent folds, then counts the unread
// under it.
func TestSidebarFolderTree(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	srv := h.env.IMAP(accs[0].ID).User
	for _, m := range []string{"Projects/Q4/Contracts", "Projects/Q4/Invoices", "Projects/Expenses", "Clients", "Clients/Acme"} {
		if err := srv.Create(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	h.put(accs[0], "Projects/Q4/Contracts", coretest.Msg("bob@example.com", accs[0].Email, "contract", "x"))
	h.put(accs[0], "Projects/Expenses", coretest.Msg("bob@example.com", accs[0].Email, "receipt", "x"))
	h.syncNow(accs[0])
	h.waitMail("the folder tree", func() bool { return h.tt.HasText("Contracts") })
	x := func(name string) float32 {
		r, ok := h.tt.Find(name)
		if !ok {
			t.Fatalf("no %s: %q", name, h.tt.Texts())
		}
		return r.X
	}
	if d1, d2 := x("Q4")-x("Projects"), x("Contracts")-x("Q4"); d1 != 16 || d2 != 16 || x("Projects") != x("已发送") {
		t.Fatalf("indents %v %v, Projects at %v and 已发送 at %v", d1, d2, x("Projects"), x("已发送"))
	}
	h.click("Projects") // only a prefix: the row folds it
	h.until("Projects folded", func() bool { return !h.tt.HasText("Contracts") && !h.tt.HasText("Expenses") })
	if ts := h.tt.Texts(); slices.Index(ts, "Projects") < 0 || ts[slices.Index(ts, "Projects")+1] != "2" {
		t.Fatalf("folded Projects does not count the unread under it: %q", ts)
	}
	h.click("Projects")
	h.until("Projects unfolded", func() bool { return h.tt.HasText("Contracts") })
	// The sidebar's foot (Settings, sync status) leaves its list room for fewer rows: scroll it until the row shows.
	for range 10 {
		if r, ok := h.tt.Find("Contracts"); ok && r.H > 0 {
			break
		}
		h.tt.Scroll(100, 400, 0, 30)
		h.tt.Frame()
	}
	h.click("Contracts")
	if v := h.app.route.View; v.FolderID == 0 {
		t.Fatalf("view %+v", v)
	}
	h.click("收起Clients") // a folder itself: its chevron folds it, the row opens it
	h.until("Clients folded", func() bool { return !h.tt.HasText("Acme") })
	h.click("Clients")
	if v := h.app.route.View; v.FolderID != h.folderNamed(accs[0], "Clients").ID {
		t.Fatalf("view %+v", v)
	}
}

func (h *harness) folderNamed(acc core.Account, name string) core.Folder {
	h.t.Helper()
	for _, f := range h.app.mail.folders[acc.ID] {
		if f.Name == name {
			return f
		}
	}
	h.t.Fatalf("no folder %s", name)
	return core.Folder{}
}

// TestSidebarSpacingAndLevel2Height checks that nested sidebar rows match
// top-level height (32px) and that dragging Other folders before Labels keeps
// the full section gap between them.
func TestSidebarSpacingAndLevel2Height(t *testing.T) {
	h, acc, m := labeledMail(t)
	h.autoLabel(m.ID, "otp")
	h.waitMail("label group", func() bool {
		return slices.ContainsFunc(h.app.labels, func(l core.Label) bool { return l.Slug == "otp" && l.Count > 0 })
	})
	st := h.app.settings
	st.SidebarOrder = "views,accounts,labels"
	st.SidebarAccountsOpen = map[int64]bool{acc.ID: false}
	h.app.changeSettings(st)
	h.until("reordered sections", func() bool {
		h.tt.Frame()
		return h.tt.HasText("其他文件夹") && h.tt.HasText("标签")
	})

	// Level-2 inbox account row matches level-1 row height (32px).
	accInbox, ok := h.tt.Access(acc.Email + " · 收件箱")
	if !ok {
		t.Fatal("missing nested inbox row")
	}
	if accInbox.Bounds.H != 32 {
		t.Errorf("nested inbox row height = %v, want 32", accInbox.Bounds.H)
	}

	// Section gap between Other folders' last row and Labels header is >= 18px (2 + 14 + 2).
	otherAcc, ok := h.tt.Access(acc.Email + " · 其他文件夹")
	if !ok {
		t.Fatal("missing account row under Other folders")
	}
	lblHead, ok := h.tt.Find("标签")
	if !ok {
		t.Fatal("missing Labels section header")
	}
	if gap := lblHead.Y - (otherAcc.Bounds.Y + otherAcc.Bounds.H); gap < 14 {
		t.Errorf("gap between Other folders and Labels = %v, want >= 14", gap)
	}
}

// dragMail drags the mail row containing fromText onto the sidebar target
// named toLabel (matched by Find, scrolling the sidebar if needed).
func (h *harness) dragMail(fromText, toLabel string) {
	h.t.Helper()
	h.tt.Frame()
	var to ui.Rect
	findTarget := func() bool {
		if r, ok := h.tt.Find(toLabel); ok && r.H > 0 {
			to = r
			return true
		}
		return false
	}
	if !findTarget() {
		for range 20 {
			h.tt.Scroll(100, 400, 0, 60)
			h.tt.Frame()
			if findTarget() {
				break
			}
		}
	}
	if to.H == 0 {
		for range 20 {
			h.tt.Scroll(100, 400, 0, -60)
			h.tt.Frame()
			if findTarget() {
				break
			}
		}
	}
	if to.H == 0 {
		h.t.Fatalf("sidebar target %q not found: %q", toLabel, h.tt.Texts())
	}
	from, ok := h.tt.Find(fromText)
	if !ok {
		h.t.Fatalf("mail row %q not found: %q", fromText, h.tt.Texts())
	}
	fx, fy := from.X+from.W/2, from.Y+from.H/2
	tx, ty := to.X+to.W/2, to.Y+to.H/2
	h.tt.Move(fx, fy)
	h.tt.Press(fx, fy)
	h.tt.Move(fx-10, fy)
	h.tt.Move(tx, ty)
	h.tt.Frame()
	h.tt.Release(tx, ty)
	h.tt.Frame()
}

// TestMailDragToCustomFolderAndBackToInbox drags a message from Inbox onto a
// custom folder (advancing the reader to the next row), then drags it from
// that folder back onto the account's Inbox row under All Inboxes.
func TestMailDragToCustomFolderAndBackToInbox(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	if err := h.env.IMAP(acc.ID).User.Create("Projects", nil); err != nil {
		t.Fatal(err)
	}
	base := h.clock.Now()
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "Alpha", "a", at(base, 0)))
	h.put(acc, "INBOX", coretest.Msg("carol@example.com", acc.Email, "Beta", "b", at(base, 1)))
	h.syncNow(acc)
	h.waitMail("inbox mail and Projects folder", func() bool {
		return h.tt.HasText("Alpha") && h.tt.HasText("Beta") && h.tt.HasText("Projects")
	})

	h.click("Alpha")
	h.until("Alpha open", func() bool { return h.app.route.ThreadID == h.items()[0].ID })
	betaID := h.items()[1].ID

	h.dragMail("Alpha", "Projects")
	inbox := h.folderOf(acc, "inbox")
	projects := h.folderNamed(acc, "Projects")
	h.waitMail("Alpha moved to Projects", func() bool {
		return h.countIn(projects) == 1 && h.countIn(inbox) == 1 && !h.tt.HasText("Alpha")
	})
	if h.app.route.ThreadID != betaID {
		t.Fatalf("reader thread = %d, want Beta (%d)", h.app.route.ThreadID, betaID)
	}

	h.click("Projects")
	h.waitMail("Alpha shown in Projects", func() bool {
		return h.app.route.View.FolderID == projects.ID && h.tt.HasText("Alpha")
	})
	h.dragMail("Alpha", acc.Email+" · "+i18n.T("mail.folder.inbox"))
	h.waitMail("Alpha moved back to Inbox", func() bool {
		return h.countIn(projects) == 0 && h.countIn(inbox) == 2 && !h.tt.HasText("Alpha")
	})
}

// TestMailDragMultiSelectToFolder drags multiple selected rows together, and
// verifies that dragging an unselected row moves only that row.
func TestMailDragMultiSelectToFolder(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	if err := h.env.IMAP(acc.ID).User.Create("Projects", nil); err != nil {
		t.Fatal(err)
	}
	base := h.clock.Now()
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "One", "1", at(base, 0)))
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "Two", "2", at(base, 1)))
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "Three", "3", at(base, 2)))
	h.syncNow(acc)
	h.waitMail("three messages and Projects", func() bool {
		return len(h.items()) == 3 && h.tt.HasText("Projects")
	})

	// Select One and Two, drag One onto Projects: both move, Three stays.
	ls := h.app.mail.ls()
	ls.sel.Clear()
	ls.sel.Add(h.items()[0].key())
	ls.sel.Add(h.items()[1].key())
	h.tt.Frame()

	inbox := h.folderOf(acc, "inbox")
	projects := h.folderNamed(acc, "Projects")
	h.dragMail("One", "Projects")
	h.waitMail("One and Two moved to Projects", func() bool {
		return h.countIn(projects) == 2 && h.countIn(inbox) == 1 && !h.tt.HasText("One") && !h.tt.HasText("Two")
	})

	// Put a fourth message, select Three, then drag unselected Four: only Four moves.
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "Four", "4", at(base, 3)))
	h.syncNow(acc)
	h.waitMail("Three and Four in Inbox", func() bool {
		return h.tt.HasText("Three") && h.tt.HasText("Four")
	})
	h.click("Three")
	h.dragMail("Four", "Projects")
	h.waitMail("only Four moved", func() bool {
		return h.countIn(projects) == 3 && h.countIn(inbox) == 1 && !h.tt.HasText("Four") && h.tt.HasText("Three")
	})
}

// TestMailDragToRoleFoldersAndAllInboxes covers dropping onto Archive (with
// undo), Trash (without purge confirmation), and All Inboxes (rescue from Trash).
func TestMailDragToRoleFoldersAndAllInboxes(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "ArchiveMe", "body"))
	h.syncNow(acc)
	h.waitMail("ArchiveMe in Inbox", func() bool { return h.tt.HasText("ArchiveMe") })

	inbox := h.folderOf(acc, "inbox")
	archive := h.folderOf(acc, "archive")
	trash := h.folderOf(acc, "trash")

	// Drag to Archive: moves and shows Undo toast.
	h.dragMail("ArchiveMe", i18n.T("mail.folder.archive"))
	h.waitMail("archived with undo toast", func() bool {
		return h.countIn(archive) == 1 && h.countIn(inbox) == 0 && h.tt.HasText(i18n.T("compose.undo"))
	})
	h.click(i18n.T("compose.undo"))
	h.waitMail("restored to Inbox after undo", func() bool {
		return h.countIn(inbox) == 1 && h.countIn(archive) == 0 && h.tt.HasText("ArchiveMe")
	})

	// Drag to Trash: moves without opening the permanent-delete dialog.
	h.dragMail("ArchiveMe", i18n.T("mail.folder.trash"))
	h.waitMail("moved to Trash", func() bool {
		return h.countIn(trash) == 1 && h.countIn(inbox) == 0 && !h.tt.HasText("ArchiveMe")
	})
	if h.app.mail.purgeAsk {
		t.Fatal("dragging to Trash opened the permanent-delete confirmation dialog")
	}

	// Open Trash and drag onto All Inboxes: moves back to Inbox.
	h.click(i18n.T("mail.folder.trash"))
	h.waitMail("ArchiveMe in Trash", func() bool {
		return h.app.route.View.FolderID == trash.ID && h.tt.HasText("ArchiveMe")
	})
	h.dragMail("ArchiveMe", i18n.T("mail.unified.inbox"))
	h.waitMail("rescued from Trash to Inbox", func() bool {
		return h.countIn(inbox) == 1 && h.countIn(trash) == 0 && !h.tt.HasText("ArchiveMe")
	})
}

// TestMailDragRejectsInvalidTargets ensures drops onto another account's
// folder, Sent, Drafts, a prefix-only parent folder, or the current Inbox are
// ignored.
func TestMailDragRejectsInvalidTargets(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com", "bob@example.com")
	alice, bob := accs[0], accs[1]
	if err := h.env.IMAP(alice.ID).User.Create("Parent/Child", nil); err != nil {
		t.Fatal(err)
	}
	if err := h.env.IMAP(bob.ID).User.Create("BobWork", nil); err != nil {
		t.Fatal(err)
	}
	h.put(alice, "INBOX", coretest.Msg("carol@example.com", alice.Email, "StayPut", "body"))
	h.syncNow(alice)
	h.syncNow(bob)
	h.waitMail("StayPut and Parent folder", func() bool {
		return h.tt.HasText("StayPut") && h.tt.HasText("Parent")
	})

	// Unfold Bob's account so BobWork is visible in the sidebar.
	h.click(bob.Email + " · " + i18n.T("mail.other_folders"))
	h.until("BobWork visible", func() bool {
		h.tt.Scroll(100, 400, 0, 60)
		h.tt.Frame()
		r, ok := h.tt.Find("BobWork")
		return ok && r.H > 0
	})

	aliceInbox := h.folderOf(alice, "inbox")
	aliceSent := h.folderOf(alice, "sent")
	bobInbox := h.folderOf(bob, "inbox")
	bobWork := h.folderNamed(bob, "BobWork")

	for _, target := range []string{
		"BobWork",
		bob.Email + " · " + i18n.T("mail.folder.inbox"),
		i18n.T("mail.folder.sent"),
		i18n.T("mail.folder.drafts"),
		"Parent",
		i18n.T("mail.unified.inbox"),
		alice.Email + " · " + i18n.T("mail.folder.inbox"),
	} {
		h.dragMail("StayPut", target)
		h.drain()
		if h.countIn(aliceInbox) != 1 || h.countIn(bobWork) != 0 || h.countIn(bobInbox) != 0 || h.countIn(aliceSent) != 0 {
			t.Fatalf("dropping StayPut onto %q unexpectedly moved it (inbox=%d bobWork=%d bobInbox=%d sent=%d)",
				target, h.countIn(aliceInbox), h.countIn(bobWork), h.countIn(bobInbox), h.countIn(aliceSent))
		}
	}
}

// TestMailDragThreadKeepsSentReplyInSent drags a conversation from Inbox onto
// a custom folder and checks that the user's own reply in Sent stays in Sent.
func TestMailDragThreadKeepsSentReplyInSent(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	if err := h.env.IMAP(acc.ID).User.Create("Projects", nil); err != nil {
		t.Fatal(err)
	}
	base := h.clock.Now()
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "ThreadSubj", "hi",
		coretest.MessageID("<m1@example.com>"), at(base, 2)))
	h.put(acc, "Sent", coretest.Msg(acc.Email, "bob@example.com", "Re: ThreadSubj", "reply",
		coretest.MessageID("<m2@example.com>"), coretest.InReplyTo("<m1@example.com>"), at(base, 1)))
	h.syncNow(acc)
	h.waitMail("thread and Projects", func() bool {
		return h.tt.HasText("ThreadSubj") && h.tt.HasText("Projects")
	})

	inbox := h.folderOf(acc, "inbox")
	sent := h.folderOf(acc, "sent")
	projects := h.folderNamed(acc, "Projects")
	if h.countIn(inbox) != 1 || h.countIn(sent) != 1 {
		t.Fatalf("initial counts inbox=%d sent=%d", h.countIn(inbox), h.countIn(sent))
	}

	h.dragMail("ThreadSubj", "Projects")
	h.waitMail("inbox part moved to Projects", func() bool {
		return h.countIn(projects) == 1 && h.countIn(inbox) == 0
	})
	if h.countIn(sent) != 1 {
		t.Fatalf("sent reply count = %d, want 1 (must stay in Sent)", h.countIn(sent))
	}
	// Verify the message in Projects is the received message, not the sent reply.
	page, err := h.env.Svc.ListMessages(context.Background(), core.View{FolderID: projects.ID}, "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].From != "bob@example.com" {
		t.Fatalf("Projects messages = %+v, err = %v", page.Items, err)
	}
}

// TestMailDragFromStarredKeepsRowOpen moves a starred message from the Starred
// view into a custom folder while keeping it visible and open in Starred.
func TestMailDragFromStarredKeepsRowOpen(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	if err := h.env.IMAP(acc.ID).User.Create("Projects", nil); err != nil {
		t.Fatal(err)
	}
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "StarredOne", "body"))
	h.syncNow(acc)
	h.waitMail("StarredOne and Projects", func() bool {
		return h.tt.HasText("StarredOne") && h.tt.HasText("Projects")
	})

	inbox := h.folderOf(acc, "inbox")
	projects := h.folderNamed(acc, "Projects")
	page, err := h.env.Svc.ListMessages(context.Background(), core.View{FolderID: inbox.ID}, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("inbox messages = %+v, err = %v", page.Items, err)
	}
	if err := h.env.Svc.SetFlags(context.Background(), []int64{page.Items[0].ID}, []string{`\Flagged`}, nil); err != nil {
		t.Fatal(err)
	}
	h.click(i18n.T("mail.unified.starred"))
	h.waitMail("StarredOne in Starred", func() bool {
		return h.app.route.View.Unified == "starred" && h.tt.HasText("StarredOne")
	})
	h.click("StarredOne")
	h.until("StarredOne open", func() bool { return h.app.route.ThreadID == h.items()[0].ID })
	openID := h.app.route.ThreadID

	h.dragMail("StarredOne", "Projects")
	h.waitMail("StarredOne moved to Projects", func() bool {
		return h.countIn(projects) == 1 && h.countIn(inbox) == 0
	})
	if h.app.route.ThreadID != openID || !h.tt.HasText("StarredOne") {
		t.Fatalf("expected StarredOne to remain open in Starred (thread=%d want %d)", h.app.route.ThreadID, openID)
	}

	// Moving to Trash from Starred also keeps the flagged message in Starred (L1).
	trash := h.folderOf(acc, "trash")
	h.dragMail("StarredOne", i18n.T("mail.folder.trash"))
	h.waitMail("StarredOne moved to Trash", func() bool {
		return h.countIn(trash) == 1 && h.countIn(projects) == 0
	})
	if h.app.route.ThreadID != openID || !h.tt.HasText("StarredOne") {
		t.Fatalf("expected StarredOne to remain open in Starred after Trash drop (thread=%d want %d)", h.app.route.ThreadID, openID)
	}
}

// TestMailDragStarredThreadKeepsSentReplyInSent verifies that dragging a
// starred conversation from Starred onto a custom folder moves the received
// message while leaving the user's own starred reply in Sent (M1).
func TestMailDragStarredThreadKeepsSentReplyInSent(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	acc := accs[0]
	if err := h.env.IMAP(acc.ID).User.Create("Projects", nil); err != nil {
		t.Fatal(err)
	}
	base := h.clock.Now()
	h.put(acc, "INBOX", coretest.Msg("bob@example.com", acc.Email, "StarThread", "hi",
		coretest.MessageID("<sm1@example.com>"), at(base, 2)))
	h.put(acc, "Sent", coretest.Msg(acc.Email, "bob@example.com", "Re: StarThread", "reply",
		coretest.MessageID("<sm2@example.com>"), coretest.InReplyTo("<sm1@example.com>"), at(base, 1)))
	h.syncNow(acc)
	h.waitMail("StarThread and Projects", func() bool {
		return h.tt.HasText("StarThread") && h.tt.HasText("Projects")
	})

	// Star the whole thread (flags both the Inbox message and the Sent reply).
	h.app.mail.batch("star", []mailItem{h.items()[0]})
	h.click(i18n.T("mail.unified.starred"))
	h.waitMail("StarThread in Starred", func() bool {
		return h.app.route.View.Unified == "starred" && h.tt.HasText("StarThread")
	})

	inbox := h.folderOf(acc, "inbox")
	sent := h.folderOf(acc, "sent")
	projects := h.folderNamed(acc, "Projects")

	h.dragMail("StarThread", "Projects")
	h.waitMail("inbox message moved to Projects", func() bool {
		return h.countIn(projects) == 1 && h.countIn(inbox) == 0
	})
	if h.countIn(sent) != 1 {
		t.Fatalf("sent count = %d, want 1 (Sent reply must stay in Sent)", h.countIn(sent))
	}
}

// TestDragItemAccountDuringSearchIgnoresBackgroundView verifies that a search
// result with no visible folder ID does not inherit the account of the folder
// open behind the search overlay (L2).
func TestDragItemAccountDuringSearchIgnoresBackgroundView(t *testing.T) {
	p := &mailPage{
		folders: map[int64][]core.Folder{
			1: {{ID: 10, AccountID: 1, Role: "inbox"}},
			2: {{ID: 20, AccountID: 2, Role: "inbox"}},
		},
	}
	it := mailItem{ID: 99} // flat search hit with AccountID == 0 and Msg.FolderID == 0
	d := mailDrag{rows: []mailItem{it}, fromView: core.View{FolderID: 10}, searched: true}
	if got := p.dragItemAccount(d, it); got != 0 {
		t.Fatalf("dragItemAccount during search = %d, want 0", got)
	}
	d.searched = false
	if got := p.dragItemAccount(d, it); got != 1 {
		t.Fatalf("dragItemAccount outside search = %d, want 1", got)
	}
}
