package app

import (
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mygoi18n "github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/calfmt"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/theme"
)

// calNow is the calendar tests' now: Thursday 10 December 2026, 15:05,
// 25 minutes before the engineering team's daily meeting.
var calNow = time.Date(2026, 12, 10, 15, 5, 0, 0, time.Local)

// fakeCalendars is the App's Service with the calendar's methods answered
// from the user's own calendars, as the engine would read them from Google.
type fakeCalendars struct {
	Service
	now func() time.Time

	mu      sync.Mutex
	cals    []core.Calendar
	sources []core.CalendarSource
	evs     []core.CalendarEvent
	details map[int64]core.CalendarEventDetail
	reads   [][2]time.Time // the ranges CalendarEvents read
	listed  int            // ListCalendars' calls
	shown   []string       // SetCalendarShown's calls, as "id=on"
}

// add adds ev, confirmed and busy unless it says otherwise, with the next id.
func (f *fakeCalendars) add(ev core.CalendarEvent) core.CalendarEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev.ID = int64(len(f.evs) + 1)
	if ev.Status == "" {
		ev.Status = core.EventConfirmed
	}
	ev.Busy = true
	f.evs = append(f.evs, ev)
	return ev
}

// event is the fixture's event titled summary on day d.
func (f *fakeCalendars) event(t *testing.T, summary string, d time.Time) core.CalendarEvent {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ev := range f.evs {
		if ev.Summary == summary && onDay(ev, day0(d)) {
			return ev
		}
	}
	t.Fatalf("no %q on %s", summary, d.Format(time.DateOnly))
	return core.CalendarEvent{}
}

// dec is a day of December 2026, a local midnight.
func dec(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.Local) }

// calAt is day d at h:min.
func calAt(d time.Time, h, min int) time.Time {
	return d.Add(time.Duration(h)*time.Hour + time.Duration(min)*time.Minute)
}

// The fixture's calendars.
const (
	calMine int64 = iota + 1
	calBirthdays
	calTasks
	calHolidays
	calBrainy
	calStudio
	calLab
	calObservances
)

func newFakeCalendars(svc Service, now func() time.Time) *fakeCalendars {
	f := &fakeCalendars{Service: svc, now: now, details: map[int64]core.CalendarEventDetail{}}
	cal := func(id int64, name, color string, mine, shown bool) core.Calendar {
		return core.Calendar{ID: id, Source: 1, Account: 1, Email: "sam@corp.example.com", Name: name, Color: color, Shown: shown, Mine: mine, Primary: id == calMine, Position: int(id)}
	}
	f.cals = []core.Calendar{
		cal(calMine, "Sam Lee", "#f6bf26", true, true),
		cal(calBirthdays, "Birthdays", "#33b679", true, true),
		cal(calTasks, "Tasks", "#3f51b5", true, true),
		cal(calHolidays, "Holidays in Turkey", "#0b8043", false, true),
		cal(calBrainy, "sam@corp.example.com", "#33b679", false, true),
		cal(calStudio, "sam@studio.example.com", "#f4511e", false, true),
		cal(calLab, "sam@lab.example.com", "#8e24aa", false, true),
		cal(calObservances, "Observances", "", false, false),
	}
	f.sources = []core.CalendarSource{{ID: 1, Account: 1, Preset: "google", Name: "sam@corp.example.com", Status: core.CalendarStatusOK}}
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.Local) }
	add := f.add
	for d := day(11, 16); d.Before(day(13, 31)); d = d.AddDate(0, 0, 1) { // 16 November to 30 January
		wd := d.Weekday()
		firstWeek := !d.Before(day(11, 30)) && d.Before(day(12, 4))
		switch {
		case firstWeek && wd >= time.Monday && wd <= time.Thursday:
			add(core.CalendarEvent{CalendarID: calLab, UID: "founders", Summary: "Founder's Meeting", Start: calAt(d, 10, 30), End: calAt(d, 11, 15), Recurring: true, SelfStatus: core.AttendeeAccepted})
		case wd == time.Monday:
			add(core.CalendarEvent{CalendarID: calLab, UID: "founders", Summary: "Founder's Meeting", Start: calAt(d, 11, 0), End: calAt(d, 12, 0), Recurring: true, SelfStatus: core.AttendeeAccepted})
		}
		if wd >= time.Monday && wd <= time.Friday {
			add(core.CalendarEvent{CalendarID: calStudio, UID: "daily", Summary: "Sam <> Daily", Start: calAt(d, 10, 0), End: calAt(d, 10, 30), Recurring: true, SelfStatus: core.AttendeeAccepted,
				ConferenceKind: core.ConferenceMeet, ConferenceURL: "https://meet.google.com/okn-dly-mtg"})
		}
		if wd >= time.Tuesday && wd <= time.Thursday {
			ev := add(core.CalendarEvent{CalendarID: calBrainy, UID: "eng", Summary: "Daily meeting - Engineering Team", Start: calAt(d, 15, 30), End: calAt(d, 15, 45), Recurring: true,
				SelfStatus: core.AttendeeAccepted, ConferenceKind: core.ConferenceMeet, ConferenceURL: "https://meet.google.com/abc-defg-hij"})
			f.details[ev.ID] = engDetail(ev)
		}
	}
	add(core.CalendarEvent{CalendarID: calMine, UID: "gokaya", Summary: "Gökaya Hatırlat İş Başvurusu", AllDay: true,
		Start: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)})
	add(core.CalendarEvent{CalendarID: calHolidays, UID: "nye", Summary: "New Year's Eve", AllDay: true,
		Start: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), End: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)})
	add(core.CalendarEvent{CalendarID: calHolidays, UID: "nyd", Summary: "New Year's Day", AllDay: true,
		Start: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)})
	add(core.CalendarEvent{CalendarID: calMine, UID: "hr", Summary: "HR Interview - Mobiversite", Start: calAt(day(12, 2), 16, 0), End: calAt(day(12, 2), 17, 0),
		SelfStatus: core.AttendeeDeclined, Location: "https://maps.example.com/mobiversite"})
	add(core.CalendarEvent{CalendarID: calObservances, UID: "observance", Summary: "Day of Observance", AllDay: true,
		Start: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)})
	return f
}

