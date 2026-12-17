package app

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/theme"
)

// The calendar's views: the month's grid, the week's and the day's hours,
// the schedule's list. Each is made anew as its days or the events read
// change (calStore.ver), never in a frame of its own: the now line alone
// follows the minute.

// calDayButton is the size of a month cell's day number; calHeadButton a
// week's and a day's heading's.
const (
	calDayButton  = 24
	calHeadButton = 40
)

// monthView is the month's weeks, filling the panel: each day's number on
// top, the bars of all-day and longer events across their days in lanes,
// the timed ones a line each, and "+N more" where a day has more than fit.
func (p *calendarPage) monthView(first time.Weekday) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	names := weekdayNames(first)
	ui.Column().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
		ui.Row().Style(s.NoShrink(true), s.BorderWidth(0, 0, theme.Hairline, 0), s.BorderColor(t.Border)).Children(func() {
			for i := range 7 {
				kit.Text(names[i], t.Text.Xs).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.TextAlign(s.Center), s.FontWeight(500), s.TextColor(t.Muted), s.SingleLine(true),
					s.Padding(th.Space(2), 0, th.Space(1.5), 0))
			}
		})
		type key struct {
			month, today time.Time
			ver          uint64
		}
		ui.DynamicOn(func() key { return key{monthOf(p.anchor.Get()), day0(p.now.Get()), st.ver.Get()} }, func(k key) {
			start, rows := monthGrid(k.month, first)
			evs := st.events(start, addDays(start, 7*rows))
			for w := range rows {
				p.monthWeek(addDays(start, 7*w), k.month, k.today, evs, w == rows-1)
			}
		})
	})
}

// monthSlots is how many lines of events a month's row h high holds under
// its day numbers.
func monthSlots(h float32) int {
	return max(int((h-theme.CalendarDay-2)/theme.CalendarLine), 0)
}

// monthWeek is a week's row of the month: its days, then its events laid
// in the lanes the row's height holds.
func (p *calendarPage) monthWeek(start, month, today time.Time, evs []core.CalendarEvent, last bool) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	row := ui.Column().Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Overflow(s.Clip))
	if !last {
		row.Style(s.BorderWidth(0, 0, theme.Hairline, 0), s.BorderColor(t.Border))
	}
	size := row.Size()
	row.Children(func() {
		ui.Row().Style(s.Position(s.Absolute), s.Insets(0), s.Align(s.Stretch)).Children(func() {
			for i := range 7 {
				d := addDays(start, i)
				cell := ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Align(s.Center), s.Padding(th.Space(1), 0, 0, 0))
				if i < 6 {
					cell.Style(s.BorderWidth(0, theme.Hairline, 0, 0), s.BorderColor(t.Border))
				}
				cell.Children(func() {
					label := strconv.Itoa(d.Day())
					if d.Day() == 1 {
						label = i18n.FormatSkeleton(d, "MMMd")
					}
					kit.DayButton(label, d.Equal(today), d.Month() != month.Month(), calDayButton).Style(s.FontSize(t.Text.Xs)).
						Label(i18n.FormatSkeleton(d, "yMMMMEEEEd")).OnClick(func() { p.openDay(d) })
				})
			}
		})
		ui.DynamicOn(func() int { return monthSlots(size.Get().Height) }, func(slots int) {
			if slots <= 0 {
				return
			}
			lay := layoutRow(evs, start, 7, slots, false, false)
			for _, pc := range lay.pieces {
				p.monthPiece(pc)
			}
			for col, n := range lay.more {
				if n > 0 {
					p.moreButton(addDays(start, col), col, slots-1, n, evs)
				}
			}
		})
	})
}

// pieceBox places what is in lane slot of a row of n days, from column col
// span days wide, top under the row's heading.
func pieceBox(col, span, n, slot int, top float32, cutL, cutR bool) ui.Element {
	c := ui.Current()
	th := ui.Untrack(c.Theme)
	padL, padR := th.Space(1), th.Space(1)
	if cutL {
		padL = 0
	}
	if cutR {
		padR = 0
	}
	left, width := float32(col)*100/float32(n), float32(span)*100/float32(n) // percents of the row
	return ui.Row().Style(s.Position(s.Absolute), s.Left(s.Percent(left)), s.Width(s.Percent(width)),
		s.Top(top+float32(slot)*theme.CalendarLine), s.Height(theme.CalendarLine-theme.CalendarGap), s.Padding(0, padR, 0, padL))
}

