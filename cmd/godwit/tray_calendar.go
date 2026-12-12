package main

import (
	"context"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/godwit-email/godwit/app"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/i18n"
)

// The tray menu's next meetings (ADR 0059): the shown calendars' next one or
// two timed events after Open Godwit in the menu, each joining its call or showing the
// event in Godwit. They are read when the tray starts, on CalendarsChanged,
// on a language change, and at the next moment a label changes: a start or
// an end, the hour before a start and each minute of it ("in 25 min"), and
// midnight ("Tomorrow" becoming today). Nothing ticks otherwise.

const (
	trayMeetingCount    = 2              // the meetings the menu shows
	trayMeetingAhead    = 24 * time.Hour // how far ahead it looks
	trayMeetingSoon     = time.Hour      // how long before its start a meeting says "in N min"
	trayMeetingRecheck  = time.Hour      // the longest wait between reads: a meeting coming into the window
	trayMeetingTitleMax = 48             // a title's runes in the menu, the rest cut
)

// trayMeeting is a meeting's item in the tray menu.
type trayMeeting struct {
	Label string
	Join  string // the call's item ("Join Google Meet"), "" when it has no call the menu opens
	URL   string // the call's link
	Show  func() // shows the event on Godwit's calendar page
}

// trayCalendars is what the menu's meetings ask of core (*core.Service).
type trayCalendars interface {
	UpcomingCalendarEvents(ctx context.Context, until time.Time, limit int) ([]core.CalendarEvent, error)
}

// trayUpcoming is a platform whose tray menu shows the meetings (*platform).
type trayUpcoming interface {
	SetUpcoming(ms []trayMeeting)
}

// trayMeetings reads the next meetings and hands them to the platform,
// with a timer for the next moment their labels change.
type trayMeetings struct {
	svc   trayCalendars
	clock app.Clock
	post  func(func())        // runs on the main thread
	set   func([]trayMeeting) // the platform's SetUpcoming; main thread
	show  func(what string)   // showUI
	logf  func(string, ...any)
	ctx   context.Context

	mu      sync.Mutex
	stop    func() bool // the timer for the next change, nil when none
	reading bool
	again   bool // asked again while reading
	closed  bool
}

// newTrayMeetings makes the tray's meetings, or nil when svc or plat lacks
// them (the tests' fakes).
func newTrayMeetings(ctx context.Context, svc any, plat any, clock app.Clock, post func(func()), show func(string), logf func(string, ...any)) *trayMeetings {
	cal, ok := svc.(trayCalendars)
	up, ok2 := plat.(trayUpcoming)
	if !ok || !ok2 {
		return nil
	}
	return &trayMeetings{svc: cal, clock: clock, post: post, set: up.SetUpcoming, show: show, logf: logf, ctx: ctx}
}

// refresh reads the meetings again, once for many calls at once. Any
// goroutine; a nil m does nothing.
func (m *trayMeetings) refresh() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if m.reading {
		m.again = true
		return
	}
	m.reading = true
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
	go m.read()
}

// read reads the meetings, arms the timer for their next change and posts
// them to the menu. Off the main thread.
func (m *trayMeetings) read() {
	for {
		now := m.clock.Now()
		evs, err := m.svc.UpcomingCalendarEvents(m.ctx, now.Add(trayMeetingAhead), trayMeetingCount)
		if err != nil {
			if m.ctx.Err() == nil {
				m.logf("tray: reading the next meetings: %v", err)
			}
			evs = nil
		}
		ms := trayMeetingItems(evs, now, m.show)
		m.mu.Lock()
		if m.again && !m.closed {
			m.again = false
			m.mu.Unlock()
			continue
		}
		m.reading, m.again = false, false
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.stop = m.clock.AfterFunc(trayMeetingWake(evs, now).Sub(now), m.refresh)
		m.mu.Unlock()
		m.post(func() {
			m.mu.Lock()
			closed := m.closed
			m.mu.Unlock()
			if !closed {
				m.set(ms)
			}
		})
		return
	}
}

// close stops the timer and any later read. A nil m does nothing.
func (m *trayMeetings) close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
}