// engDetail is the engineering team's daily meeting in full: eight guests,
// five yes, one no, one maybe, one waiting, organized by Ömer Nuray.
func engDetail(ev core.CalendarEvent) core.CalendarEventDetail {
	g := func(name, email, status string) core.CalendarAttendee {
		return core.CalendarAttendee{Name: name, Email: email, Status: status, Role: "required"}
	}
	org := g("Ömer Nuray", "omer@corp.example.com", core.AttendeeAccepted)
	org.Organizer = true
	me := g("Sam Lee", "sam@corp.example.com", core.AttendeeAccepted)
	me.Self = true
	return core.CalendarEventDetail{CalendarEvent: ev,
		Description: "Daily sync of the engineering team.\nNotes: https://docs.example.com/eng-daily\nPlease keep it under 15 minutes.",
		Phone:       "+1 413-555-0136", PhonePIN: "123 456 789#",
		Organizer: org,
		Attendees: []core.CalendarAttendee{org, me, g("Ahmet Kaya", "ahmet@corp.example.com", core.AttendeeAccepted), g("Zeynep Demir", "zeynep@corp.example.com", core.AttendeeAccepted),
			g("Elif Şahin", "elif@corp.example.com", core.AttendeeAccepted), g("Mert Öztürk", "mert@corp.example.com", core.AttendeeDeclined),
			g("Can Yılmaz", "can@corp.example.com", core.AttendeeTentative), g("Deniz Arslan", "deniz@corp.example.com", core.AttendeeNeedsAction)},
		RRule: "FREQ=WEEKLY;BYDAY=TU,WE,TH",
	}
}

func (f *fakeCalendars) ListCalendars(context.Context) ([]core.Calendar, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed++
	return slices.Clone(f.cals), nil
}

func (f *fakeCalendars) ListCalendarSources(context.Context) ([]core.CalendarSource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sources), nil
}

func (f *fakeCalendars) SetCalendarShown(_ context.Context, id int64, shown bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, fmt.Sprintf("%d=%v", id, shown))
	for i := range f.cals {
		if f.cals[i].ID == id {
			f.cals[i].Shown = shown
			return nil
		}
	}
	return core.ErrCalendarNotFound
}

func (f *fakeCalendars) shownLocked(id int64) bool {
	i := slices.IndexFunc(f.cals, func(c core.Calendar) bool { return c.ID == id })
	return i >= 0 && f.cals[i].Shown
}

