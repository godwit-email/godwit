package app

import (
	"cmp"
	"math"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/live"
	"github.com/godwit-email/godwit/internal/theme"
)

// The calendar beside mail: a panel at the mail page's right, toggled from
// the top bar or with ⇧⌘C, its state and width kept in the settings as the
// other panes' widths are. It reads only today's and tomorrow's events
// (calStore.needSoon) and follows its own signals: the mail list does not
// make it anew, nor it the list.

// calendarPanelWidth is the panel's width: as dragged, else as saved, else
// the default.
func (a *App) calendarPanelWidth() float32 {
	if w := a.calPanelW.Get(); w > 0 {
		return w
	}
	return float32(cmp.Or(a.settings.CalendarPanelWidth, theme.CalendarPanelWidth))
}

// toggleCalendarPanel shows or hides the calendar beside mail.
func (a *App) toggleCalendarPanel() {
	st := a.settings
	st.CalendarPanel = !st.CalendarPanel
	a.changeSettings(st)
}

// calendarToggle is the top bar's button showing and hiding the panel.
func (a *App) calendarToggle() {
	live.On(func() bool { return a.settings.CalendarPanel }, func(open bool) {
		label, icon := i18n.T("calendar.panel.show"), "calendar"
		if open {
			label, icon = i18n.T("calendar.panel.hide"), "calendar-fill"
		}
		b := kit.IconButton(icon, label, kit.ButtonOpts{Variant: kit.Ghost}).OnClick(func() {
			defer live.Bump()
			a.toggleCalendarPanel()
		})
		kit.Tooltip(b, label)
	})
}

// calendarPanelShortcut is ⇧⌘C, toggling the panel while the mail page
// shows.
func (a *App) calendarPanelShortcut() {
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyC, func() {
		if a.palette.open || kit.DialogShown() {
			return
		}
		defer live.Bump()
		a.toggleCalendarPanel()
	})
}

// calendarPanel is the panel: today's date, the next event with the time
// until it and its call to join, then today's events with the now line
// among them and tomorrow's. A click on one opens its card.
func (a *App) calendarPanel() {
	c := ui.Current()
	st := a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	st.use()
	now := ui.NewSignal(a.clock.Now())
	a.minuteInto(now)
	ui.Watch(func() uint64 { return st.ver.Get() }, func(uint64, uint64) { st.needSoon() })
	ui.Watch(func() time.Time { return day0(now.Get()) }, func(d, prev time.Time) {
		if !prev.IsZero() && !d.Equal(prev) {
			st.newDay()
			st.changed()
		}
	})
	width := live.F(a.calendarPanelWidth)
	ui.Row().Style(s.NoShrink(true), s.Align(s.Stretch)).Children(func() {
		kit.ResizeGrip(width, kit.ResizerOpts{Gap: th.Space(2), Label: i18n.T("calendar.panel.resize"),
			OnMove: func(d float32) {
				a.calPanelW.Set(min(max(ui.Untrack(width)-d, theme.CalendarPanelMin), theme.CalendarPanelMax))
			},
			OnEnd: a.saveWidths,
		})
		kit.Panel(panelRadius()).Style(s.Width(width), s.NoShrink(true)).Label(i18n.T("calendar.panel")).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(th.Space(1)), s.Padding(th.Space(3), th.Space(2), th.Space(2), th.Space(4)), s.NoShrink(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
					kit.Text(i18n.T("calendar.today"), t.Text.Xs).Style(s.TextColor(t.Muted), s.FontWeight(500))
					kit.Text(func() string { return i18n.FormatSkeleton(now.Get(), "MMMMEEEEd") }, t.Text.Base).Style(s.FontWeight(600), s.SingleLine(true)).Role(ui.RoleHeading)
				})
				open := kit.IconButton("external-link", i18n.T("calendar.panel.open"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(func() {
					defer live.Bump()
					a.navigate(Route{Page: PageCalendar})
				})
				kit.Tooltip(open, i18n.T("calendar.panel.open"))
				hide := kit.IconButton("x", i18n.T("calendar.panel.hide"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(func() {
					defer live.Bump()
					a.toggleCalendarPanel()
				})
				kit.Tooltip(hide, i18n.T("calendar.panel.hide"))
			})
			ui.DynamicOn(func() int {
				st.ver.Get()
				switch {
				case !st.hasCalendars() && !st.calsRead:
					return 0
				case !st.hasCalendars():
					return 1
				}
				return 2
			}, func(state int) {
				switch state {
				case 1:
					ui.Column().Style(s.Padding(th.Space(2), th.Space(4)), s.Gap(th.Space(3))).Children(func() {
						kit.Text(i18n.T("calendar.empty.desc"), t.Text.Sm).Style(s.TextColor(t.Muted))
						kit.Button(i18n.T("calendar.empty.action"), kit.ButtonOpts{Variant: kit.Outline, Size: kit.SizeSm}).OnClick(func() {
							defer live.Bump()
							a.navigate(a.accountSettings(0))
						})
					})
				case 2:
					a.panelAgenda(now)
				}
			})
		})
	})
}

