package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/live"
	"github.com/godwit-email/godwit/internal/theme"
)

// calView is what the calendar page shows of its days.
type calView uint8

const (
	calDay calView = iota
	calWeek
	calMonth
	calSchedule
)

// calScheduleDays is how many days a page of the schedule lists.
const calScheduleDays = 28

// OpenCalendar prefixes the event id that App.Open shows on the calendar
// page, with its card open: the tray's next meeting.
const OpenCalendar = "calendar:"

// calendarPage is the read-only calendar (ADR 0059): a day, a week, a month
// or a schedule of the shown calendars' events, beside the mini month and
// the calendars' checkboxes. Its state is its own signals, not the App's:
// reading the calendar makes nothing of the mail anew, nor the other way.
type calendarPage struct {
	a      *App
	view   *ui.Signal[calView]
	anchor *ui.Signal[time.Time] // a midnight: the day shown, or one of the week's, month's or schedule's first
	mini   *ui.Signal[time.Time] // the mini month's day, following anchor
	now    *ui.Signal[time.Time] // the App's clock, a minute at a time while the page shows
	openEv *ui.Signal[int64]     // an event whose card opens once it shows (OpenCalendar); 0 none

	mineOpen, otherOpen *ui.Signal[bool] // the sidebar's groups' folds
}

var _ pageView = (*calendarPage)(nil)

func newCalendarPage(a *App) *calendarPage {
	now := a.clock.Now()
	today := day0(now)
	return &calendarPage{a: a, view: ui.NewSignal(calMonth), anchor: ui.NewSignal(today), mini: ui.NewSignal(today), now: ui.NewSignal(now),
		openEv: ui.NewSignal(int64(0)), mineOpen: ui.NewSignal(true), otherOpen: ui.NewSignal(true)}
}

func (a *App) calendar() *calendarPage { return a.pages[PageCalendar].(*calendarPage) }

func (p *calendarPage) Title() (string, string) { return i18n.T("shell.nav.calendar"), "" }

// refresh follows a navigation to the page and the App's refreshes: the
// clock moves on, and what changed reads again (CalendarsChanged comes to
// the store apart, onEvent).
func (p *calendarPage) refresh([]events.Event) {
	p.now.Set(p.a.clock.Now())
	p.a.cal.readCalendars()
}

// calFirstWeekday is the day the calendar's weeks start on: the window's
// regional formats', as its mini month's, else the interface language's.
func calFirstWeekday() time.Weekday {
	if r := ui.Current().Region().Peek(); r.Locale != "" {
		return r.FirstWeekday
	}
	return i18n.FirstWeekday()
}

// span is the days view shows around anchor: from its first midnight to
// the one after its last.
func span(v calView, anchor time.Time, first time.Weekday) (from, to time.Time) {
	switch v {
	case calDay:
		return anchor, addDays(anchor, 1)
	case calWeek:
		from = weekStart(anchor, first)
		return from, addDays(from, 7)
	case calSchedule:
		return anchor, addDays(anchor, calScheduleDays)
	}
	from, rows := monthGrid(monthOf(anchor), first)
	return from, addDays(from, 7*rows)
}

// monthGrid is the first day of month's grid and its weeks: from the week
// of its first day to that of its last, 4 to 6 of them.
func monthGrid(month time.Time, first time.Weekday) (start time.Time, rows int) {
	start = weekStart(month, first)
	last := addDays(month.AddDate(0, 1, 0), -1)
	return start, daysBetween(start, last)/7 + 1
}

// step is anchor moved n of v's pages on: months, weeks, days or the
// schedule's days. A month keeps the day, the last one of a shorter month.
func step(v calView, anchor time.Time, n int) time.Time {
	switch v {
	case calDay:
		return addDays(anchor, n)
	case calWeek:
		return addDays(anchor, 7*n)
	case calSchedule:
		return addDays(anchor, calScheduleDays*n)
	}
	m := monthOf(anchor).AddDate(0, n, 0)
	last := m.AddDate(0, 1, -1).Day()
	return time.Date(m.Year(), m.Month(), min(anchor.Day(), last), 0, 0, 0, 0, anchor.Location())
}

// periodTitle names what v shows of anchor: "December 2026", "Dec 7 –
// 13, 2026", "Thursday, December 10, 2026".
func periodTitle(v calView, anchor time.Time, first time.Weekday) string {
	switch v {
	case calDay:
		return i18n.FormatSkeleton(anchor, "yMMMMEEEEd")
	case calWeek, calSchedule:
		from, to := span(v, anchor, first)
		return i18n.FormatDateSpan(from, addDays(to, -1), "yMMMd")
	}
	return i18n.FormatSkeleton(anchor, "yMMMM")
}

