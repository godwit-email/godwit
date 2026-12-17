package app

import (
	"context"
	"slices"
	"testing"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/internal/live"
)

func (h *harness) calendarSources() []core.CalendarSource {
	h.t.Helper()
	srcs, err := h.env.Svc.ListCalendarSources(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return srcs
}

const workEvent = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:review@example.com\r\nDTSTART:20991201T100000Z\r\nDTEND:20991201T110000Z\r\nSUMMARY:Review\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

// The iCloud account's page turns its calendars on with the account's
// password, lists them with their colours and show switches, and turns
// them off again.
func TestSettingsAccountLinksCalendars(t *testing.T) {
	var acc core.Account
	h := newHarnessWith(t, []coretest.Option{coretest.WithoutAutoSync()}, func(e *coretest.Env) { acc = addICloud(t, e) })
	h.until("initial load", func() bool { return h.app.loaded })
	srv := h.env.StartCalDAV(t, "alice")
	srv.PutCalendar(coretest.CalDAVCalendar{ID: "home", Name: "Home", Color: "#FF2968FF", Order: 1})
	srv.PutCalendar(coretest.CalDAVCalendar{ID: "work", Name: "Work", Color: "#1BADF8FF", Order: 2})
	srv.PutEvent("work", "review.ics", workEvent)
	core.SetCalendarPresetURLForTest(t, core.PresetICloud, srv.URL())

	h.openSettings(accountRoute(acc.ID))
	h.see("同步 iCloud 日历")
	if h.tt.HasText("日历同步") {
		t.Fatal("sync row shown before the calendars are on")
	}
	h.click("同步 iCloud 日历")
	h.until("linked with the account's password", func() bool {
		srcs := h.calendarSources()
		return len(srcs) == 1 && srcs[0].Account == acc.ID && srcs[0].Status == core.CalendarStatusOK && len(srcs[0].Calendars) == 2
	})
	h.see("2 个日历 · 用这个账户的登录读取，只读，不写回 iCloud")
	h.see("日历同步")
	h.see("Home")
	h.see("Work")
	h.see("邮件 · 日历") // the sidebar row
	if h.tt.HasText("缺少日历？") {
		t.Fatal("iCloud shows Google's sync settings row")
	}

	h.click("显示日历「Work」")
	h.until("Work hidden", func() bool {
		cals := h.calendarSources()[0].Calendars
		i := slices.IndexFunc(cals, func(c core.Calendar) bool { return c.Name == "Work" })
		return i >= 0 && !cals[i].Shown
	})

	before := len(srv.Requests())
	h.click("立即同步「iCloud」的日历")
	h.until("synced again", func() bool { return len(srv.Requests()) > before })
	if n := srv.Writes(); n != 0 {
		t.Fatalf("%d writes reached the CalDAV server", n)
	}

	h.click("同步 iCloud 日历")
	h.until("turned off", func() bool { return len(h.calendarSources()) == 0 && !h.tt.HasText("日历同步") })
}

// 添加账户's CalDAV 日历 adds a calendar account with no mail account,
// with its own page in the accounts list; Sync All syncs it too.
func TestSettingsStandaloneCalendars(t *testing.T) {
	h, _ := withAccount(t)
	srv := h.env.StartCalDAV(t, "alice")
	srv.PutCalendar(coretest.CalDAVCalendar{ID: "family", Name: "Family", Color: "#63DA38"})
	srv.PutEvent("family", "review.ics", workEvent)

	h.openSettings("general")
	h.app.openAddAccount()
	live.Bump()
	h.click("CalDAV 日历")
	h.see("添加 CalDAV 日历")
	h.post(func() { h.app.pages[PageSettings].(*settingsPage).calendars.preset = core.PresetCustom })
	h.fill("CalDAV 服务器地址", srv.URL())
	h.fill("用户名", "alice")
	h.fill("密码", "secret")
	h.fill("显示名称（可选）", "家里")
	h.click("连接")
	h.until("its page", func() bool {
		srcs := h.calendarSources()
		return len(srcs) == 1 && srcs[0].Account == 0 && h.app.route.Settings == calendarSourceRoute(srcs[0].ID)
	})
	id := h.calendarSources()[0].ID
	h.until("synced", func() bool {
		s := h.calendarSources()[0]
		return s.Status == core.CalendarStatusOK && len(s.Calendars) == 1
	})
	h.see("侧栏显示名称")
	h.see("日历 · 127.0.0.1")
	h.see("Family")

	h.fillRow("侧栏显示名称", "家庭")
	h.until("renamed", func() bool { return h.calendarSources()[0].Name == "家庭" })

	before := len(srv.Requests())
	h.post(h.app.SyncAll) // ⌘R
	h.until("Sync All reached the calendars", func() bool { return len(srv.Requests()) > before })

	srv.SetBasicAuth("alice", "rotated")
	h.click("立即同步「家庭」的日历")
	h.until("the sidebar's action badge", func() bool { _, ok := h.tt.Find("需要处理"); return ok })
	h.see("需要更新凭据")

	h.click("移除日历账户「家庭」")
	h.see("移除日历账户「家庭」？")
	h.click("删除")
	h.until("removed, back to an account", func() bool {
		return len(h.calendarSources()) == 0 && h.app.route.Settings != calendarSourceRoute(id)
	})
	if n := srv.Writes(); n != 0 {
		t.Fatalf("%d writes reached the CalDAV server", n)
	}
}

// A calendar's colour dot sits inside the card's row inset, beside its name,
// where the other rows' labels start: not on the card's edge.
func TestSettingsCalendarDotInsideRow(t *testing.T) {
	var acc core.Account
	h := newHarnessWith(t, []coretest.Option{coretest.WithoutAutoSync()}, func(e *coretest.Env) { acc = addICloud(t, e) })
	h.until("initial load", func() bool { return h.app.loaded })
	srv := h.env.StartCalDAV(t, "alice")
	srv.PutCalendar(coretest.CalDAVCalendar{ID: "home", Name: "Home", Color: "#FF2968FF", Order: 1})
	core.SetCalendarPresetURLForTest(t, core.PresetICloud, srv.URL())
	// Tall enough that the row is on screen whatever the fonts: Linux CI lays
	// the page out lower than macOS, which put it below an 820-high window.
	h.resize(1280, 1200)
	h.openSettings(accountRoute(acc.ID))
	h.click("同步 iCloud 日历")
	h.until("linked", func() bool { srcs := h.calendarSources(); return len(srcs) == 1 && len(srcs[0].Calendars) == 1 })
	h.see("Home")
	name, ok := h.tt.Find("Home")
	if !ok {
		t.Fatal("no Home row")
	}
	sync, ok := h.tt.Find("日历同步")
	if !ok {
		t.Fatal("no sync row")
	}
	img := h.tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	y := int((name.Y + name.H/2) * scale)
	dot := float32(-1)
	for x := 0; x < int(name.X*scale); x++ {
		r, g, b, _ := img.At(x, y).RGBA()
		if r>>8 > 200 && g>>8 < 100 && b>>8 > 60 && b>>8 < 150 { // #FF2968
			dot = float32(x) / scale
			break
		}
	}
	if dot < 0 {
		t.Fatalf("no colour dot left of the name at y=%d", y)
	}
	if dot < sync.X-1 {
		t.Fatalf("dot at x=%.0f, left of the rows' inset at x=%.0f", dot, sync.X)
	}
}