func (f *fakeCalendars) CalendarEvents(_ context.Context, from, to time.Time) ([]core.CalendarEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, [2]time.Time{from, to})
	var out []core.CalendarEvent
	for _, ev := range f.evs {
		if f.shownLocked(ev.CalendarID) && overlaps(ev, from, to) {
			out = append(out, ev)
		}
	}
	sortEvents(out)
	return out, nil
}

func (f *fakeCalendars) GetCalendarEvent(_ context.Context, id int64) (core.CalendarEventDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.details[id]; ok {
		return d, nil
	}
	for _, ev := range f.evs {
		if ev.ID == id {
			return core.CalendarEventDetail{CalendarEvent: ev}, nil
		}
	}
	return core.CalendarEventDetail{}, core.ErrCalendarEventNotFound
}

func (f *fakeCalendars) UpcomingCalendarEvents(_ context.Context, until time.Time, limit int) ([]core.CalendarEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	var out []core.CalendarEvent
	for _, ev := range f.evs {
		if !ev.AllDay && f.shownLocked(ev.CalendarID) && ev.SelfStatus != core.AttendeeDeclined && ev.End.After(now) && ev.Start.Before(until) {
			out = append(out, ev)
		}
	}
	sortEvents(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// listCount is how many times ListCalendars was called.
func (f *fakeCalendars) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listed
}

// readRanges are the ranges CalendarEvents read so far.
func (f *fakeCalendars) readRanges() [][2]time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reads)
}

// shownCalls are SetCalendarShown's calls so far, as "id=on".
func (f *fakeCalendars) shownCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.shown)
}

// calHarness is an App on the fixture's calendars, in English with
// British formats (Monday first, 24 hours), on the calendar page at calNow,
// with an account so that it starts on its pages, not onboarding.
func calHarness(t *testing.T, edit ...func(*fakeCalendars)) (*harness, *fakeCalendars) {
	t.Helper()
	var fake *fakeCalendars
	var started atomic.Pointer[harness]
	wrap := func(svc Service) Service {
		fake = newFakeCalendars(svc, func() time.Time {
			if h := started.Load(); h != nil {
				return h.clock.Now()
			}
			return calNow
		})
		for _, e := range edit {
			e(fake)
		}
		return fake
	}
	h := calHarnessOf(t, wrap, calNow)
	started.Store(h)
	return h, fake
}

// calHarnessOf is calHarness with the Service wrap makes (nil: core's own),
// its clock at now.
func calHarnessOf(t *testing.T, wrap func(Service) Service, now time.Time) *harness {
	t.Helper()
	region := mygoi18n.Region{Locale: "en-GB", FirstWeekday: time.Monday, HourCycle: 24}
	i18n.SetRegion(region)
	t.Cleanup(func() { i18n.SetRegion(mygoi18n.Region{}); i18n.SetLanguage("zh-CN") })
	h := newHarnessFull(t, false, []coretest.Option{coretest.WithoutAutoSync()}, wrap, now, func(e *coretest.Env) {
		e.AddAccount(t, "sam@corp.example.com")
		ctx := context.Background()
		st, err := e.Svc.GetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		st.UILanguage = "en"
		if _, err := e.Svc.SetSettings(ctx, st); err != nil {
			t.Fatal(err)
		}
	})
	h.tt.SetRegion(region)
	h.until("the mail page", func() bool { return h.app.loaded && h.app.route.Page == PageMail })
	return h
}

// rects are the bounds of every element labeled label.
func (h *harness) rects(label string) []ui.Rect {
	var out []ui.Rect
	for _, a := range h.tt.AccessAll() {
		if a.Name == label {
			out = append(out, a.Bounds)
		}
	}
	return out
}

// rect is the bounds of the one element labeled label, once it shows.
func (h *harness) rect(label string) ui.Rect {
	h.t.Helper()
	h.until(fmt.Sprintf("one %q", label), func() bool { return len(h.rects(label)) == 1 })
	return h.rects(label)[0]
}

// within2 reports whether a and b are within 2 points.
func within2(a, b float32) bool { return a-b <= 2 && b-a <= 2 }

// seeExact waits for an element whose text is text.
func (h *harness) seeExact(text string) {
	h.t.Helper()
	h.until(fmt.Sprintf("exactly %q", text), func() bool { return h.tt.HasExactText(text) })
}