// goTo shows day d (a midnight), in the view shown.
func (p *calendarPage) goTo(d time.Time) { p.anchor.Set(day0(d)) }

// move pages the view n pages on (‹ ›, J and K).
func (p *calendarPage) move(n int) { p.anchor.Set(step(p.view.Peek(), p.anchor.Peek(), n)) }

// today shows today, in the view shown.
func (p *calendarPage) today() {
	p.now.Set(p.a.clock.Now())
	p.goTo(p.now.Peek())
}

// show switches to view v, on the same day.
func (p *calendarPage) show(v calView) { p.view.Set(v) }

// openDay shows day d alone (a click on a day's number).
func (p *calendarPage) openDay(d time.Time) {
	p.goTo(d)
	p.view.Set(calDay)
}

// openEvent shows event id's day on the calendar page, with its card open
// (OpenCalendar).
func (a *App) openEvent(id int64) {
	a.navigate(Route{Page: PageCalendar})
	p := a.calendar()
	go func() {
		ev, err := a.svc.GetCalendarEvent(a.ctx, id)
		a.postQuiet(func() {
			if err != nil {
				a.toastErr(err)
				live.Bump()
				return
			}
			first, _ := evDays(ev.CalendarEvent, time.Local)
			if !ev.AllDay {
				first = day0(ev.Start.In(time.Local))
			}
			p.goTo(first)
			if p.view.Peek() == calSchedule {
				p.view.Set(calWeek)
			}
			p.openEv.Set(id)
		})
	}()
}

// keys are the page's: T today, J and K or the arrows a page on and back,
// D, W, M and A (agenda) the views. A text field with the focus takes them
// itself, as the palette and a dialog do.
func (p *calendarPage) keys() {
	a := p.a
	free := func() bool { return a.route.Page == PageCalendar && !a.palette.open && !kit.DialogShown() }
	key := func(k ui.Key, fn func()) {
		ui.Shortcut(0, k, func() {
			if free() {
				fn()
			}
		})
	}
	key(ui.KeyT, p.today)
	for _, k := range []ui.Key{ui.KeyJ, ui.KeyRight} {
		key(k, func() { p.move(1) })
	}
	for _, k := range []ui.Key{ui.KeyK, ui.KeyLeft} {
		key(k, func() { p.move(-1) })
	}
	for k, v := range map[ui.Key]calView{ui.KeyD: calDay, ui.KeyW: calWeek, ui.KeyM: calMonth, ui.KeyA: calSchedule} {
		key(k, func() { p.show(v) })
	}
}

