package main

import (
	"github.com/egoist/mygo"
	"github.com/godwit-email/godwit/internal/i18n"
)

// 按 ⌘Q 保留在菜单栏 (Settings.QuitToMenuBar, macOS).
//
// Only the app menu's Quit item knows the difference between the user's ⌘Q
// and every other quit, so it is the one place that holds the quit back
// (quitMenuItems, menuQuit). Not OnBeforeQuit: macOS delivers a logout,
// shutdown or restart as the same quit Apple Event as the Dock's Quit, and a
// listener that kept Godwit running would answer it "canceled" and stop the
// user's logout. What reaches OnBeforeQuit stays a quit whatever the setting
// says: the tray's Quit (events.QuitRequested), the session ending, an
// update's relaunch, SIGINT and SIGTERM, the interface leaving after
// hiddenExitAfter, the Dock's Quit.

// quitMenuItems are the app menu's quit entries on macOS: the system's Quit,
// or, with toMenuBar, ⌘Q as Quit to Menu Bar (hide) and ⌥⌘Q as the way to
// quit for real from the keyboard (quit), for a menu bar the notch may cover.
func quitMenuItems(toMenuBar bool, hide, quit func()) []*mygo.MenuItem {
	if !toMenuBar {
		return []*mygo.MenuItem{{Role: mygo.RoleQuit}}
	}
	return []*mygo.MenuItem{
		{Label: i18n.T("shell.quit_to_menu_bar"), Accelerator: "CmdOrCtrl+Q", Click: func(*mygo.MenuItem, *mygo.Window) { hide() }},
		{Label: i18n.T("shell.quit_completely"), Accelerator: "Alt+CmdOrCtrl+Q", Click: func(*mygo.MenuItem, *mygo.Window) { quit() }},
	}
}

// menuQuit is what the app menu's Quit entry does while the menu holds
// Quit to Menu Bar: hide when toMenuBar still says the menu bar can hold
// Godwit (the tray icon may have gone since the menu was built), else quit.
func menuQuit(toMenuBar func() bool, hide, quit func()) func() {
	return func() {
		if toMenuBar() {
			hide()
		} else {
			quit()
		}
	}
}

// quitToMenuBar takes Godwit to the menu bar: every compose window closes
// the way a quit closes them, its page flushing the draft first (a draft
// that cannot be saved asks, and a window the user keeps keeps Godwit as it
// was), then the main window closes as its own close button does
// (mainClose): hidden, off the Dock, the interface leaving after
// hiddenExitAfter. Hiding the compose windows instead would leave their
// drafts in pages nothing shows and keep the interface from ever leaving.
// onUI runs closeMain on the UI thread, which CloseAll's done may not be on.
func quitToMenuBar(windows interface{ CloseAll(done func(ok bool)) }, onUI func(func()), closeMain func()) {
	windows.CloseAll(func(ok bool) {
		if ok {
			onUI(closeMain)
		}
	})
}