// monthPiece is an event in a month's row: a bar, or a timed event's line.
func (p *calendarPage) monthPiece(pc lanePiece) {
	pieceBox(pc.col, pc.span, 7, pc.slot, theme.CalendarDay, pc.cutL, pc.cutR).Children(func() {
		if pc.bar {
			p.eventBar(pc.ev, pc.cutL, pc.cutR)
			return
		}
		p.eventLine(pc.ev, false)
	})
}

// eventBar is an all-day or longer event as a bar in its color across
// its days, square at an end it goes on past.
func (p *calendarPage) eventBar(ev core.CalendarEvent, cutL, cutR bool) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	l := st.look(ev)
	chip := kit.EventChip(l).Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Padding(0, th.Space(2)), s.Gap(th.Space(1)), s.FontSize(t.Text.Xs))
	if cutL || cutR {
		r := func(cut bool) float32 {
			if cut {
				return 0
			}
			return theme.EventRadius
		}
		chip.Style(s.Radius(r(cutL), r(cutR), r(cutR), r(cutL)))
	}
	chip.Label(eventLabel(ev)).Children(func() {
		if !ev.AllDay {
			ui.Text(i18n.FormatTime(ev.Start.In(time.Local))).Style(s.SingleLine(true), s.NoShrink(true))
		}
		ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.FontWeight(500))
	})
	p.a.eventPopover(chip, ev, ui.SideRight, p.openEv)
}

// eventLine is a timed event as a line: its dot, start and title; with
// day, the time it takes on its day too (the schedule's).
func (p *calendarPage) eventLine(ev core.CalendarEvent, wide bool) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	l := st.look(ev)
	line := kit.EventLine(l).Style(s.Grow(1), s.MinWidth(0), s.Padding(0, th.Space(1)), s.Gap(th.Space(1.5)), s.FontSize(t.Text.Xs))
	line.Label(eventLabel(ev)).Children(func() {
		kit.EventDot(l, theme.EventDot)
		ui.Text(i18n.FormatTime(ev.Start.In(time.Local))).Style(s.SingleLine(true), s.NoShrink(true), s.TextColor(t.Muted))
		ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.FontWeight(500))
	})
	p.a.eventPopover(line, ev, ui.SideRight, p.openEv)
}

// moreButton is a day's "+N more" in the last lane its row holds: it opens
// the day's events.
func (p *calendarPage) moreButton(d time.Time, col, slot, n int, evs []core.CalendarEvent) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	pieceBox(col, 1, 7, slot, theme.CalendarDay, false, false).Children(func() {
		more := kit.EventLine(kit.EventLook{}).Style(s.Grow(1), s.Padding(0, th.Space(2)), s.FontSize(t.Text.Xs), s.FontWeight(500))
		label := i18n.Plural("calendar.more", n)
		more.Label(label).Children(func() { ui.Text(label).Style(s.SingleLine(true)) })
		open := ui.NewSignal(false)
		more.OnClick(func() { open.Set(true) })
		kit.PopoverAt(more, open, ui.Placement{Side: ui.SideBottom, Align: s.Center, Offset: -theme.CalendarLine}, func() {
			p.dayList(d, dayEvents(evs, d))
		})
	})
}

// dayList is a day's events in a popover ("+N more"): its heading, then
// each event, whose card opens in its place.
func (p *calendarPage) dayList(d time.Time, evs []core.CalendarEvent) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	shown := ui.NewSignal(int64(0))
	ui.DynamicOn(shown.Get, func(id int64) {
		if id != 0 {
			for _, ev := range evs {
				if ev.ID == id {
					p.a.eventCard(ev, func() { shown.Set(0) })
				}
			}
			return
		}
		ui.Column().Style(s.Width(theme.CalendarMoreWidth), s.Gap(th.Space(1))).Children(func() {
			ui.Column().Style(s.Align(s.Center), s.Gap(th.Space(0.5)), s.Padding(0, 0, th.Space(1), 0)).Children(func() {
				kit.Text(weekdayNames(d.Weekday())[0], t.Text.Xs).Style(s.TextColor(t.Muted), s.FontWeight(500))
				kit.DayButton(strconv.Itoa(d.Day()), d.Equal(day0(p.now.Peek())), false, calHeadButton).Style(s.FontSize(t.Text.Xl)).
					Label(i18n.FormatSkeleton(d, "yMMMMEEEEd")).OnClick(func() { p.openDay(d) })
			})
			for _, ev := range evs {
				st := p.a.cal
				l := st.look(ev)
				var el ui.Element
				if spans(ev, d.Location(), false) {
					el = kit.EventChip(l).Style(s.Height(theme.CalendarLine), s.Align(s.Center), s.Padding(0, th.Space(2)), s.FontSize(t.Text.Xs))
					el.Children(func() { ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.FontWeight(500)) })
				} else {
					el = kit.EventLine(l).Style(s.Height(theme.CalendarLine), s.Padding(0, th.Space(1)), s.Gap(th.Space(1.5)), s.FontSize(t.Text.Xs))
					el.Children(func() {
						kit.EventDot(l, theme.EventDot)
						ui.Text(i18n.FormatTime(ev.Start.In(time.Local))).Style(s.SingleLine(true), s.NoShrink(true), s.TextColor(t.Muted))
						ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.FontWeight(500))
					})
				}
				el.Label(eventLabel(ev)).OnClick(func() { shown.Set(ev.ID) })
			}
		})
	})
}

