package app

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/theme"
)

// calReloadAfter is how long a burst of CalendarsChanged (a sync's every
// calendar) waits before the calendar reads again, once.
const calReloadAfter = 400 * time.Millisecond

// calStore is the calendar's data, kept apart from the App's state that
// live.Bump follows: the calendars, the events of the months the views asked
// for, and today's and tomorrow's for the panel beside mail. A change bumps
// ver, which only the calendar's views read: reading it does not make a
// mail list anew, and a mail change does not make the calendar anew.
type calStore struct {
	a   *App
	ver *ui.Signal[uint64]

	cals        []core.Calendar
	sources     []core.CalendarSource
	calsRead    bool // cals is as last read, since the last change
	calsReading bool

	months map[time.Time]*monthRead // by the month's first day, a local midnight
	day    time.Time                // the day the months were read on: on a new one they are read again
	gen    uint64                   // bumped as what was read goes stale: a read begun before lands as stale

	// soon is the panel's: today's and tomorrow's events from day, and
	// next the timed ones under way or to come by tomorrow's end, as core
	// picks them for the next meeting (UpcomingCalendarEvents).
	soon        []core.CalendarEvent
	next        []core.CalendarEvent
	soonDay     time.Time
	soonRead    bool
	soonReading bool

	users  int         // the views showing the calendar: with none, nothing is read
	reload func() bool // the pending reread after a CalendarsChanged, nil when none
	err    error       // the newest read's error, nil once one succeeds
}

// monthRead is a month's events, as last read.
type monthRead struct {
	evs     []core.CalendarEvent
	read    bool // evs is the month's, since the last change
	loading bool
}

func newCalStore(a *App) *calStore {
	return &calStore{a: a, ver: ui.NewSignal(uint64(0)), months: map[time.Time]*monthRead{}}
}

// postQuiet runs f on the UI thread as onUI does, without a live.Bump: for
// state that has its own signals, the calendar's.
func (a *App) postQuiet(f func()) {
	a.post(func() {
		if a.ctx.Err() == nil {
			f()
		}
	})
}

// changed tells the views what changed.
func (st *calStore) changed() { st.ver.Set(st.ver.Peek() + 1) }

// use counts a view showing the calendar for as long as the component
// calling it lasts, and reads the calendars if they are not.
func (st *calStore) use() {
	st.users++
	ui.OnCleanup(func() { st.users-- })
	st.readCalendars()
}

// now is the App's clock's time, in the local zone the views lay out in.
func (st *calStore) now() time.Time { return st.a.clock.Now() }

// readCalendars reads the calendars and their sources, unless they are
// read or being read.
func (st *calStore) readCalendars() {
	if st.calsRead || st.calsReading {
		return
	}
	st.calsReading = true
	a, gen := st.a, st.gen
	go func() {
		ctx := a.ctx
		cals, err := a.svc.ListCalendars(ctx)
		var srcs []core.CalendarSource
		if err == nil {
			srcs, err = a.svc.ListCalendarSources(ctx)
		}
		a.postQuiet(func() {
			st.calsReading = false
			st.calsRead = gen == st.gen
			st.err = err
			if err == nil {
				st.cals, st.sources = cals, srcs
			}
			st.changed()
			if !st.calsRead && st.users > 0 {
				st.readCalendars()
			}
		})
	}()
}

// monthOf is the first day of d's month, a midnight in d's zone.
func monthOf(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, d.Location())
}

// need reads the months of the days from from to to (a range of
// midnights, to excluded) that are not read yet, a run of them at once, and
// on a new day all of them again.
func (st *calStore) need(from, to time.Time) {
	st.newDay()
	var missing []time.Time
	for m := monthOf(from); m.Before(to); m = m.AddDate(0, 1, 0) {
		if mo := st.months[m]; mo == nil || !mo.read && !mo.loading {
			missing = append(missing, m)
		}
	}
	for len(missing) > 0 { // each run of months one after another, in one read
		n := 1
		for n < len(missing) && missing[n].Equal(missing[n-1].AddDate(0, 1, 0)) {
			n++
		}
		st.readMonths(missing[:n])
		missing = missing[n:]
	}
}

// readMonths reads the months ms, one after another, in one call.
func (st *calStore) readMonths(ms []time.Time) {
	a, gen := st.a, st.gen
	for _, m := range ms {
		if st.months[m] == nil {
			st.months[m] = &monthRead{}
		}
		st.months[m].loading = true
	}
	from, to := ms[0], ms[len(ms)-1].AddDate(0, 1, 0)
	go func() {
		evs, err := a.svc.CalendarEvents(a.ctx, from, to)
		a.postQuiet(func() {
			st.err = err
			for _, m := range ms {
				mo := st.months[m]
				if mo == nil { // dropped meanwhile
					continue
				}
				mo.loading = false
				if err != nil {
					mo.read = true // not again until the next change: no loop of failing reads
					continue
				}
				mo.read = gen == st.gen
				next := m.AddDate(0, 1, 0)
				mo.evs = mo.evs[:0:0]
				for _, ev := range evs {
					if overlaps(ev, m, next) {
						mo.evs = append(mo.evs, ev)
					}
				}
			}
			st.changed()
		})
	}()
}