// gone waits for text to leave the window.
func (h *harness) gone(text string) {
	h.t.Helper()
	h.until(fmt.Sprintf("no %q", text), func() bool { return !h.tt.HasText(text) })
}

// calendarPage opens the calendar page at 1568×900, in its month.
func (h *harness) calendarPage() *calendarPage {
	h.t.Helper()
	h.resize(1568, 900)
	h.navigate(Route{Page: PageCalendar})
	h.see("Gökaya Hatırlat İş Başvurusu")
	return h.app.calendar()
}

// dayLabel is the label of day d's number in the grids' heads and cells.
func dayLabel(d time.Time) string { return i18n.FormatSkeleton(d, "yMMMMEEEEd") }

func TestCalendarPageSwitch(t *testing.T) {
	h, _ := calHarness(t)
	h.click("Calendar")
	h.until("the calendar page", func() bool { return h.app.route.Page == PageCalendar })
	h.see("My calendars")
	h.see("Other calendars")
	h.see("December 2026")
	if !h.tt.Checked("Sam Lee") || h.tt.Checked("Observances") {
		t.Fatal("the checkboxes do not follow the calendars' Shown")
	}
	h.click("Settings")
	h.until("settings", func() bool { return h.app.route.Page == PageSettings })
	h.click("Back to Calendar")
	h.until("the calendar page again", func() bool { return h.app.route.Page == PageCalendar })
	h.click("Mail")
	h.until("the mail page", func() bool { return h.app.route.Page == PageMail })
	h.click("Calendar")
	h.until("the calendar page", func() bool { return h.app.route.Page == PageCalendar })
	h.click("Contacts")
	h.until("contacts", func() bool { return h.app.route.Page == PageContacts })
}

func TestCalendarMonthLayout(t *testing.T) {
	h, fake := calHarness(t, func(f *fakeCalendars) {
		for i := range 6 { // more on Thursday the 17th than its cell holds
			f.add(core.CalendarEvent{CalendarID: calMine, Summary: fmt.Sprintf("Extra %d", i+1), Start: calAt(dec(17), 12+i, 0), End: calAt(dec(17), 12+i, 30)})
		}
		f.add(core.CalendarEvent{CalendarID: calTasks, Summary: "Trip", AllDay: true, // Saturday 5th to Tuesday 8th, over a week's end
			Start: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)})
	})
	h.calendarPage()
	center := func(d time.Time) float32 { r := h.rect(dayLabel(d)); return r.X + r.W/2 }
	col := (center(dec(11)) - center(dec(7))) / 4
	spansDays := func(r ui.Rect, first, last time.Time) bool {
		return r.X >= center(first)-col/2 && r.X <= center(first)-col/2+8 && r.X+r.W <= center(last)+col/2 && r.X+r.W >= center(last)+col/2-8
	}

	gokaya := fake.event(t, "Gökaya Hatırlat İş Başvurusu", dec(7))
	if r := h.rect(eventLabel(gokaya)); !spansDays(r, dec(7), dec(11)) {
		t.Fatalf("the bar %+v does not span Monday 7th to Friday 11th (columns %v wide)", r, col)
	}
	trip := fake.event(t, "Trip", dec(5))
	h.until("the trip in two pieces", func() bool { return len(h.rects(eventLabel(trip))) == 2 })
	pieces := h.rects(eventLabel(trip))
	slices.SortFunc(pieces, func(a, b ui.Rect) int { return int(a.Y - b.Y) })
	if !spansDays(pieces[0], dec(5), dec(6)) || !spansDays(pieces[1], dec(7), dec(8)) {
		t.Fatalf("the trip's pieces %+v are not Saturday–Sunday, then Monday–Tuesday", pieces)
	}

	// Thursday the 17th shows what fits, then "+N more", which lists the day.
	var more string
	h.until("a +N more", func() bool {
		for _, tx := range h.tt.Texts() {
			if strings.HasPrefix(tx, "+") && strings.HasSuffix(tx, " more") {
				more = tx
				return true
			}
		}
		return false
	})
	extra := fake.event(t, "Extra 6", dec(17))
	if _, ok := h.tt.Find(eventLabel(extra)); ok {
		t.Fatal("the cell shows its last event, not its +N more")
	}
	h.click(more)
	h.click(eventLabel(extra))
	h.seeExact("Thursday 17 December · 17:00 – 17:30") // the card's, not a row's label
	h.tt.Key(0, ui.KeyEscape)
	h.until("the card closed", func() bool { return !h.tt.HasExactText("Thursday 17 December · 17:00 – 17:30") })

	// The declined interview shows struck through; the others do not.
	hr := fake.event(t, "HR Interview - Mobiversite", dec(2))
	if !h.app.cal.look(hr).Declined || h.app.cal.look(gokaya).Declined {
		t.Fatal("declined is not the declined event's look alone")
	}
}