// topBar is the page's part of the top bar: Today, the arrows and what
// the view shows, then the views.
func (p *calendarPage) topBar() {
	c := ui.Current()
	th := ui.Untrack(c.Theme)
	t := theme.Of()
	first := calFirstWeekday()
	ui.Row().Style(s.Align(s.Center), s.Gap(th.Space(1)), s.MinWidth(0), s.Shrink(titleShrink), s.Padding(0, 0, 0, th.Space(1))).Children(func() {
		kit.Button(i18n.T("calendar.today"), kit.ButtonOpts{Variant: kit.Outline, Size: kit.SizeSm, Flat: true}).OnClick(p.today).Style(s.Margin(0, th.Space(1), 0, 0))
		prev := kit.IconButton("chevron-left", i18n.T("calendar.prev"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(func() { p.move(-1) })
		kit.Tooltip(prev, i18n.T("calendar.prev"))
		next := kit.IconButton("chevron-right", i18n.T("calendar.next"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(func() { p.move(1) })
		kit.Tooltip(next, i18n.T("calendar.next"))
		title := func() string { return periodTitle(p.view.Get(), p.anchor.Get(), first) }
		kit.Text(title, t.Text.Base).Style(s.FontWeight(600), s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.Margin(0, 0, 0, th.Space(1))).Role(ui.RoleHeading)
	})
	ui.Spacer()
	sel := ui.NewSignal(int(p.view.Peek()))
	ui.Watch(func() int { return int(p.view.Get()) }, func(v, _ int) { sel.Set(v) })
	kit.Tabs(sel, kit.TabsOpts{}, kit.TabLabels(i18n.T("calendar.view.day"), i18n.T("calendar.view.week"), i18n.T("calendar.view.month"), i18n.T("calendar.view.schedule"))).
		OnChange(func() { p.show(calView(sel.Peek())) }).Label(i18n.T("calendar.view"))
}

// Sidebar is the mini month, then the user's calendars and the others,
// each with its checkbox.
func (p *calendarPage) Sidebar() {
	c := ui.Current()
	a, st := p.a, p.a.cal
	th := ui.Untrack(c.Theme)
	a.sidebarHead()
	ui.Watch(p.anchor.Get, func(d, _ time.Time) { p.mini.Set(d) })
	a.sidebarScroll(func() {
		ui.Row().Style(s.Justify(s.Center), s.Padding(0, 0, th.Space(3), 0)).Children(func() {
			ui.Calendar(p.mini).Browse().OnChoose(func(d time.Time) { p.goTo(d) }).Label(i18n.T("calendar.mini"))
		})
		ui.DynamicOn(func() string { st.ver.Get(); return calendarsKey(st.cals) + strconv.FormatBool(st.hasGoogle()) }, func(string) {
			var mine, other []core.Calendar
			for _, cal := range st.cals {
				if cal.Mine {
					mine = append(mine, cal)
				} else {
					other = append(other, cal)
				}
			}
			group := func(title string, open *ui.Signal[bool], cals []core.Calendar, foot func()) {
				if len(cals) == 0 && foot == nil {
					return
				}
				kit.SidebarItem(kit.SidebarItemOpts{Muted: true, Open: open, Title: func() {
					ui.Text(title).Style(s.SingleLine(true))
				}, Group: func() {
					for _, cal := range cals {
						p.calendarRow(cal)
					}
					if foot != nil {
						foot()
					}
				}}).Label(title)
			}
			group(i18n.T("calendar.mine"), p.mineOpen, mine, nil)
			var syncSelect func()
			if st.hasGoogle() { // Google serves a shared calendar only once it is ticked there
				syncSelect = p.googleSyncSelect
			}
			group(i18n.T("calendar.other"), p.otherOpen, other, syncSelect)
		})
	})
}

// googleSyncSelect is the way to Google's sync settings under the other
// calendars: a calendar shared with the user shows only once ticked there.
func (p *calendarPage) googleSyncSelect() {
	c := ui.Current()
	a, th := p.a, ui.Untrack(c.Theme)
	b := kit.Button(i18n.T("settings.calendars.google.shared.open"), kit.ButtonOpts{Variant: kit.Link, Size: kit.SizeSm}).
		Style(s.Margin(th.Space(1), 0, 0, th.Space(2)), s.Justify(s.Start)).OnClick(func() {
		defer live.Bump()
		a.do(func(context.Context) error { return a.plat.OpenURL(googleSyncSelect) }, a.toastErr)
	})
	kit.Tooltip(b, i18n.T("settings.calendars.google.shared")+" "+i18n.T("settings.calendars.google.shared.desc"))
}

// calendarsKey tells the calendars' rows apart: they are made anew as one
// comes, goes or is renamed, not as a checkbox turns.
func calendarsKey(cals []core.Calendar) string {
	var b strings.Builder
	for _, c := range cals {
		b.WriteString(strconv.FormatInt(c.ID, 10) + "\x00" + c.Name + "\x00" + c.Color + "\x00" + strconv.FormatBool(c.Mine) + "\x01")
	}
	return b.String()
}

// calendarRow is a calendar's checkbox in its color, by its name: on, its
// events show.
func (p *calendarPage) calendarRow(cal core.Calendar) {
	st := p.a.cal
	t := theme.Of()
	color := theme.CalendarColor(cal.Color, cal.ID)
	on := ui.NewSignal(cal.Shown)
	ui.Watch(func() bool { st.ver.Get(); return st.shown(cal.ID) }, func(v, _ bool) { on.Set(v) })
	ui.Watch(on.Get, func(v, _ bool) { st.setShown(cal.ID, v) })
	row := kit.SidebarCheck(on, color, t.EventInk(color), func() {
		ui.Text(cal.Name).Style(s.SingleLine(true), s.Grow(1), s.Shrink(1), s.MinWidth(0))
	}).Label(cal.Name)
	kit.Tooltip(row, cal.Name)
}

// Content is the view in a panel: the days, or what to do without
// calendars.
func (p *calendarPage) Content() {
	a, st := p.a, p.a.cal
	st.use()
	a.minuteInto(p.now)
	p.keys()
	first := calFirstWeekday()
	type want struct {
		v      calView
		anchor time.Time
		ver    uint64
	}
	ui.Watch(func() want { return want{p.view.Get(), p.anchor.Get(), st.ver.Get()} }, func(w, _ want) {
		from, to := span(w.v, w.anchor, first)
		st.need(from, to)
		if !st.loading(from, to) { // then the pages either side, for ‹ and ›
			for _, n := range []int{-1, 1} {
				st.need(span(w.v, step(w.v, w.anchor, n), first))
			}
		}
	})
	ui.Watch(func() time.Time { return day0(p.now.Get()) }, func(d, prev time.Time) {
		if !prev.IsZero() && !d.Equal(prev) {
			st.newDay()
			st.changed()
		}
	})
	kit.Panel(panelRadius()).Style(s.Grow(1)).Children(func() {
		ui.DynamicOn(func() int {
			st.ver.Get()
			switch {
			case !st.hasCalendars() && !st.calsRead:
				return 0 // until they are read: neither the days nor the empty state flash
			case !st.hasCalendars():
				return 1
			}
			return 2
		}, func(state int) {
			switch state {
			case 1:
				a.calendarEmpty()
			case 2:
				a.calendarBanner()
				ui.DynamicOn(p.view.Get, func(v calView) {
					switch v {
					case calMonth:
						p.monthView(first)
					case calWeek:
						p.gridView(7, first)
					case calDay:
						p.gridView(1, first)
					case calSchedule:
						p.scheduleView()
					}
				})
			}
		})
	})
}

// calendarEmpty is the calendar without a calendar connected: the way to
// turn one on, in the accounts' settings.
func (a *App) calendarEmpty() {
	ui.Column().Style(s.Grow(1), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
		kit.Empty(kit.EmptyOpts{Icon: "calendar", Title: i18n.T("calendar.empty.title"), Desc: i18n.T("calendar.empty.desc"), Actions: func() {
			kit.EmptyAction(i18n.T("calendar.empty.action"), kit.ButtonOpts{}).OnClick(func() {
				defer live.Bump()
				a.navigate(a.accountSettings(0))
			})
		}})
	})
}

// accountSettings is the route of account id's settings, where its
// calendars are turned on; the first account's for 0.
func (a *App) accountSettings(id int64) Route {
	if id == 0 && len(a.accounts) > 0 {
		id = a.accounts[0].ID
	}
	if id == 0 {
		return Route{Page: PageSettings}
	}
	return Route{Page: PageSettings, Settings: "account:" + strconv.FormatInt(id, 10)}
}

// sourceSettings is the route of a calendar source's settings: its mail
// account's page, or its own for a calendar account with no mail account.
func (a *App) sourceSettings(src core.CalendarSource) Route {
	if src.Account == 0 {
		return Route{Page: PageSettings, Settings: calendarSourceRoute(src.ID)}
	}
	return a.accountSettings(src.Account)
}

// calendarBanner tells of the sources whose last sync failed, over the
// days, with the way to their settings.
func (a *App) calendarBanner() {
	c := ui.Current()
	st, th := a.cal, ui.Untrack(c.Theme)
	ui.DynamicOn(func() string {
		st.ver.Get()
		var names []string
		for _, src := range st.failing() {
			names = append(names, src.Name)
		}
		return strings.Join(names, "\x00")
	}, func(key string) {
		if key == "" {
			return
		}
		failing := st.failing()
		names := strings.Split(key, "\x00")
		ui.Column().Style(s.Padding(th.Space(2), th.Space(2), 0, th.Space(2))).Children(func() {
			kit.Alert(kit.ToneWarning, i18n.Tf("calendar.sync_failed", strings.Join(names, i18n.T("calendar.list_sep"))), func() {
				kit.Button(i18n.T("calendar.sync_failed.settings"), kit.ButtonOpts{Variant: kit.Outline, Size: kit.SizeSm, Tone: kit.ToneWarning}).OnClick(func() {
					defer live.Bump()
					a.navigate(a.sourceSettings(failing[0]))
				})
			}).Style(s.Padding(th.Space(2), th.Space(3)))
		})
	})
}

// minuteInto sets now to the App's clock at each minute's start, for as
// long as the component calling it lasts: the now line, today, "in 25 min".
// It wakes nothing else, and nothing once the component goes.
func (a *App) minuteInto(now *ui.Signal[time.Time]) {
	gone := false
	var stop func() bool
	var arm func()
	arm = func() {
		t := a.clock.Now()
		stop = a.clock.AfterFunc(t.Truncate(time.Minute).Add(time.Minute).Sub(t), func() {
			a.postQuiet(func() {
				if !gone {
					now.Set(a.clock.Now())
					arm()
				}
			})
		})
	}
	now.Set(a.clock.Now())
	arm()
	ui.OnCleanup(func() {
		gone = true
		stop()
	})
}

// weekdayNames are the abbreviated names of the days of the week from
// first on, in capitals as the grids' heads show them.
func weekdayNames(first time.Weekday) [7]string {
	names := i18n.Weekdays()
	var out [7]string
	for i := range out {
		out[i] = strings.ToUpper(names[(int(first)+i)%7])
	}
	return out
}