// overlaps reports whether ev falls on the days from from to to (midnights,
// to excluded): a timed one by its instants, an all-day one by its dates.
func overlaps(ev core.CalendarEvent, from, to time.Time) bool {
	first, last := evDays(ev, from.Location())
	return first.Before(to) && !last.Before(from)
}

// events are the events of the shown calendars on the days from from to
// to (midnights, to excluded), from the months read, each once: by start,
// all-day first on a tie, then by end and ID.
func (st *calStore) events(from, to time.Time) []core.CalendarEvent {
	seen := map[int64]bool{}
	var out []core.CalendarEvent
	for m := monthOf(from); m.Before(to); m = m.AddDate(0, 1, 0) {
		mo := st.months[m]
		if mo == nil {
			continue
		}
		for _, ev := range mo.evs {
			if !seen[ev.ID] && overlaps(ev, from, to) && st.shown(ev.CalendarID) {
				seen[ev.ID] = true
				out = append(out, ev)
			}
		}
	}
	sortEvents(out)
	return out
}

func sortEvents(evs []core.CalendarEvent) {
	slices.SortStableFunc(evs, func(x, y core.CalendarEvent) int {
		if x.AllDay != y.AllDay && x.Start.Equal(y.Start) {
			if x.AllDay {
				return -1
			}
			return 1
		}
		return cmp.Or(x.Start.Compare(y.Start), x.End.Compare(y.End), cmp.Compare(x.ID, y.ID))
	})
}

// loading reports whether a month of the days from from to to has not been
// read yet.
func (st *calStore) loading(from, to time.Time) bool {
	for m := monthOf(from); m.Before(to); m = m.AddDate(0, 1, 0) {
		if mo := st.months[m]; mo == nil || mo.evs == nil && !mo.read {
			return true
		}
	}
	return false
}

// needSoon reads today's and tomorrow's events for the panel beside mail,
// unless they are read or being read.
func (st *calStore) needSoon() {
	st.newDay()
	today := day0(st.now())
	if st.soonReading || st.soonRead && st.soonDay.Equal(today) {
		return
	}
	st.soonReading = true
	a, gen := st.a, st.gen
	go func() {
		evs, err := a.svc.CalendarEvents(a.ctx, today, addDays(today, 2))
		var next []core.CalendarEvent
		if err == nil {
			next, err = a.svc.UpcomingCalendarEvents(a.ctx, addDays(today, 2), calNextMax)
		}
		a.postQuiet(func() {
			st.soonReading = false
			st.err = err
			if err == nil {
				st.soon, st.next, st.soonDay = evs, next, today
			}
			st.soonRead = err != nil || gen == st.gen
			st.changed()
			if !st.soonRead && st.users > 0 {
				st.needSoon()
			}
		})
	}()
}

// calNextMax is how many of the next events the panel reads: enough to
// still have one after those ending before the next read.
const calNextMax = 20

// nextSoon is the panel's next event at now: under way or the next to
// start, of the shown calendars, as last read.
func (st *calStore) nextSoon(now time.Time) (core.CalendarEvent, bool) {
	for _, ev := range st.next {
		if ev.End.After(now) && st.shown(ev.CalendarID) {
			return ev, true
		}
	}
	return core.CalendarEvent{}, false
}

// soonEvents are the panel's events of the shown calendars, as last read.
func (st *calStore) soonEvents() []core.CalendarEvent {
	var out []core.CalendarEvent
	for _, ev := range st.soon {
		if st.shown(ev.CalendarID) {
			out = append(out, ev)
		}
	}
	return out
}

// newDay marks all read stale once the day changed since it was read:
// today's events move, and the months read near the old day may lack the
// new one's.
func (st *calStore) newDay() {
	today := day0(st.now())
	if st.day.Equal(today) {
		return
	}
	if !st.day.IsZero() {
		st.stale()
	}
	st.day = today
}

// stale marks everything read as to read again, keeping it to show until
// then: the views asking (need, needSoon) read it again.
func (st *calStore) stale() {
	st.gen++
	st.calsRead = false
	st.soonRead = false
	for _, mo := range st.months {
		mo.read = false
	}
}

// calendarsChanged follows CalendarsChanged: a burst of them reads again
// once, calReloadAfter after the first, and only what the views show.
func (st *calStore) calendarsChanged() {
	if st.reload != nil {
		return
	}
	a := st.a
	st.reload = a.clock.AfterFunc(calReloadAfter, func() {
		a.postQuiet(func() {
			st.reload = nil
			st.refetch()
		})
	})
}

