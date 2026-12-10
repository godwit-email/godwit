package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	mygoi18n "github.com/egoist/mygo/i18n"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/i18n"
)

// meetingsInEnglish sets British English, 24 hours, for the test.
func meetingsInEnglish(t *testing.T) {
	prev := i18n.Language()
	i18n.SetLanguage("en")
	i18n.SetRegion(mygoi18n.Region{Locale: "en-GB", FirstWeekday: time.Monday, HourCycle: 24})
	t.Cleanup(func() { i18n.SetLanguage(prev); i18n.SetRegion(mygoi18n.Region{}) })
}

// The meetings' day: Thursday 10 December 2026.
func meetingAt(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, time.Local) }

var (
	engMeeting = core.CalendarEvent{ID: 7, Summary: "Daily meeting - Engineering Team", Start: meetingAt(10, 15, 30), End: meetingAt(10, 15, 45),
		ConferenceKind: core.ConferenceMeet, ConferenceURL: "https://meet.google.com/abc-defg-hij"}
	dailyMeeting = core.CalendarEvent{ID: 9, Summary: "Sam <> Daily", Start: meetingAt(11, 10, 0), End: meetingAt(11, 10, 30)}
)

func TestTrayMeetingLabel(t *testing.T) {
	meetingsInEnglish(t)
	untitled := engMeeting
	untitled.Summary = " "
	long := engMeeting
	long.Summary = strings.Repeat("Quarterly planning ", 4)
	for _, c := range []struct {
		ev   core.CalendarEvent
		now  time.Time
		want string
	}{
		{engMeeting, meetingAt(10, 15, 5), "15:30 Daily meeting - Engineering Team · in 25 min"},
		{engMeeting, meetingAt(10, 15, 5).Add(30 * time.Second), "15:30 Daily meeting - Engineering Team · in 25 min"},
		{engMeeting, meetingAt(10, 15, 29).Add(time.Second), "15:30 Daily meeting - Engineering Team · in 1 min"},
		{engMeeting, meetingAt(10, 14, 31), "15:30 Daily meeting - Engineering Team · in 59 min"},
		{engMeeting, meetingAt(10, 14, 30), "15:30 Daily meeting - Engineering Team"},
		{engMeeting, meetingAt(10, 15, 30), "Now · Daily meeting - Engineering Team · until 15:45"},
		{engMeeting, meetingAt(10, 15, 44), "Now · Daily meeting - Engineering Team · until 15:45"},
		{dailyMeeting, meetingAt(10, 23, 0), "Tomorrow 10:00 Sam <> Daily"},
		{untitled, meetingAt(10, 9, 0), "15:30 (No title)"},
		{long, meetingAt(10, 9, 0), "15:30 Quarterly planning Quarterly planning Quarterly…"},
	} {
		if got := trayMeetingLabel(c.ev, c.now); got != c.want {
			t.Errorf("%q at %s: %q, want %q", c.ev.Summary, c.now.Format("Jan 2 15:04:05"), got, c.want)
		}
	}
}

func TestTrayMeetingWake(t *testing.T) {
	for _, c := range []struct {
		evs       []core.CalendarEvent
		now, want time.Time
	}{
		{[]core.CalendarEvent{engMeeting}, meetingAt(10, 15, 5), meetingAt(10, 15, 6)},                       // "in 25 min" counts down
		{[]core.CalendarEvent{engMeeting}, meetingAt(10, 15, 5).Add(30 * time.Second), meetingAt(10, 15, 6)}, // to the minute it changes
		{[]core.CalendarEvent{engMeeting}, meetingAt(10, 15, 31), meetingAt(10, 15, 45)},                     // under way: its end
		{[]core.CalendarEvent{engMeeting}, meetingAt(10, 13, 45), meetingAt(10, 14, 30)},                     // its hour before
		{[]core.CalendarEvent{engMeeting, dailyMeeting}, meetingAt(10, 15, 50), meetingAt(10, 16, 50)},       // nothing soon: an hour on
		{[]core.CalendarEvent{dailyMeeting}, meetingAt(10, 23, 30), meetingAt(11, 0, 0)},                     // midnight: "Tomorrow" goes
		{nil, meetingAt(10, 9, 0), meetingAt(10, 10, 0)},                                                     // none: an hour on
	} {
		if got := trayMeetingWake(c.evs, c.now); !got.Equal(c.want) {
			t.Errorf("at %s: wake %s, want %s", c.now.Format("Jan 2 15:04:05"), got.Format("Jan 2 15:04:05"), c.want.Format("Jan 2 15:04:05"))
		}
	}
}