// gridView is the hours of n days (a week's or one), as Google Calendar's:
// the days' headings, the all-day events' row, then the hours to scroll,
// each timed event a block by its start and end, events at the same time
// side by side, and the now line across today.
func (p *calendarPage) gridView(n int, first time.Weekday) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	from := func() time.Time {
		a := p.anchor.Get()
		if n == 7 {
			return weekStart(a, first)
		}
		return a
	}
	hour := float32(theme.CalendarHour)
	gutter := func() ui.Element {
		return ui.Column().Style(s.Width(theme.CalendarGutter), s.NoShrink(true))
	}
	ui.Column().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
		type headKey struct{ from, today time.Time }
		ui.DynamicOn(func() headKey { return headKey{from(), day0(p.now.Get())} }, func(k headKey) {
			ui.Row().Style(s.NoShrink(true)).Children(func() {
				gutter().Style(s.Justify(s.End), s.Align(s.End), s.Padding(0, th.Space(2), th.Space(1), 0)).Children(func() {
					kit.Text(zoneLabel(p.now.Peek()), t.Text.Xs).Style(s.TextColor(t.Muted), s.SingleLine(true))
				})
				for i := range n {
					d := addDays(k.from, i)
					ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Align(s.Center), s.Gap(th.Space(0.5)), s.Padding(th.Space(2), 0, th.Space(1.5), 0)).Children(func() {
						kit.Text(weekdayNames(d.Weekday())[0], t.Text.Xs).Style(s.TextColor(t.Muted), s.FontWeight(500), s.SingleLine(true))
						kit.DayButton(strconv.Itoa(d.Day()), d.Equal(k.today), false, calHeadButton).Style(s.FontSize(t.Text.Xl)).
							Label(i18n.FormatSkeleton(d, "yMMMMEEEEd")).OnClick(func() { p.openDay(d) })
					})
				}
			})
		})
		type dayKey struct {
			from, today time.Time
			ver         uint64
		}
		key := func() dayKey { return dayKey{from(), day0(p.now.Get()), st.ver.Get()} }
		ui.DynamicOn(key, func(k dayKey) { // the all-day row
			lay := layoutRow(st.events(k.from, addDays(k.from, n)), k.from, n, 0, true, true)
			h := float32(lay.lanes())*theme.CalendarLine + th.Space(1.5)
			ui.Row().Style(s.NoShrink(true), s.BorderWidth(0, 0, theme.Hairline, 0), s.BorderColor(t.Border)).Children(func() {
				gutter()
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Height(h)).Children(func() {
					for _, pc := range lay.pieces {
						pieceBox(pc.col, pc.span, n, pc.slot, 0, pc.cutL, pc.cutR).Children(func() { p.eventBar(pc.ev, pc.cutL, pc.cutR) })
					}
				})
			})
		})
		dayH := 24 * hour
		sv := ui.ScrollView().Style(s.Grow(1), s.MinHeight(0))
		sv.Children(func() {
			ui.Row().Style(s.Height(dayH), s.NoShrink(true), s.Align(s.Stretch)).Children(func() {
				gutter().Style(s.Height(dayH)).Children(func() {
					for h := 1; h < 24; h++ {
						kit.Text(i18n.FormatHour(time.Date(2000, 1, 1, h, 0, 0, 0, time.Local)), t.Text.Xs).
							Style(s.Position(s.Absolute), s.Top(float32(h)*hour-th.Space(2)), s.Right(th.Space(2)), s.TextColor(t.Muted), s.SingleLine(true))
					}
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Height(dayH)).Children(func() {
					for h := range 24 { // the hours' lines
						line := ui.Box().Style(s.Height(hour), s.NoShrink(true))
						if h > 0 {
							line.Style(s.BorderWidth(theme.Hairline, 0, 0, 0), s.BorderColor(t.Border))
						}
					}
					ui.DynamicOn(key, func(k dayKey) {
						evs := st.events(k.from, addDays(k.from, n))
						ui.Row().Style(s.Position(s.Absolute), s.Insets(0), s.Align(s.Stretch)).Children(func() {
							for i := range n {
								d := addDays(k.from, i)
								ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.BorderWidth(0, 0, 0, theme.Hairline), s.BorderColor(t.Border)).Children(func() {
									for _, b := range layoutDay(evs, d) {
										p.block(b)
									}
									if d.Equal(k.today) {
										p.nowLine()
									}
								})
							}
						})
					})
				})
			})
		})
		// Scrolled at first to 8:00, or to an hour before now when that is
		// later and today shows.
		scrolled := false
		ui.Watch(func() bool { return sv.Size().Get().Height > 0 }, func(laid, _ bool) {
			if !laid || scrolled {
				return
			}
			scrolled = true
			now := p.now.Peek()
			top := 8 * hour
			if d := from(); !now.Before(d) && now.Before(addDays(d, n)) {
				h := float32(now.Hour())
				if (h+1)*hour > top+sv.Size().Peek().Height { // now would be under the fold
					top = (h - 1) * hour
				}
			}
			sv.ScrollTo(0, max(top-th.Space(3), 0)) // the hour's label too, over its line
		})
	})
}