func TestCalendarWeekOverlap(t *testing.T) {
	h, fake := calHarness(t, func(f *fakeCalendars) {
		f.add(core.CalendarEvent{CalendarID: calMine, Summary: "Overlap A", Start: calAt(dec(11), 13, 0), End: calAt(dec(11), 14, 0)})
		f.add(core.CalendarEvent{CalendarID: calTasks, Summary: "Overlap B", Start: calAt(dec(11), 13, 30), End: calAt(dec(11), 14, 30)})
		f.add(core.CalendarEvent{CalendarID: calBrainy, Summary: "Overlap C", Start: calAt(dec(11), 14, 0), End: calAt(dec(11), 15, 0)})
	})
	p := h.calendarPage()
	h.tt.Key(0, ui.KeyW)
	h.until("the week", func() bool { return p.view.Peek() == calWeek })
	ra := h.rect(eventLabel(fake.event(t, "Overlap A", dec(11))))
	rb := h.rect(eventLabel(fake.event(t, "Overlap B", dec(11))))
	rc := h.rect(eventLabel(fake.event(t, "Overlap C", dec(11))))
	fri := h.rect(dayLabel(dec(11)))
	thu := h.rect(dayLabel(dec(10)))
	col := fri.X + fri.W/2 - (thu.X + thu.W/2)
	if !(rb.X > ra.X+ra.W-2) || !within2(ra.W, rb.W) || ra.W > col*0.55 {
		t.Fatalf("A %+v and B %+v are not side by side, half the column (%v) each", ra, rb, col)
	}
	if !within2(rc.X, ra.X) || !within2(rb.Y-ra.Y, theme.CalendarHour/2) || !within2(rc.Y-ra.Y, theme.CalendarHour) {
		t.Fatalf("C %+v is not in A's column %+v, an hour lower; B at %+v", rc, ra, rb)
	}
	daily := h.rect(eventLabel(fake.event(t, "Sam <> Daily", dec(11))))
	if daily.W < col*0.8 {
		t.Fatalf("an event alone %+v is not the column's width %v", daily, col)
	}
}

func TestCalendarNowLine(t *testing.T) {
	h, _ := calHarness(t)
	p := h.calendarPage()
	h.tt.Key(0, ui.KeyW)
	h.until("the week", func() bool { return p.view.Peek() == calWeek })
	line := h.rect("Now")
	thu := h.rect(dayLabel(dec(10)))
	if line.X > thu.X || line.X+line.W < thu.X+thu.W {
		t.Fatalf("the now line %+v is not across today's column (its head %+v)", line, thu)
	}
	h.advance(30 * time.Minute)
	h.until("the line half an hour lower", func() bool { return within2(h.rect("Now").Y-line.Y, theme.CalendarHour/2) })
	h.tt.Key(0, ui.KeyJ) // next week: no today, no line
	h.until("no now line", func() bool { return len(h.rects("Now")) == 0 })
}

func TestCalendarEventPopover(t *testing.T) {
	h, fake := calHarness(t)
	p := h.calendarPage()
	h.tt.Key(0, ui.KeyW)
	h.until("the week", func() bool { return p.view.Peek() == calWeek })
	eng := fake.event(t, "Daily meeting - Engineering Team", dec(10))
	h.click(eventLabel(eng))
	for _, want := range []string{"Thursday 10 December · 15:30 – 15:45", "Join with Google Meet", "meet.google.com/abc-defg-hij", "Join by phone",
		"8 guests", "5 yes, 1 no, 1 maybe, 1 awaiting", "Ömer Nuray", "Organizer", "Deniz Arslan", "You: Yes", "https://docs.example.com/eng-daily"} {
		h.see(want)
	}
	h.click("Copy link")
	if got := h.tt.Clipboard(); got != "https://meet.google.com/abc-defg-hij" {
		t.Fatalf("copied %q", got)
	}
	h.click("Join with Google Meet")
	h.until("the call opened", func() bool { return slices.Contains(h.plat.Calls(), "OpenURL https://meet.google.com/abc-defg-hij") })
	h.tt.Key(0, ui.KeyEscape)
	h.gone("8 guests")
}

