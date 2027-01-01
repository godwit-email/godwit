package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/live"
)

// draftsHarness has an account with saved drafts (subject, body "body of
// <subject>", to bob) and the drafts folder open.
func draftsHarness(t *testing.T, subjects ...string) (*harness, []core.Draft) {
	t.Helper()
	h, accs := mailHarness(t, nil, "alice@example.com")
	if err := h.env.IMAP(accs[0].ID).User.Create("Drafts", nil); err != nil {
		t.Fatal(err)
	}
	h.syncNow(accs[0])
	var out []core.Draft
	for _, subj := range subjects {
		d, err := h.env.Svc.NewDraft(context.Background(), accs[0].ID, "new", 0)
		if err != nil {
			t.Fatal(err)
		}
		d.Subject, d.To, d.HTML = subj, []string{"bob@example.com"}, "<p>body of "+subj+"</p>"
		if d, err = h.env.Svc.SaveDraft(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	h.navigate(Route{Page: PageMail, View: core.View{FolderID: h.folderOf(accs[0], "drafts").ID}}) // the account's, not every account's
	h.see(subjects[0])
	return h, out
}

func (h *harness) noCompose() {
	h.t.Helper()
	if id, ok := h.lastCompose(); ok {
		h.t.Fatalf("a compose window opened for draft %d", id)
	}
}

func TestDraftSelectShowsPane(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.see("草稿 · alice@example.com")
	if h.tt.HasText("继续编辑") {
		t.Fatal("a pane with nothing selected")
	}
	h.click("Draft hello")
	h.see("继续编辑")
	h.see("删除草稿")
	h.see("body of Draft hello")
	h.see("草稿已保存 " + ds[0].UpdatedAt.In(h.clock.Now().Location()).Format("15:04"))
	h.see("bob@example.com")
	h.noCompose()
}

func TestDraftEditingChipFollowsWindow(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	if h.tt.HasText("编辑中") {
		t.Fatal("chip without a window")
	}
	h.plat.setComposeOpen(ds[0].ID, true)
	h.advance(1)
	if h.tt.HasText("编辑中") {
		t.Fatal("chip before ComposeWindowsChanged")
	}
	h.app.ComposeWindowsChanged()
	live.Bump()
	h.see("编辑中")
	h.click("Draft hello")
	h.see("正在撰写窗口里编辑")
	h.plat.setComposeOpen(ds[0].ID, false)
	h.app.ComposeWindowsChanged()
	live.Bump()
	h.until("the chip gone", func() bool { return !h.tt.HasText("编辑中") && !h.tt.HasText("正在撰写窗口里编辑") })
}

// A window opened since the pane drew refuses the send at click, and says why.
func TestDraftPaneSendRefusedSays(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.plat.setComposeOpen(ds[0].ID, true)
	h.post(func() { h.app.mail.sendDraft(ds[0]) }) // the click, before the pane redraws
	h.until("the toast beside the button's tip", func() bool {
		n := 0
		for _, s := range h.tt.Texts() {
			if s == "正在撰写窗口里编辑，先在那里发送" {
				n++
			}
		}
		return n == 2
	})
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("sent while a window owns it")
	}
}

// A draft deleted as empty when its window closed leaves the pane.
func TestEmptyDraftClosedLeavesPane(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello", "Draft bye")
	h.click("Draft bye")
	h.see("继续编辑")
	if err := h.env.Svc.DeleteDraft(context.Background(), ds[1].ID); err != nil {
		t.Fatal(err)
	}
	h.app.ComposeWindowsChanged()
	live.Bump()
	h.until("the pane gone", func() bool { return !h.tt.HasText("继续编辑") && !h.tt.HasText("Draft bye") })
	h.see("Draft hello")
}

func TestDraftPaneDeleteClosesWindow(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.click("删除草稿")
	h.called(fmt.Sprint("DraftDeleted ", ds[0].ID))
	h.until("the draft gone", func() bool { return !h.tt.HasText("Draft hello") })
}

func TestDraftDoubleClickOpensCompose(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.noCompose()
	h.doubleClick("Draft hello")
	if id := h.composeOpened(0); id != ds[0].ID {
		t.Fatalf("opened %d, want %d", id, ds[0].ID)
	}
}

func (h *harness) opens(id int64) int {
	return len(slices.DeleteFunc(h.plat.Calls(), func(c string) bool { return c != fmt.Sprint("OpenCompose ", id) }))
}

// Enter on the chosen row (not on a button) opens it.
func TestDraftEnterOpensCompose(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.noCompose()
	h.tt.Key(0, ui.KeyEnter)
	h.until("Enter opens it", func() bool { return h.opens(ds[0].ID) == 1 })
}

func TestDraftContinueOpensCompose(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.click("继续编辑")
	h.until("opened", func() bool { return h.opens(ds[0].ID) == 1 })
}

// The selection clears when its draft leaves the list.
func TestDraftSelectionClearsWhenGone(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.see("继续编辑")
	if err := h.env.Svc.DeleteDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal(err)
	}
	h.app.ComposeWindowsChanged()
	live.Bump()
	h.until("cleared", func() bool { return h.app.mail.draftSel == 0 })
}