// refetch reads again what the views show: the rest when they next ask.
func (st *calStore) refetch() {
	st.stale()
	if st.users > 0 {
		st.readCalendars()
	}
	st.changed() // the views' Watch asks for their months again
}

// calendar is calendar id, as last read.
func (st *calStore) calendar(id int64) (core.Calendar, bool) {
	i := slices.IndexFunc(st.cals, func(c core.Calendar) bool { return c.ID == id })
	if i < 0 {
		return core.Calendar{}, false
	}
	return st.cals[i], true
}

// shown reports whether calendar id's events show: its checkbox, or
// true for one not read yet.
func (st *calStore) shown(id int64) bool {
	c, ok := st.calendar(id)
	return !ok || c.Shown
}

// setShown turns calendar id's checkbox: its events go at once, and come
// back once read again after the Service says.
func (st *calStore) setShown(id int64, on bool) {
	i := slices.IndexFunc(st.cals, func(c core.Calendar) bool { return c.ID == id })
	if i < 0 || st.cals[i].Shown == on {
		return
	}
	st.cals[i].Shown = on
	st.changed()
	a := st.a
	go func() {
		err := a.svc.SetCalendarShown(a.ctx, id, on)
		a.postQuiet(func() {
			if err != nil {
				if j := slices.IndexFunc(st.cals, func(c core.Calendar) bool { return c.ID == id }); j >= 0 {
					st.cals[j].Shown = !on
				}
				st.changed()
				a.toastErr(err)
				return
			}
			if on {
				st.refetch() // a hidden calendar's events were not read
			}
		})
	}()
}

// color is ev's fill: its own color, else its calendar's, else the palette's
// by the calendar's ID.
func (st *calStore) color(ev core.CalendarEvent) s.Color {
	if ev.Color != "" {
		return theme.CalendarColor(ev.Color, ev.CalendarID)
	}
	c, _ := st.calendar(ev.CalendarID)
	return theme.CalendarColor(c.Color, ev.CalendarID)
}

// look is how ev shows: filled once the user said yes or was not asked,
// edged while maybe or not answered, struck through once declined.
func (st *calStore) look(ev core.CalendarEvent) kit.EventLook {
	l := kit.EventLook{Color: st.color(ev)}
	switch ev.SelfStatus {
	case core.AttendeeDeclined:
		l.Declined = true
	case core.AttendeeTentative, core.AttendeeNeedsAction:
		l.Hollow = true
	}
	if ev.Status == core.EventTentative {
		l.Hollow = true
	}
	return l
}

// hasCalendars reports whether any calendar is connected, once read.
func (st *calStore) hasCalendars() bool { return len(st.cals) > 0 }

// hasGoogle reports whether a source is a Google account's.
func (st *calStore) hasGoogle() bool {
	return slices.ContainsFunc(st.sources, func(src core.CalendarSource) bool { return src.Preset == core.PresetGoogle })
}

// failing are the sources whose last sync failed.
func (st *calStore) failing() []core.CalendarSource {
	var out []core.CalendarSource
	for _, src := range st.sources {
		if src.Status == core.CalendarStatusError || src.Status == core.CalendarStatusReauth {
			out = append(out, src)
		}
	}
	return out
}

// detail reads event id's popover in full, with its guests' avatars.
func (st *calStore) detail(id int64, done func(core.CalendarEventDetail, map[string]ui.ImageSource, error)) {
	a := st.a
	go func() {
		ctx := a.ctx
		d, err := a.svc.GetCalendarEvent(ctx, id)
		var imgs map[string]ui.ImageSource
		if err == nil && len(d.Attendees) > 0 {
			imgs = guestAvatars(ctx, a, d.Attendees)
		}
		a.postQuiet(func() { done(d, imgs, err) })
	}()
}

// guestAvatars are the guests' avatars by address, as the contacts page
// reads them (an address book's photo, else a sender's avatar).
func guestAvatars(ctx context.Context, a *App, guests []core.CalendarAttendee) map[string]ui.ImageSource {
	var addrs []string
	for _, g := range guests {
		if g.Email != "" {
			addrs = append(addrs, strings.ToLower(g.Email))
		}
	}
	if len(addrs) == 0 {
		return nil
	}
	got, err := a.svc.ContactAvatars(ctx, addrs)
	if err != nil {
		return nil // shortcut: initials, as a contact without a photo
	}
	out := map[string]ui.ImageSource{}
	for i, av := range got {
		if i < len(addrs) && len(av.Data) > 0 {
			if img, err := avatarImage(av); err == nil {
				out[addrs[i]] = img
			}
		}
	}
	return out
}