// zoneLabel names the local zone's offset as the hours' heading: "GMT+03".
func zoneLabel(now time.Time) string {
	_, off := now.Zone()
	sign := "+"
	if off < 0 {
		sign, off = "-", -off
	}
	if m := off % 3600 / 60; m != 0 {
		return fmt.Sprintf("GMT%s%02d:%02d", sign, off/3600, m)
	}
	return fmt.Sprintf("GMT%s%02d", sign, off/3600)
}

// block is a timed event's block in its day's column: at its start, as
// tall as it lasts (minBlock at least), beside those at the same time.
func (p *calendarPage) block(b timedBlock) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	hour := float32(theme.CalendarHour)
	top := float32(b.top) * hour / 60
	h := float32(max(b.bottom-b.top, minBlock)) * hour / 60
	ev, l := b.ev, st.look(b.ev)
	start, end := ev.Start.In(time.Local), ev.End.In(time.Local)
	left, width := float32(b.col)*100/float32(b.cols), 100/float32(b.cols) // percents of the day's column
	ui.Row().Style(s.Position(s.Absolute), s.Top(top), s.Height(h), s.Left(s.Percent(left)), s.Width(s.Percent(width)),
		s.Padding(0, th.Space(1.5), theme.Stroke, theme.Stroke)).Children(func() {
		chip := kit.EventChip(l).Style(s.Grow(1), s.MinWidth(0), s.FontSize(t.Text.Xs), s.Padding(theme.Stroke, th.Space(1.5)))
		chip.Label(eventLabel(ev)).Children(func() {
			if h < 2*theme.CalendarLine { // one line: the title, then when
				ui.Row().Style(s.Gap(th.Space(1)), s.MinWidth(0), s.Align(s.Center)).Children(func() {
					ui.Text(eventTitle(ev)+",").Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.FontWeight(500))
					ui.Text(i18n.FormatTime(start)).Style(s.SingleLine(true), s.NoShrink(true))
				})
				return
			}
			ui.Column().Style(s.MinWidth(0), s.Grow(1)).Children(func() {
				ui.Text(eventTitle(ev)).Style(s.MaxLines(max(int((h-theme.CalendarLine)/(t.Text.Xs*theme.LineUI)), 1)), s.FontWeight(500))
				ui.Text(i18n.FormatTimeRange(start, end)).Style(s.SingleLine(true))
			})
		})
		p.a.eventPopover(chip, ev, ui.SideRight, p.openEv)
	})
	_ = t
}

// nowLine is the red line across today's column at the time, with its
// dot: it follows the minute (p.now) without making anything anew.
func (p *calendarPage) nowLine() {
	t := theme.Of()
	hour := float32(theme.CalendarHour)
	y := func() float32 {
		now := p.now.Get()
		return float32(now.Sub(day0(now)).Minutes()) * hour / 60
	}
	whole := float32(100) // percent: the column's width
	ui.Box().Style(s.Position(s.Absolute), s.Width(s.Percent(whole)), s.Top(func() float32 { return y() - theme.CalendarNowLine/2 }), s.Height(theme.CalendarNowLine), s.Background(t.Danger)).Label(i18n.T("calendar.now"))
	kit.EventDot(kit.EventLook{Color: t.Danger}, theme.CalendarNowDot).Style(s.Position(s.Absolute), s.Left(-theme.CalendarNowDot/2), s.Top(func() float32 { return y() - theme.CalendarNowDot/2 }))
}