// TestDraftPaneLabelsNoClip: each label fits its column at font 16 in English, on one line and ends before its value.
func TestDraftPaneLabelsNoClip(t *testing.T) {
	h, _ := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.see("继续编辑")
	t.Cleanup(func() { i18n.SetLanguage("zh-CN") })
	i18n.SetLanguage("en")
	live.Bump()
	h.setSettings(func(s *core.Settings) { s.FontSize = 16 })
	for _, label := range []string{"To", "Subject", "From"} {
		h.see(label)
	}
	// The column never shrinks (Shrink(0)), so a label can only fail by wrapping:
	// every label must be one line, as tall as the one-word "To".
	one, ok := h.tt.Find("To")
	if !ok {
		t.Fatal("no To label")
	}
	for _, label := range []string{"Subject", "From"} {
		lab, ok := h.tt.Find(label)
		if !ok {
			t.Fatalf("%s: no box", label)
		}
		if lab.H > one.H+0.5 { // a wrap adds a whole line; float rounding differs by platform
			t.Errorf("%s label wraps: height %v, one line %v", label, lab.H, one.H)
		}
	}
}

func TestDraftPaneShowsSignatureImages(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	if err := h.env.IMAP(accs[0].ID).User.Create("Drafts", nil); err != nil {
		t.Fatal(err)
	}
	h.syncNow(accs[0])
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR4nGNgAAAAAgABSK+kcQAAAABJRU5ErkJggg=="
	sig := core.SignatureHTMLPrefix + `<p>Alice</p><img src="data:image/png;base64,` + png + `">`
	if _, err := h.env.Svc.UpdateAccount(context.Background(), accs[0].ID, core.AccountPatch{Signature: &sig}); err != nil {
		t.Fatal(err)
	}
	d, err := h.env.Svc.NewDraft(context.Background(), accs[0].ID, "new", 0)
	if err != nil {
		t.Fatal(err)
	}
	d.Subject = "With logo"
	if d, err = h.env.Svc.SaveDraft(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	h.waitMail("the drafts folder", func() bool { return h.tt.HasText("草稿") })
	h.click("草稿")
	h.see("With logo")
	for _, b := range h.app.pages[PageMail].(*mailPage).draftView[d.ID].doc.Blocks {
		if b.Image != nil && b.Image.Src == "data:image/png;base64,"+png {
			return
		}
	}
	t.Fatal("the pane does not show the signature image")
}

func (h *harness) draftQueued(id int64) {
	h.t.Helper()
	h.until("the draft queued", func() bool {
		d, err := h.env.Svc.GetDraft(context.Background(), id)
		if err != nil {
			return false
		}
		items, err := h.env.Svc.ListOutbox(context.Background(), d.AccountID)
		return err == nil && slices.ContainsFunc(items, func(it core.OutboxItem) bool { return it.DraftID == id })
	})
}

func TestDraftPaneSend(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.click("发送")
	h.draftQueued(ds[0].ID)
	h.called(fmt.Sprint("DraftDeleted ", ds[0].ID))
	h.until("the pane gone", func() bool { return !h.tt.HasText("继续编辑") })
}

func TestDraftPaneSendWarnsThenAcknowledged(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.env.InstallPlugin(t, "send-warn")
	h.click("Draft hello")
	h.click("发送")
	h.see("发送前检查：check before sending: Draft hello")
	h.see("来自插件 send-warn（message.beforeSend）")
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("sent before the warning was acknowledged")
	}
	h.click("仍然发送")
	h.draftQueued(ds[0].ID)
	h.called(fmt.Sprint("DraftDeleted ", ds[0].ID))
}