func TestCalendarShowHide(t *testing.T) {
	h, fake := calHarness(t)
	h.calendarPage()
	eng := eventLabel(fake.event(t, "Daily meeting - Engineering Team", dec(10)))
	h.rect(eng)
	h.click("sam@corp.example.com")
	h.until("its events gone", func() bool { return len(h.rects(eng)) == 0 })
	if got := fake.shownCalls(); !slices.Equal(got, []string{"5=false"}) {
		t.Fatalf("SetCalendarShown calls %v", got)
	}
	h.click("sam@corp.example.com")
	h.rect(eng)

	// A calendar hidden from the start is read once shown.
	if h.tt.HasText("Day of Observance") {
		t.Fatal("a hidden calendar's event shows")
	}
	h.click("Observances")
	h.see("Day of Observance")
	if got := fake.shownCalls(); !slices.Equal(got, []string{"5=false", "5=true", "8=true"}) {
		t.Fatalf("SetCalendarShown calls %v", got)
	}
}

func TestCalendarKeys(t *testing.T) {
	h, _ := calHarness(t)
	p := h.calendarPage()
	key := func(k ui.Key, view calView, anchor time.Time) {
		t.Helper()
		h.tt.Key(0, k)
		h.until(fmt.Sprintf("view %d at %s", view, anchor.Format(time.DateOnly)), func() bool {
			return p.view.Peek() == view && p.anchor.Peek().Equal(anchor)
		})
		h.see(periodTitle(view, anchor, time.Monday))
	}
	key(ui.KeyW, calWeek, dec(10))
	key(ui.KeyJ, calWeek, dec(17))
	key(ui.KeyRight, calWeek, dec(24))
	key(ui.KeyK, calWeek, dec(17))
	key(ui.KeyT, calWeek, dec(10))
	key(ui.KeyD, calDay, dec(10))
	key(ui.KeyLeft, calDay, dec(9))
	key(ui.KeyA, calSchedule, dec(9))
	key(ui.KeyM, calMonth, dec(9))
	h.see("Week") // the title bar's view switch

	// The palette's field takes the letters itself.
	h.tt.Key(ui.Cmd, ui.KeyK)
	h.until("the palette", func() bool { return h.app.palette.open })
	h.tt.Key(0, ui.KeyD)
	h.drain()
	h.tt.Frame()
	if p.view.Peek() != calMonth {
		t.Fatal("D in the palette switched the view")
	}
}

func TestCalendarMailPanel(t *testing.T) {
	h, fake := calHarness(t)
	h.resize(1568, 900)
	ctx := context.Background()
	saved := func() bool {
		st, err := h.env.Svc.GetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.CalendarPanel
	}
	h.click("Show calendar")
	h.see("Thursday 10 December")
	h.see("in 25 min")
	h.until("the panel open saved", saved)
	for _, r := range fake.readRanges() { // today and tomorrow, not a month
		if r[0].Before(dec(10)) || r[1].After(dec(12)) {
			t.Fatalf("the panel read %v – %v", r[0], r[1])
		}
	}
	h.click("Join with Google Meet")
	h.until("the call opened", func() bool { return slices.Contains(h.plat.Calls(), "OpenURL https://meet.google.com/abc-defg-hij") })
	h.advance(25 * time.Minute)
	h.see("Now · until 15:45")
	h.click(eventLabel(fake.event(t, "Sam <> Daily", dec(11))))
	h.see("sam@studio.example.com") // the card's calendar
	h.tt.Key(0, ui.KeyEscape)
	h.gone("sam@studio.example.com")

	h.tt.Key(ui.Cmd|ui.Shift, ui.KeyC)
	h.gone("Now · until 15:45")
	h.until("the panel closed saved", func() bool { return !saved() })
	h.click("Show calendar")
	h.see("Now · until 15:45")
}