// upcomingSvc answers UpcomingCalendarEvents from evs, as core does: the
// timed ones under way or starting before until, by start, at most limit.
type upcomingSvc struct {
	*core.Service // the rest of trayService, for backendTray
	clock         *stepClock
	mu            sync.Mutex
	evs           []core.CalendarEvent
	reads         int
}

func (s *upcomingSvc) UpcomingCalendarEvents(_ context.Context, until time.Time, limit int) ([]core.CalendarEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	now := s.clock.Now()
	var out []core.CalendarEvent
	for _, ev := range s.evs {
		if ev.End.After(now) && ev.Start.Before(until) {
			out = append(out, ev)
		}
	}
	slices.SortFunc(out, func(a, b core.CalendarEvent) int { return a.Start.Compare(b.Start) })
	return out[:min(limit, len(out))], nil
}

func (s *upcomingSvc) add(ev core.CalendarEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evs = append(s.evs, ev)
}

// nextLabels waits for the next meetings sets sends, as their labels.
func nextLabels(t *testing.T, sets <-chan []trayMeeting) []string {
	t.Helper()
	select {
	case ms := <-sets:
		var out []string
		for _, m := range ms {
			out = append(out, m.Label)
		}
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("no meetings set")
		return nil
	}
}

func TestTrayMeetingsRefresh(t *testing.T) {
	meetingsInEnglish(t)
	clock := newStepClock(meetingAt(10, 15, 5))
	svc := &upcomingSvc{clock: clock, evs: []core.CalendarEvent{engMeeting, dailyMeeting}}
	sets := make(chan []trayMeeting, 16)
	shown := make(chan string, 4)
	m := &trayMeetings{svc: svc, clock: clock, post: func(f func()) { f() }, set: func(ms []trayMeeting) { sets <- ms },
		show: func(what string) { shown <- what }, logf: t.Logf, ctx: context.Background()}
	expect := func(want ...string) []string {
		t.Helper()
		got := nextLabels(t, sets)
		if !slices.Equal(got, want) {
			t.Fatalf("labels %q, want %q", got, want)
		}
		return got
	}
	m.refresh()
	expect("15:30 Daily meeting - Engineering Team · in 25 min", "Tomorrow 10:00 Sam <> Daily")
	clock.Advance(time.Minute)
	expect("15:30 Daily meeting - Engineering Team · in 24 min", "Tomorrow 10:00 Sam <> Daily")
	clock.Advance(24 * time.Minute)
	expect("Now · Daily meeting - Engineering Team · until 15:45", "Tomorrow 10:00 Sam <> Daily")
	if clock.armed(14 * time.Minute) {
		t.Fatal("a timer before the meeting's end: the menu ticks while nothing changes")
	}
	clock.Advance(15 * time.Minute)
	expect("Tomorrow 10:00 Sam <> Daily")
	if clock.armed(59 * time.Minute) {
		t.Fatal("a timer within the hour with nothing coming")
	}

	// CalendarsChanged reads again at once.
	svc.add(core.CalendarEvent{ID: 11, Summary: "Interview", Start: meetingAt(10, 16, 0), End: meetingAt(10, 17, 0)})
	m.refresh()
	expect("16:00 Interview · in 15 min", "Tomorrow 10:00 Sam <> Daily")

	m.close()
	clock.Advance(2 * time.Hour)
	select {
	case ms := <-sets:
		t.Fatalf("set %v after close", ms)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestMeetingMenu(t *testing.T) {
	meetingsInEnglish(t)
	var shown []string
	ms := trayMeetingItems([]core.CalendarEvent{engMeeting, dailyMeeting}, meetingAt(10, 15, 5), func(what string) { shown = append(shown, what) })
	if ms[0].Join != "Join Google Meet" || ms[0].URL != engMeeting.ConferenceURL || ms[1].Join != "" {
		t.Fatalf("joins %+v", ms)
	}
	other := engMeeting
	other.ConferenceKind, other.ConferenceURL = core.ConferenceOther, "https://example.com/call"
	if m := trayMeetingItems([]core.CalendarEvent{other}, meetingAt(10, 15, 5), nil); m[0].Join != "" {
		t.Fatal("another service's link opens from the menu without asking")
	}
	var opened []string
	items := meetingMenu(ms, func(u string) error { opened = append(opened, u); return nil })
	if len(items) != 3 || items[2].Type != mygo.MenuItemSeparator || len(items[0].Submenu) != 2 || items[1].Click == nil {
		t.Fatalf("menu %+v", items)
	}
	items[0].Submenu[0].Click(nil, nil)
	items[0].Submenu[1].Click(nil, nil)
	items[1].Click(nil, nil)
	if !slices.Equal(opened, []string{engMeeting.ConferenceURL}) || !slices.Equal(shown, []string{"calendar:7", "calendar:9"}) {
		t.Fatalf("opened %v, shown %v", opened, shown)
	}
	if items[0].Submenu[1].Label != "Show in Calendar" {
		t.Fatalf("show item %q", items[0].Submenu[1].Label)
	}
	if meetingMenu(nil, nil) != nil {
		t.Fatal("a separator without meetings")
	}

	p := &platform{}
	p.SetUpcoming(ms)
	all := p.trayMenuItems(trayActions{syncAll: func() {}, hide: func() {}, quit: func() {}}, meetingAt(10, 15, 5))
	if all[0].Label != ms[0].Label || all[1].Label != ms[1].Label || all[2].Type != mygo.MenuItemSeparator || all[3].Label != i18n.T("tray.sync_all") {
		t.Fatalf("without Open Godwit, the meetings do not lead the menu: %+v", all[:4])
	}
	// Open Godwit comes first, the meetings after it, set apart.
	all = p.trayMenuItems(trayActions{open: func() {}, compose: func() {}, syncAll: func() {}, hide: func() {}, quit: func() {}}, meetingAt(10, 15, 5))
	labels := func(items []*mygo.MenuItem) (out []string) {
		for _, it := range items {
			if it.Type == mygo.MenuItemSeparator {
				out = append(out, "—")
			} else {
				out = append(out, it.Label)
			}
		}
		return out
	}
	if got, want := labels(all[:7]), []string{i18n.T("tray.open"), "—", ms[0].Label, ms[1].Label, "—", i18n.T("mail.compose"), i18n.T("tray.sync_all")}; !slices.Equal(got, want) {
		t.Fatalf("menu %q, want %q", got, want)
	}
	p.SetUpcoming(nil)
	all = p.trayMenuItems(trayActions{open: func() {}, compose: func() {}, syncAll: func() {}, hide: func() {}, quit: func() {}}, meetingAt(10, 15, 5))
	if got, want := labels(all[:3]), []string{i18n.T("tray.open"), i18n.T("mail.compose"), i18n.T("tray.sync_all")}; !slices.Equal(got, want) {
		t.Fatalf("without meetings: menu %q, want %q", got, want)
	}
}

// meetingSink is a platform whose tray shows the meetings.
type meetingSink struct {
	*recordingSink
	sets chan []trayMeeting
}

func (s meetingSink) SetUpcoming(ms []trayMeeting) { s.sets <- ms }

// The backend's tray reads the meetings as it starts and on
// CalendarsChanged, and opens a meeting's event in the interface.
func TestBackendTrayMeetings(t *testing.T) {
	meetingsInEnglish(t)
	env := coretest.New(t, coretest.WithoutAutoSync())
	clock := newStepClock(meetingAt(10, 15, 5))
	svc := &upcomingSvc{Service: env.Svc, clock: clock}
	sink := meetingSink{recordingSink: &recordingSink{supported: true}, sets: make(chan []trayMeeting, 16)}
	var postMu sync.Mutex
	post := func(fn func()) { postMu.Lock(); defer postMu.Unlock(); fn() }
	var showMu sync.Mutex
	var shown []string
	tray := newBackendTray(svc, sink, "en", post, clock, t.Logf, func(what string) { showMu.Lock(); shown = append(shown, what); showMu.Unlock() }, func() {})
	t.Cleanup(tray.Close)
	post(tray.Start)
	if got := nextLabels(t, sink.sets); len(got) != 0 { // no calendars: no meetings, no separator
		t.Fatalf("labels %q without calendars", got)
	}
	svc.add(engMeeting)
	tray.HandleEvent(events.Event{Type: events.CalendarsChanged})
	select {
	case ms := <-sink.sets:
		if len(ms) != 1 || ms[0].Label != "15:30 Daily meeting - Engineering Team · in 25 min" {
			t.Fatalf("meetings %+v", ms)
		}
		ms[0].Show()
	case <-time.After(5 * time.Second):
		t.Fatal("CalendarsChanged read no meetings")
	}
	showMu.Lock()
	defer showMu.Unlock()
	if !slices.Equal(shown, []string{"calendar:7"}) {
		t.Fatalf("shown %v", shown)
	}
}