func TestDraftPaneSendWarningCancelled(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.env.InstallPlugin(t, "send-warn")
	h.click("Draft hello")
	h.click("发送")
	h.see("仍然发送")
	h.click("取消")
	h.until("the dialog gone", func() bool { return !h.tt.HasText("仍然发送") })
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("a cancelled send went out")
	}
}

// Leaving the drafts view drops the warnings dialog: back there, it is gone.
func TestDraftPaneSendWarningLeft(t *testing.T) {
	h, _ := draftsHarness(t, "Draft hello")
	h.env.InstallPlugin(t, "send-warn")
	h.click("Draft hello")
	h.click("发送")
	h.see("仍然发送")
	drafts := h.app.route
	h.post(func() { h.navigate(Route{Page: PageMail, View: core.View{Unified: "inbox"}}) })
	h.drain()
	h.tt.Frame()
	h.post(func() { h.navigate(drafts) })
	h.click("Draft hello")
	h.see("继续编辑")
	if h.tt.HasText("仍然发送") {
		t.Fatal("the warnings dialog came back")
	}
}

func TestDraftPaneSendBlocked(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.env.InstallPlugin(t, "send-block")
	h.click("Draft hello")
	h.click("发送")
	h.see("阻止了发送")
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("a blocked draft was sent")
	}
}

// A draft saved elsewhere since the pane loaded is not sent.
func TestDraftPaneSendStaleReloads(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	d := ds[0]
	d.Subject = "Edited elsewhere"
	if _, err := h.env.Svc.SaveDraft(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	h.click("发送")
	h.see("Edited elsewhere")
	if _, err := h.env.Svc.GetDraft(context.Background(), d.ID); err != nil {
		t.Fatal("a stale draft was sent")
	}
}

func TestDraftPaneSendDisabledWhileEditing(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.plat.setComposeOpen(ds[0].ID, true)
	h.app.ComposeWindowsChanged()
	live.Bump()
	h.click("Draft hello")
	h.see("正在撰写窗口里编辑，先在那里发送")
	h.click("正在撰写窗口里编辑，先在那里发送")
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("sent while a compose window has it")
	}
}

// A window opened after the pane was drawn still refuses the send.
func TestDraftPaneSendRechecksAtClick(t *testing.T) {
	h, ds := draftsHarness(t, "Draft hello")
	h.click("Draft hello")
	h.plat.setComposeOpen(ds[0].ID, true) // no ComposeWindowsChanged: the pane is stale
	h.click("发送")
	h.see("编辑中") // the refused click refreshed the pane
	if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
		t.Fatal("sent while a compose window has it")
	}
}

// A draft Wit changed (edit_draft's drafts.changed, with the draft) reaches
// the compose window open on it; another drafts.changed tells none.
func TestDraftChangedReachesItsWindow(t *testing.T) {
	h := newHarness(t)
	h.env.Svc.Publish(events.Event{Type: events.DraftsChanged})
	h.env.Svc.Publish(events.Event{Type: events.DraftsChanged, DraftID: 42})
	// the bus keeps its order: once 42 is told, the one before it was handled
	h.until("the platform told", func() bool { return slices.Contains(h.plat.Calls(), "DraftChanged 42") })
	for _, c := range h.plat.Calls() {
		if strings.HasPrefix(c, "DraftChanged") && c != "DraftChanged 42" {
			t.Errorf("told %q for a drafts.changed naming no draft", c)
		}
	}
}

// emptyWhole checks that the empty state text has a size, not collapsed at the list's
// edge, and keeps its place through the list's later reads (#1160).
func (h *harness) emptyWhole(text string, read func()) {
	h.t.Helper()
	h.see(text)
	h.tt.Frame()
	first, ok := h.tt.Find(text)
	if !ok || first.W < 1 || first.H < 1 {
		h.t.Fatalf("%s at %+v, want it whole", text, first)
	}
	for range 2 {
		h.post(read)
		h.advance(refreshEvery)
		h.see(text)
		h.tt.Frame()
		if b, _ := h.tt.Find(text); b != first {
			h.t.Fatalf("%s at %+v after a read, want it still at %+v", text, b, first)
		}
	}
}