func TestCalendarOpenEvent(t *testing.T) {
	h, fake := calHarness(t)
	h.resize(1568, 900)
	eng := fake.event(t, "Daily meeting - Engineering Team", dec(15))
	h.env.Svc.Publish(events.Event{Type: events.NotificationClicked, Notification: OpenCalendar + strconv.FormatInt(eng.ID, 10)})
	h.until("the calendar page", func() bool { return h.app.route.Page == PageCalendar })
	h.seeExact("Tuesday 15 December · 15:30 – 15:45")
	h.see("8 guests")
}

func TestCalendarEmpty(t *testing.T) {
	h, _ := calHarness(t, func(f *fakeCalendars) { f.cals, f.sources, f.evs = nil, nil, nil })
	h.navigate(Route{Page: PageCalendar})
	h.click("Turn on Calendars on an account")
	h.until("the account's settings", func() bool {
		return h.app.route.Page == PageSettings && strings.HasPrefix(h.app.route.Settings, "account:")
	})
}

func TestCalendarFailingBanner(t *testing.T) {
	h, _ := calHarness(t, func(f *fakeCalendars) {
		f.sources[0].Status, f.sources[0].StatusDetail = core.CalendarStatusError, "sync_failed"
	})
	h.navigate(Route{Page: PageCalendar})
	h.see("Couldn't sync the calendars of sam@corp.example.com.")
}

func TestCalendarsChangedCoalesced(t *testing.T) {
	h, fake := calHarness(t)
	h.calendarPage()
	h.until("the calendars read", func() bool { return fake.listCount() > 0 })
	before, seen := fake.listCount(), h.app.events
	for range 3 {
		h.env.Svc.Publish(events.Event{Type: events.CalendarsChanged})
	}
	h.until("the events delivered", func() bool { return h.app.events >= seen+3 })
	if fake.listCount() != before {
		t.Fatal("read again before the burst settled")
	}
	h.advance(time.Second)
	h.until("one read", func() bool { return fake.listCount() == before+1 })
	h.advance(time.Second)
	if n := fake.listCount(); n != before+1 {
		t.Fatalf("%d reads for a burst of three", n-before)
	}
}

func TestCalendarGoogleSyncSelect(t *testing.T) {
	h, _ := calHarness(t) // the fixture's source is a Google account's
	h.calendarPage()
	h.click("Open Google’s sync settings ↗")
	h.until("Google's sync settings opened", func() bool {
		return slices.Contains(h.plat.Calls(), "OpenURL "+googleSyncSelect)
	})
}

func TestCalendarNoSyncSelectElsewhere(t *testing.T) {
	h, _ := calHarness(t, func(f *fakeCalendars) { f.sources[0].Preset = core.PresetCustom })
	h.calendarPage()
	if h.tt.HasText("Open Google’s sync settings ↗") {
		t.Fatal("Google's sync settings offered for another server")
	}
}

func TestCalendarSourceSettings(t *testing.T) {
	h, _ := calHarness(t)
	acc := h.app.accounts[0].ID
	if got := h.app.sourceSettings(core.CalendarSource{ID: 4, Account: acc}); got != h.app.accountSettings(acc) {
		t.Fatalf("a mail account's calendars: %+v", got)
	}
	if got := h.app.sourceSettings(core.CalendarSource{ID: 4}); got != (Route{Page: PageSettings, Settings: "calendar:4"}) {
		t.Fatalf("a calendar account's: %+v", got)
	}
}