// scheduleView lists the days from the anchor on that have events, a page
// of calScheduleDays at a time: each day's number and name, then its events
// by time.
func (p *calendarPage) scheduleView() {
	c := ui.Current()
	st := p.a.cal
	th := ui.Untrack(c.Theme)
	type key struct {
		from, today time.Time
		ver         uint64
	}
	var scroll kit.ScrollKeeper // the list stays where it was scrolled to as events load or the day turns; another period starts at its top
	ui.DynamicOn(func() key { return key{p.anchor.Get(), day0(p.now.Get()), st.ver.Get()} }, func(k key) {
		evs := st.events(k.from, addDays(k.from, calScheduleDays))
		scroll.Track(ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)), k.from).Children(func() {
			ui.Column().Style(s.Padding(th.Space(2), th.Space(4))).Children(func() {
				any := false
				for i := range calScheduleDays {
					d := addDays(k.from, i)
					if day := dayEvents(evs, d); len(day) > 0 {
						any = true
						p.scheduleDay(d, day, d.Equal(k.today))
					}
				}
				if !any && !st.loading(k.from, addDays(k.from, calScheduleDays)) {
					kit.Empty(kit.EmptyOpts{Icon: "calendar", Title: i18n.T("calendar.schedule.empty")})
				}
			})
		})
	})
}

// scheduleDay is a day of the schedule: its number and name, then its
// events, each its time, dot and title.
func (p *calendarPage) scheduleDay(d time.Time, evs []core.CalendarEvent, today bool) {
	c := ui.Current()
	st := p.a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	ui.Row().Style(s.Align(s.Start), s.Padding(th.Space(2), 0), s.Gap(th.Space(4)), s.BorderWidth(0, 0, theme.Hairline, 0), s.BorderColor(t.Border)).Children(func() {
		ui.Row().Style(s.Width(theme.CalendarScheduleDate), s.NoShrink(true), s.Align(s.Center), s.Gap(th.Space(2)), s.Height(th.Space(8))).Children(func() {
			kit.DayButton(strconv.Itoa(d.Day()), today, false, th.Space(8)).Style(s.FontSize(t.Text.Base)).
				Label(i18n.FormatSkeleton(d, "yMMMMEEEEd")).OnClick(func() { p.openDay(d) })
			kit.Text(strings.ToUpper(i18n.FormatSkeleton(d, "MMM")+i18n.T("calendar.list_sep")+weekdayNames(d.Weekday())[0]), t.Text.Xs).Style(s.TextColor(t.Muted), s.FontWeight(500), s.SingleLine(true))
		})
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			for _, ev := range evs {
				l := st.look(ev)
				line := kit.EventLine(l).Style(s.Height(th.Space(8)), s.Padding(0, th.Space(2)), s.Gap(th.Space(3)))
				line.Label(eventLabel(ev)).Children(func() {
					kit.EventDot(l, theme.EventDotLg)
					kit.Text(eventTimeOn(ev, d), t.Text.Sm).Style(s.Width(theme.CalendarScheduleTime), s.NoShrink(true), s.SingleLine(true), s.TextColor(t.Muted))
					ui.Text(eventTitle(ev)).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0), s.FontWeight(500))
				})
				p.a.eventPopover(line, ev, ui.SideBottom, p.openEv)
			}
		})
	})
}

// eventTitle is ev's summary, or "(No title)".
func eventTitle(ev core.CalendarEvent) string {
	if ev.Summary == "" {
		return i18n.T("calendar.no_title")
	}
	return ev.Summary
}

// eventTimeOn is when ev takes place on day d: "All day", "15:30 – 15:45",
// or from or until a time on the first and last day of a longer one.
func eventTimeOn(ev core.CalendarEvent, d time.Time) string {
	if ev.AllDay {
		return i18n.T("calendar.all_day")
	}
	start, end := ev.Start.In(d.Location()), ev.End.In(d.Location())
	first, last := evDays(ev, d.Location())
	switch {
	case first.Equal(last):
		return i18n.FormatTimeRange(start, end)
	case d.Equal(first):
		return i18n.Tf("calendar.from_time", i18n.FormatTime(start))
	case d.Equal(last):
		return i18n.Tf("calendar.until_time", i18n.FormatTime(end))
	}
	return i18n.T("calendar.all_day")
}

// eventLabel names ev for assistive technology and tests: its title, then
// when.
func eventLabel(ev core.CalendarEvent) string {
	return eventTitle(ev) + ", " + eventWhen(ev, ev.Start)
}