func TestDraftsEmptyStaysWhole(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	if err := h.env.IMAP(accs[0].ID).User.Create("Drafts", nil); err != nil {
		t.Fatal(err)
	}
	h.syncNow(accs[0])
	h.navigate(Route{Page: PageMail, View: core.View{FolderID: h.folderOf(accs[0], "drafts").ID}})
	h.emptyWhole(i18n.T("mail.empty"), func() { h.app.mail.reload() })
	if h.tt.HasText("服务器上的草稿") {
		t.Fatal("server drafts section shown when there are no foreign server drafts")
	}
}

func TestForeignServerDraftsShownInDraftsView(t *testing.T) {
	h, accs := mailHarness(t, nil, "alice@example.com")
	im := h.env.IMAP(accs[0].ID)
	if err := im.User.Create("Drafts", nil); err != nil {
		t.Fatal(err)
	}
	h.put(accs[0], "Drafts", []byte("Message-ID: <gmail-draft@x>\r\nFrom: alice@example.com\r\nTo: Bob <bob@example.com>\r\nSubject: Remote draft\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello from Gmail\r\n"))
	h.syncNow(accs[0])
	h.navigate(Route{Page: PageMail, View: core.View{FolderID: h.folderOf(accs[0], "drafts").ID}})
	h.see("服务器上的草稿")
	h.see("Remote draft")
	if h.tt.HasText(i18n.T("mail.empty")) {
		t.Fatal("empty state shown with a foreign server draft")
	}
	h.click("Remote draft")
	h.see("编辑草稿")
	h.click("编辑草稿")
	var id int64
	h.until("a compose window", func() bool {
		var ok bool
		id, ok = h.lastCompose()
		return ok
	})
	d, err := h.env.Svc.GetDraft(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Subject != "Remote draft" {
		t.Fatalf("adopted draft subject = %q, want Remote draft", d.Subject)
	}
}

func TestDraftMultiSelectBulkDelete(t *testing.T) {
	t.Run("keyboard_backspace_and_subtitle", func(t *testing.T) {
		h, ds := draftsHarness(t, "Draft one", "Draft two", "Draft three")
		var told MenuState
		h.app.OnMenuState(func(s MenuState) { told = s })
		// List is sorted newest first: Draft three, Draft two, Draft one.
		h.click("Draft three")
		h.tt.Key(ui.Shift, ui.KeyDown)
		h.until("two drafts selected", func() bool {
			_, sub := h.app.mail.Title()
			return h.app.mail.selectedCount() == 2 && sub == i18n.Tf("mail.selected_count", 2) && told.Chosen == 2 && told.Can[MenuDelete]
		})
		h.tt.Key(0, ui.KeyBackspace)
		h.until("two drafts deleted, one remains", func() bool {
			return !h.tt.HasText("Draft three") && !h.tt.HasText("Draft two") && h.tt.HasText("Draft one")
		})
		h.called(fmt.Sprint("DraftDeleted ", ds[2].ID))
		h.called(fmt.Sprint("DraftDeleted ", ds[1].ID))
		if _, err := h.env.Svc.GetDraft(context.Background(), ds[0].ID); err != nil {
			t.Fatalf("unselected draft was deleted: %v", err)
		}
	})

	t.Run("context_menu_selected_and_unselected", func(t *testing.T) {
		h, _ := draftsHarness(t, "Draft one", "Draft two", "Draft three")
		h.click("Draft three")
		h.tt.Key(ui.Shift, ui.KeyDown)
		h.until("two selected", func() bool { return h.app.mail.selectedCount() == 2 })

		// Right-clicking an unselected draft deletes only that draft.
		if err := h.tt.RightClick("Draft one"); err != nil {
			t.Fatal(err)
		}
		if err := h.tt.ChooseMenuItem(i18n.T("mail.draft.delete")); err != nil {
			t.Fatalf("%v; menu %q", err, h.tt.Menu())
		}
		h.until("only unselected draft deleted", func() bool {
			return !h.tt.HasText("Draft one") && h.tt.HasText("Draft two") && h.tt.HasText("Draft three")
		})

		// Selecting all remaining drafts and right-clicking one deletes both.
		h.click("Draft three")
		h.tt.Key(ui.Cmd, ui.KeyA)
		h.until("remaining two selected", func() bool { return h.app.mail.selectedCount() == 2 })
		if err := h.tt.RightClick("Draft two"); err != nil {
			t.Fatal(err)
		}
		if err := h.tt.ChooseMenuItem(i18n.T("mail.draft.delete")); err != nil {
			t.Fatalf("%v; menu %q", err, h.tt.Menu())
		}
		h.until("all drafts deleted", func() bool {
			return !h.tt.HasText("Draft two") && !h.tt.HasText("Draft three") && len(h.app.mail.drafts) == 0
		})
	})

	t.Run("draft_bar_delete_button_and_menu_command", func(t *testing.T) {
		h, _ := draftsHarness(t, "Draft one", "Draft two", "Draft three", "Draft four")
		h.click("Draft four")
		h.tt.Key(ui.Shift, ui.KeyDown)
		h.until("two selected", func() bool { return h.app.mail.selectedCount() == 2 })
		h.click(i18n.T("mail.draft.delete"))
		h.until("top two deleted via draft bar", func() bool {
			return !h.tt.HasText("Draft four") && !h.tt.HasText("Draft three") && h.tt.HasText("Draft two") && h.tt.HasText("Draft one")
		})

		// Remaining two deleted via MenuDelete command, unless the view editor covers Drafts.
		h.click("Draft two")
		h.tt.Key(ui.Cmd, ui.KeyA)
		h.until("remaining two selected", func() bool { return h.app.mail.selectedCount() == 2 })
		h.post(func() { h.app.mail.viewEdit = &viewEditor{p: h.app.mail} })
		h.tt.Frame()
		h.app.RunMenuCommand(MenuDelete)
		h.drain()
		h.tt.Frame()
		if len(h.app.mail.drafts) != 2 {
			t.Fatalf("MenuDelete ran while view editor was open: %d drafts left", len(h.app.mail.drafts))
		}
		h.post(func() { h.app.mail.viewEdit = nil })
		h.tt.Frame()
		h.app.RunMenuCommand(MenuDelete)
		h.until("remaining two deleted via menu", func() bool {
			return len(h.app.mail.drafts) == 0
		})
	})

	t.Run("with_foreign_server_drafts", func(t *testing.T) {
		h, accs := mailHarness(t, nil, "alice@example.com")
		im := h.env.IMAP(accs[0].ID)
		if err := im.User.Create("Drafts", nil); err != nil {
			t.Fatal(err)
		}
		h.put(accs[0], "Drafts", []byte("Message-ID: <remote-draft@x>\r\nFrom: alice@example.com\r\nTo: Bob <bob@example.com>\r\nSubject: Remote draft\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nRemote body\r\n"))
		h.syncNow(accs[0])
		for _, subj := range []string{"Local one", "Local two"} {
			d, err := h.env.Svc.NewDraft(context.Background(), accs[0].ID, "new", 0)
			if err != nil {
				t.Fatal(err)
			}
			d.Subject, d.To, d.HTML = subj, []string{"bob@example.com"}, "<p>"+subj+"</p>"
			if _, err = h.env.Svc.SaveDraft(context.Background(), d); err != nil {
				t.Fatal(err)
			}
		}
		h.navigate(Route{Page: PageMail, View: core.View{FolderID: h.folderOf(accs[0], "drafts").ID}})
		h.see("服务器上的草稿")
		h.see("Local two")
		h.click("Remote draft")
		h.until("remote draft selected", func() bool { return h.app.mail.serverDraftSel != 0 })
		h.click("Local two")
		h.until("local draft cleared remote selection", func() bool { return h.app.mail.serverDraftSel == 0 })
		h.tt.Key(ui.Shift, ui.KeyDown)
		h.until("two local drafts selected", func() bool { return h.app.mail.selectedCount() == 2 })
		h.tt.Key(0, ui.KeyBackspace)
		h.until("both local drafts deleted while remote draft stays", func() bool {
			return len(h.app.mail.drafts) == 0 && !h.tt.HasText("Local one") && !h.tt.HasText("Local two") && h.tt.HasText("Remote draft")
		})
	})
}