// trayMeetingItems are the menu's items of evs at now: show("calendar:<id>")
// shows one in Godwit.
func trayMeetingItems(evs []core.CalendarEvent, now time.Time, show func(string)) []trayMeeting {
	var ms []trayMeeting
	for _, ev := range evs {
		what := app.OpenCalendar + strconv.FormatInt(ev.ID, 10)
		m := trayMeeting{Label: trayMeetingLabel(ev, now), Show: func() { show(what) }}
		if name := trayCallService(ev.ConferenceKind); name != "" && strings.HasPrefix(ev.ConferenceURL, "https://") {
			m.Join, m.URL = i18n.Tf("tray.meeting_join", name), ev.ConferenceURL
		}
		ms = append(ms, m)
	}
	return ms
}

// trayCallService is a known video service's name; another's link opens
// in Godwit, where it asks first, as a link in mail does.
func trayCallService(kind string) string {
	switch kind {
	case core.ConferenceMeet:
		return "Google Meet"
	case core.ConferenceZoom:
		return "Zoom"
	case core.ConferenceTeams:
		return "Microsoft Teams"
	}
	return ""
}

// trayMeetingLabel is ev's item at now: "Now · Daily · until 15:45" under
// way, "15:30 Daily · in 25 min" within the hour, "18:00 Daily" later
// today, "Tomorrow 10:00 Daily" tomorrow.
func trayMeetingLabel(ev core.CalendarEvent, now time.Time) string {
	title := strings.Join(strings.Fields(ev.Summary), " ")
	if title == "" {
		title = i18n.T("calendar.no_title")
	}
	if r := []rune(title); len(r) > trayMeetingTitleMax {
		title = strings.TrimSpace(string(r[:trayMeetingTitleMax-1])) + "…"
	}
	now = now.In(time.Local)
	start, end := ev.Start.In(time.Local), ev.End.In(time.Local)
	switch {
	case !now.Before(start):
		return i18n.Tf("tray.meeting_now", title, i18n.FormatTime(end))
	case start.YearDay() != now.YearDay() || start.Year() != now.Year():
		return i18n.Tf("tray.meeting_tomorrow", i18n.FormatTime(start), title)
	}
	label := i18n.Tf("tray.meeting_at", i18n.FormatTime(start), title)
	if mins := int(math.Ceil(start.Sub(now).Minutes())); mins < 60 {
		label += " · " + i18n.Plural("calendar.in_min", mins)
	}
	return label
}

// trayMeetingWake is when the labels of evs at now next change, or the
// meetings may: a start or end, a start's hour before and its minutes
// counting down, midnight, or trayMeetingRecheck from now at the latest.
func trayMeetingWake(evs []core.CalendarEvent, now time.Time) time.Time {
	next := now.Add(trayMeetingRecheck)
	consider := func(t time.Time) {
		if t.After(now) && t.Before(next) {
			next = t
		}
	}
	local := now.In(time.Local)
	consider(time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, time.Local))
	for _, ev := range evs {
		consider(ev.Start)
		consider(ev.End)
		consider(ev.Start.Add(-trayMeetingSoon))
		if left := ev.Start.Sub(now); left > 0 && left <= trayMeetingSoon { // "in N min" counts down
			k := left.Truncate(time.Minute)
			if k == left {
				k -= time.Minute
			}
			consider(ev.Start.Add(-k))
		}
	}
	return next
}

// meetingMenu is the menu's meetings and a separator after them, none
// without any: one with a call has a submenu to join it or show it in
// Godwit, one without shows itself on a click.
func meetingMenu(ms []trayMeeting, openURL func(string) error) []*mygo.MenuItem {
	if len(ms) == 0 {
		return nil
	}
	var items []*mygo.MenuItem
	for _, m := range ms {
		it := &mygo.MenuItem{Label: m.Label}
		if m.Join == "" {
			it.Click = func(*mygo.MenuItem, *mygo.Window) { m.Show() }
		} else {
			it.Submenu = []*mygo.MenuItem{
				{Label: m.Join, Click: func(*mygo.MenuItem, *mygo.Window) {
					if err := openURL(m.URL); err != nil {
						log.Printf("tray: opening the call: %v", err)
					}
				}},
				{Label: i18n.T("tray.meeting_show"), Click: func(*mygo.MenuItem, *mygo.Window) { m.Show() }},
			}
		}
		items = append(items, it)
	}
	return append(items, mygo.Separator())
}

// SetUpcoming shows ms in the tray menu, after Open Godwit. Main thread.
func (p *platform) SetUpcoming(ms []trayMeeting) {
	p.meetings = ms
	if p.updateTray != nil {
		p.updateTray()
	}
}