// The calendar on the engine: a Google-shaped CalDAV server's calendars,
// synced by core, show on the page, the card with the call, the place and
// the recurrence in words, and the panel beside mail picks the next
// meeting as the tray does.
func TestCalendarOnCalDAV(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	h := calHarnessOf(t, nil, now)
	h.resize(1568, 900)
	monday := weekStart(day0(now), time.Monday)
	srv := h.env.StartCalDAV(t, "alice@example.com")
	srv.SeedGoogle(monday)
	ctx := context.Background()
	if _, err := h.env.Svc.AddCalendarSource(ctx, core.CalendarSourceInput{Preset: core.PresetCustom, Name: "Google", URL: srv.URL(), Username: "alice@example.com", Password: "secret"}); err != nil {
		t.Fatal(err)
	}
	var week []core.CalendarEvent
	h.until("synced", func() bool {
		evs, err := h.env.Svc.CalendarEvents(ctx, monday, addDays(monday, 7))
		week = evs
		return err == nil && slices.ContainsFunc(evs, func(ev core.CalendarEvent) bool { return ev.Summary == "Roadmap review" })
	})
	find := func(summary string) core.CalendarEvent {
		t.Helper()
		i := slices.IndexFunc(week, func(ev core.CalendarEvent) bool { return ev.Summary == summary })
		if i < 0 {
			t.Fatalf("no %q in %+v", summary, week)
		}
		return week[i]
	}
	h.navigate(Route{Page: PageCalendar})
	h.see("Holidays in Turkey")
	h.see("Colleague")
	h.tt.Key(0, ui.KeyW)
	h.until("the week", func() bool { return h.app.calendar().view.Peek() == calWeek })

	h.click(eventLabel(find("Roadmap review")))
	h.see("Join with Google Meet")
	h.see("Room 1")
	h.see("Organizer")
	h.tt.Key(0, ui.KeyEscape)
	h.gone("Join with Google Meet")

	standup := find("Standup")
	h.click(eventLabel(standup))
	d, err := h.env.Svc.GetCalendarEvent(ctx, standup.ID)
	if err != nil {
		t.Fatal(err)
	}
	words := calfmt.Recurrence(d.RRule, d.Start.In(time.Local))
	if words == "" || words == d.RRule {
		t.Fatalf("the rule %q is not in words: %q", d.RRule, words)
	}
	h.see(words)
	h.tt.Key(0, ui.KeyEscape)

	// The panel's next meeting is core's (UpcomingCalendarEvents).
	next, err := h.env.Svc.UpcomingCalendarEvents(ctx, addDays(day0(now), 2), 1)
	if err != nil {
		t.Fatal(err)
	}
	h.navigate(Route{Page: PageMail, View: core.View{Unified: "inbox"}})
	h.click("Show calendar")
	if len(next) == 0 {
		h.see("Today")
		return
	}
	h.until("the next meeting's card", func() bool {
		ev, ok := h.app.cal.nextSoon(h.clock.Now())
		return ok && ev.ID == next[0].ID
	})
	h.see(untilText(next[0], h.clock.Now()))
}

// TestCalendarShots writes the calendar's screens to $GODWIT_CALENDAR_SHOTS
// in light and dark, at 1568×900, to look at. Skipped unless it is set.
func TestCalendarShots(t *testing.T) {
	dir := os.Getenv("GODWIT_CALENDAR_SHOTS")
	if dir == "" {
		t.Skip("GODWIT_CALENDAR_SHOTS not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h, _ := calHarness(t)
	h.resize(1568, 900)
	shot := func(name string) {
		t.Helper()
		for _, dark := range []bool{false, true} {
			h.tt.SetDark(dark)
			h.tt.Frame()
			h.drain()
			h.tt.Advance(2 * theme.MotionBase)
			h.tt.Frame()
			h.tt.Advance(2 * theme.MotionBase)
			suffix := "light"
			if dark {
				suffix = "dark"
			}
			f, err := os.Create(filepath.Join(dir, name+"-"+suffix+".png"))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, h.tt.Image()); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		h.tt.SetDark(false)
		h.tt.Frame()
	}
	h.navigate(Route{Page: PageCalendar})
	h.see("Gökaya Hatırlat İş Başvurusu")
	shot("month")
	h.tt.Key(0, ui.KeyW)
	h.see("Daily meeting - Engineering Team,")
	shot("week")
	h.tt.Key(0, ui.KeyD)
	h.until("the day", func() bool { return strings.Contains(strings.Join(h.tt.Texts(), "\n"), "Thursday, 10 December 2026") })
	shot("day")
	h.tt.Key(0, ui.KeyA)
	h.see("All day")
	shot("schedule")
	h.tt.Key(0, ui.KeyW)
	h.click("Daily meeting - Engineering Team, Thursday 10 December · 15:30 – 15:45")
	h.see("5 yes, 1 no, 1 maybe, 1 awaiting")
	shot("popover")
	h.tt.Key(0, ui.KeyEscape)
	h.navigate(Route{Page: PageMail, View: core.View{Unified: "inbox"}})
	h.setLayout(func(st *core.Settings) { st.CalendarPanel = true })
	h.see("Tomorrow")
	shot("mail-panel")
}