// panelAgenda is the panel's events: the next one, then today's and
// tomorrow's. What follows the minute (the time until the next, which is
// past) binds to now; the rest is made anew only as the events or the next
// one change, so a card open stays open.
func (a *App) panelAgenda(now *ui.Signal[time.Time]) {
	c := ui.Current()
	st := a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	type key struct {
		today time.Time
		ver   uint64
		next  int64 // the next event's ID
		split int   // how many of today's events ended
	}
	ui.DynamicOn(func() key {
		n := now.Get()
		evs := st.soonEvents()
		k := key{today: day0(n), ver: st.ver.Get()}
		if ev, ok := nextEvent(evs, n); ok {
			k.next = ev.ID
		}
		k.split = endedCount(dayEvents(evs, k.today), n)
		return k
	}, func(k key) {
		evs := st.soonEvents()
		if ev, ok := nextEvent(evs, now.Peek()); ok {
			a.nextCard(ev, now)
		}
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Padding(th.Space(1), th.Space(2), th.Space(3), th.Space(2)), s.Gap(th.Space(0.5))).Children(func() {
				for i, d := range []time.Time{k.today, addDays(k.today, 1)} {
					head := i18n.T("calendar.today")
					if i == 1 {
						head = i18n.T("calendar.tomorrow")
					}
					kit.Text(head, t.Text.Xs).Style(s.TextColor(t.Muted), s.FontWeight(500), s.Padding(th.Space(3), th.Space(2), th.Space(1), th.Space(2)))
					day := dayEvents(evs, d)
					if len(day) == 0 {
						kit.Text(i18n.T("calendar.nothing"), t.Text.Sm).Style(s.TextColor(t.Muted), s.Padding(0, th.Space(2)))
						continue
					}
					for j, ev := range day {
						if i == 0 && j == k.split && !ev.AllDay {
							a.panelNow()
						}
						a.panelRow(ev, d, i == 0 && j < k.split && !ev.AllDay)
					}
					if i == 0 && k.split == len(day) {
						a.panelNow()
					}
				}
			})
		})
	})
}

// endedCount is how many of a day's events (dayEvents' order) come before
// the now line: the all-day ones, then the timed ones that ended by now.
func endedCount(day []core.CalendarEvent, now time.Time) int {
	n := 0
	for _, ev := range day {
		if !ev.AllDay && ev.End.After(now) {
			break
		}
		n++
	}
	return n
}

// nextEvent is the event under way or next of evs: timed, not declined,
// ending after now, the earliest start.
func nextEvent(evs []core.CalendarEvent, now time.Time) (core.CalendarEvent, bool) {
	i := slices.IndexFunc(evs, func(ev core.CalendarEvent) bool {
		return !ev.AllDay && ev.SelfStatus != core.AttendeeDeclined && ev.End.After(now)
	})
	if i < 0 {
		return core.CalendarEvent{}, false
	}
	return evs[i], true
}

