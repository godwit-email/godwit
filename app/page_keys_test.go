package app

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/i18n"
)

// ⌘1, ⌘2 … open the pages of the switch atop the sidebars, in its order
// (switchPages), as their tabs do, from settings too; the page that shows
// already stays as it is (⌘1 keeps the folder open).
func TestPageKeys(t *testing.T) {
	h, _ := withAccount(t)
	page := func(desc string, want Page) {
		t.Helper()
		h.until(desc, func() bool { return h.app.route.Page == want })
	}
	// Each page's key, from the last to the first: each is a page other than
	// the one that shows, however many pages the switch has.
	for i := len(switchPages) - 1; i >= 0; i-- {
		h.tt.Key(ui.Cmd, pageDigits[i])
		page(fmt.Sprintf("⌘%d", i+1), switchPages[i].route.Page)
	}
	// Today's pages: ⌘1 Mail, ⌘2 Contacts, ⌘3 Wit.
	h.tt.Key(ui.Cmd, ui.Key2)
	page("⌘2: Contacts", PageContacts)
	h.tt.Key(ui.Cmd, ui.Key3)
	page("⌘3: Wit", PageWit)
	h.tt.Key(ui.Cmd, ui.Key1)
	page("⌘1: Mail", PageMail)
	if got := h.app.route.View; got != (core.View{Unified: "inbox"}) {
		t.Errorf("⌘1 opened %+v, want the inbox as the Mail tab does", got)
	}

	sent := Route{Page: PageMail, View: core.View{Unified: "sent"}}
	h.navigate(sent)
	h.tt.Key(ui.Cmd, ui.Key1)
	h.tt.Frame()
	h.drain()
	if h.app.route != sent {
		t.Errorf("⌘1 on Mail went to %+v, want it to stay at %+v", h.app.route, sent)
	}

	h.app.OpenSettings()
	h.tt.Frame()
	page("settings", PageSettings)
	h.tt.Key(ui.Cmd, ui.Key2)
	page("⌘2 from settings: Contacts", PageContacts)

	// A key past the switch's last page does nothing.
	h.tt.Key(ui.Cmd, ui.Key9)
	h.tt.Frame()
	h.drain()
	if h.app.route.Page != PageContacts {
		t.Errorf("⌘9 went to %+v", h.app.route)
	}

	// The menus' items (OpenPage) do the same.
	h.post(func() { h.app.OpenPage(2) })
	page("OpenPage(2): Wit", PageWit)
	h.post(func() { h.app.OpenPage(0) })
	page("OpenPage(0): Mail", PageMail)
	if got := h.app.route.View; got != (core.View{Unified: "inbox"}) {
		t.Errorf("OpenPage(0) opened %+v, want the inbox", got)
	}
}

// The first run has no pages to open: onboarding stays, whether by the keys
// or from a menu.
func TestPageKeysNotInOnboarding(t *testing.T) {
	h := startedIdle(t)
	h.tt.Frame()
	if h.app.route.Page != PageOnboarding {
		t.Fatalf("route %+v", h.app.route)
	}
	for _, d := range pageDigits {
		h.tt.Key(ui.Cmd, d)
	}
	h.post(func() { h.app.OpenPage(1) })
	h.tt.Frame()
	h.drain()
	if h.app.route.Page != PageOnboarding {
		t.Errorf("the page keys left onboarding for %+v", h.app.route)
	}
}

// The menus list the switch's pages with the keys of the window: each item
// carries its page's key as its accelerator, so the menu shows it.
func TestPageItems(t *testing.T) {
	if len(switchPages) > len(pageDigits) {
		t.Fatalf("%d pages in the switch, only %d keys", len(switchPages), len(pageDigits))
	}
	items := PageItems()
	if len(items) != len(switchPages) {
		t.Fatalf("%d menu items for %d pages", len(items), len(switchPages))
	}
	for i, it := range items {
		k, ok := pageKey(i)
		if !ok || it.Accelerator != k.Accelerator() || it.Name != i18n.T(switchPages[i].name) {
			t.Errorf("item %d is %+v, want %q with %q", i, it, i18n.T(switchPages[i].name), k.Accelerator())
		}
		if got, err := ui.ParseKeyShortcut(it.Accelerator); err != nil || got != (ui.KeyShortcut{Mods: ui.Cmd, Key: pageDigits[i]}) {
			t.Errorf("item %d's accelerator %q reads back as %+v, %v", i, it.Accelerator, got, err)
		}
	}
	if items[0].Accelerator == items[1].Accelerator {
		t.Errorf("the first two pages share %q", items[0].Accelerator)
	}
	if _, ok := pageKey(len(pageDigits)); ok {
		t.Error("a tenth page has a key")
	}
}