// untilText is how long until ev, from now: "Now · until 15:45", "in 25
// min", "in 2 hours", "Tomorrow · 10:00".
func untilText(ev core.CalendarEvent, now time.Time) string {
	start, end := ev.Start.In(time.Local), ev.End.In(time.Local)
	switch {
	case !now.Before(start):
		return i18n.Tf("calendar.now_until", i18n.FormatTime(end))
	case !day0(start).Equal(day0(now)):
		return i18n.Tf("calendar.tomorrow_at", i18n.FormatTime(start))
	}
	mins := int(math.Ceil(start.Sub(now).Minutes()))
	if mins < 60 {
		return i18n.Plural("calendar.in_min", mins)
	}
	return i18n.Plural("calendar.in_hours", mins/60)
}

// nextCard is the next event, standing out: its title and time, how long
// until it, and its call's join button.
func (a *App) nextCard(ev core.CalendarEvent, now *ui.Signal[time.Time]) {
	c := ui.Current()
	st := a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	l := st.look(ev)
	ui.Column().Style(s.Padding(0, th.Space(3), th.Space(1), th.Space(3)), s.NoShrink(true)).Children(func() {
		kit.Card(ui.Column().Style(s.Padding(th.Space(1)), s.Gap(th.Space(1))), kit.ToneCard).Children(func() {
			row := kit.Pressable(kit.PressableOpts{}).Style(s.Padding(th.Space(2)), s.Gap(th.Space(2.5)), s.Align(s.Start))
			row.Label(eventLabel(ev)).Children(func() {
				ui.Row().Style(s.Height(t.Text.Sm*theme.LineUI), s.Align(s.Center), s.NoShrink(true)).Children(func() { kit.EventDot(l, theme.EventDotLg) })
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(th.Space(0.5))).Children(func() {
					kit.Text(func() string { return untilText(ev, now.Get()) }, t.Text.Xs).Style(s.FontWeight(500), s.TextColor(t.Danger))
					ui.Text(eventTitle(ev)).Style(s.FontWeight(500), s.MaxLines(2))
					kit.Text(i18n.FormatTimeRange(ev.Start.In(time.Local), ev.End.In(time.Local)), t.Text.Xs).Style(s.TextColor(t.Muted))
				})
			})
			a.eventPopover(row, ev, ui.SideLeft, nil)
			if ev.ConferenceURL != "" {
				ui.Row().Style(s.Padding(0, th.Space(2), th.Space(2), th.Space(2)+theme.EventDotLg+th.Space(2.5))).Children(func() {
					kit.Button(joinLabel(ev.ConferenceKind), kit.ButtonOpts{Size: kit.SizeSm, Icon: "video"}).OnClick(func() { a.openConference(ev.ConferenceKind, ev.ConferenceURL) })
				})
			}
		})
	})
}

// panelRow is an event of the panel's day d: when, its dot and title;
// faded once over.
func (a *App) panelRow(ev core.CalendarEvent, d time.Time, over bool) {
	c := ui.Current()
	st := a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	l := st.look(ev)
	when := i18n.T("calendar.all_day")
	if !ev.AllDay {
		when = i18n.FormatTime(ev.Start.In(time.Local))
		if first, _ := evDays(ev, time.Local); first.Before(d) {
			when = i18n.T("calendar.all_day")
		}
	}
	line := kit.EventLine(l).Style(s.Height(th.Space(8)), s.Padding(0, th.Space(2)), s.Gap(th.Space(2)), s.Opacity(func() float32 {
		if over {
			return 0.55
		}
		return 1
	}()))
	line.Label(eventLabel(ev)).Children(func() {
		kit.Text(when, t.Text.Xs).Style(s.Width(theme.CalendarPanelTime), s.NoShrink(true), s.SingleLine(true), s.TextColor(t.Muted))
		kit.EventDot(l, theme.EventDot)
		ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
	})
	a.eventPopover(line, ev, ui.SideLeft, nil)
}

// panelNow is the now line among today's events.
func (a *App) panelNow() {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	ui.Row().Style(s.Align(s.Center), s.Height(th.Space(2)), s.Padding(0, th.Space(2))).Label(i18n.T("calendar.now")).Children(func() {
		kit.EventDot(kit.EventLook{Color: t.Danger}, theme.CalendarNowDotSm)
		ui.Box().Style(s.Grow(1), s.Height(theme.CalendarNowLine), s.Background(t.Danger))
	})
}
