package app

import (
	"cmp"
	"slices"
	"time"

	"github.com/godwit-email/godwit/core"
)

// The calendar's layouts, apart from the view so a test can check them: the
// days an event covers, the lanes of a month's week row, the columns of a
// day's overlapping events.

// day0 is midnight of t's day, in t's zone.
func day0(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// addDays is d moved n days on, at midnight: AddDate keeps the wall clock
// across a change of daylight saving time, where adding 24 hours would not.
func addDays(d time.Time, n int) time.Time { return d.AddDate(0, 0, n) }

// daysBetween counts the days from a to b, both midnights of one zone.
func daysBetween(a, b time.Time) int {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	ua := time.Date(ay, am, ad, 0, 0, 0, 0, time.UTC)
	ub := time.Date(by, bm, bd, 0, 0, 0, 0, time.UTC)
	return int(ub.Sub(ua).Hours() / 24)
}

// weekStart is the first day of d's week, first being the first weekday.
func weekStart(d time.Time, first time.Weekday) time.Time {
	return addDays(day0(d), -((int(d.Weekday()) - int(first) + 7) % 7))
}

// evDays are the first and the last day ev covers, as midnights in loc. An
// all-day event's dates are its own, whatever the zone (00:00 UTC of its
// first day and of the day after its last); a timed one ends on the day
// before an end at midnight.
func evDays(ev core.CalendarEvent, loc *time.Location) (first, last time.Time) {
	if ev.AllDay {
		first = time.Date(ev.Start.Year(), ev.Start.Month(), ev.Start.Day(), 0, 0, 0, 0, loc)
		end := time.Date(ev.End.Year(), ev.End.Month(), ev.End.Day(), 0, 0, 0, 0, loc)
		last = addDays(end, -1)
		if last.Before(first) {
			last = first
		}
		return first, last
	}
	s, e := ev.Start.In(loc), ev.End.In(loc)
	first = day0(s)
	if !e.After(s) {
		return first, first
	}
	return first, day0(e.Add(-time.Nanosecond))
}

// spans reports whether ev is drawn as a bar across its days, in a month's
// row (all day, or over more than one day) or, long, in the all-day row of
// a week (all day, or a day or longer).
func spans(ev core.CalendarEvent, loc *time.Location, week bool) bool {
	if ev.AllDay {
		return true
	}
	if week {
		return ev.End.Sub(ev.Start) >= 24*time.Hour
	}
	first, last := evDays(ev, loc)
	return last.After(first)
}

// onDay reports whether ev covers day d (a midnight in loc).
func onDay(ev core.CalendarEvent, d time.Time) bool {
	first, last := evDays(ev, d.Location())
	return !d.Before(first) && !d.After(last)
}

// dayEvents are evs on day d, in the order a day's list shows them: the
// bars first, the longest first, then by start.
func dayEvents(evs []core.CalendarEvent, d time.Time) []core.CalendarEvent {
	var out []core.CalendarEvent
	for _, ev := range evs {
		if onDay(ev, d) {
			out = append(out, ev)
		}
	}
	slices.SortStableFunc(out, func(x, y core.CalendarEvent) int {
		bx, by := spans(x, d.Location(), false), spans(y, d.Location(), false)
		if bx != by {
			if bx {
				return -1
			}
			return 1
		}
		return cmp.Or(x.Start.Compare(y.Start), y.End.Compare(x.End), cmp.Compare(x.ID, y.ID))
	})
	return out
}

// lanePiece is an event in a row of days (a month's week, a week's all-day
// row): from column col, span days wide, in lane slot; cutL and cutR say it
// goes on before or after what shows of it.
type lanePiece struct {
	ev         core.CalendarEvent
	col, span  int
	slot       int
	bar        bool
	cutL, cutR bool
}

// rowLayout is a row of days' pieces that show, and how many more each day
// has than show (its "+N more").
type rowLayout struct {
	pieces []lanePiece
	more   []int
}

// layoutRow lays the events of the days from start, n of them, in lanes of
// at most slots (0 or less: as many as they take): the bars first, the
// longest first, each in the first lane free on all its days, then each
// day's other events by start in the lanes left. A day with more than fit
// shows slots-1 and a "+N more" in the last lane; a bar shows on the days
// its lane does. onlyBars leaves out events that are not bars (a week's
// all-day row); week is spans' week.
func layoutRow(evs []core.CalendarEvent, start time.Time, n, slots int, onlyBars, week bool) rowLayout {
	loc := start.Location()
	type item struct {
		ev         core.CalendarEvent
		c0, c1     int
		bar        bool
		cutL, cutR bool
		slot       int
	}
	var items []item
	for _, ev := range evs {
		first, last := evDays(ev, loc)
		c0, c1 := daysBetween(start, first), daysBetween(start, last)
		if c1 < 0 || c0 >= n {
			continue
		}
		bar := spans(ev, loc, week)
		if onlyBars && !bar {
			continue
		}
		it := item{ev: ev, c0: max(c0, 0), c1: min(c1, n-1), bar: bar, cutL: c0 < 0, cutR: c1 >= n}
		if !bar { // a timed event that is no bar shows on its first day
			it.c1 = it.c0
		}
		items = append(items, it)
	}
	slices.SortStableFunc(items, func(x, y item) int {
		if x.bar != y.bar {
			if x.bar {
				return -1
			}
			return 1
		}
		if x.bar {
			return cmp.Or(cmp.Compare(x.c0, y.c0), cmp.Compare(y.c1-y.c0, x.c1-x.c0), x.ev.Start.Compare(y.ev.Start), cmp.Compare(x.ev.ID, y.ev.ID))
		}
		return cmp.Or(cmp.Compare(x.c0, y.c0), x.ev.Start.Compare(y.ev.Start), y.ev.End.Compare(x.ev.End), cmp.Compare(x.ev.ID, y.ev.ID))
	})
	taken := make([][]bool, n) // by day, by lane
	free := func(c0, c1, s int) bool {
		for c := c0; c <= c1; c++ {
			if s < len(taken[c]) && taken[c][s] {
				return false
			}
		}
		return true
	}
	for i := range items {
		it := &items[i]
		s := 0
		for !free(it.c0, it.c1, s) {
			s++
		}
		it.slot = s
		for c := it.c0; c <= it.c1; c++ {
			for len(taken[c]) <= s {
				taken[c] = append(taken[c], false)
			}
			taken[c][s] = true
		}
	}
	// The lanes each day shows: all it uses when they fit, else slots-1.
	limit := make([]int, n)
	for c := range n {
		limit[c] = len(taken[c])
		if slots > 0 && len(taken[c]) > slots {
			limit[c] = max(slots-1, 0)
		}
	}
	out := rowLayout{more: make([]int, n)}
	for _, it := range items {
		runFrom := -1
		flush := func(to int) { // the days runFrom…to-1 show it
			if runFrom < 0 {
				return
			}
			out.pieces = append(out.pieces, lanePiece{ev: it.ev, col: runFrom, span: to - runFrom, slot: it.slot, bar: it.bar,
				cutL: runFrom > it.c0 || it.cutL, cutR: to-1 < it.c1 || it.cutR})
			runFrom = -1
		}
		for c := it.c0; c <= it.c1; c++ {
			if it.slot < limit[c] {
				if runFrom < 0 {
					runFrom = c
				}
				continue
			}
			out.more[c]++
			flush(c)
		}
		flush(it.c1 + 1)
	}
	return out
}

// lanes is how many lanes a row's pieces take.
func (l rowLayout) lanes() int {
	n := 0
	for _, p := range l.pieces {
		n = max(n, p.slot+1)
	}
	return n
}

// timedBlock is a timed event's block in a day's column: from minute top
// to minute bottom of the day, in column col of cols side by side.
type timedBlock struct {
	ev          core.CalendarEvent
	top, bottom float64 // minutes from the day's midnight
	col, cols   int
}

// minBlock is the least length a block lays out at, in minutes: shorter
// events still take a line, and overlap what it covers.
const minBlock = 20

// layoutDay lays out the timed events of day d (a midnight) that are no
// bars in a week (spans), each clipped to the day: the classic partition of
// intervals, each run of events that overlap one another (a cluster) in as
// many columns as it needs at once, an event in the first column free when
// it starts, all of the cluster's as wide as its column count.
func layoutDay(evs []core.CalendarEvent, d time.Time) []timedBlock {
	loc := d.Location()
	next := addDays(d, 1)
	var bs []timedBlock
	for _, ev := range evs {
		if spans(ev, loc, true) || !ev.Start.Before(next) || !ev.End.After(d) && ev.Start.Before(d) {
			continue // a bar, or not on d (an event of no length shows where it starts)
		}
		s, e := ev.Start.In(loc), ev.End.In(loc)
		if s.Before(d) {
			s = d
		}
		if e.After(next) {
			e = next
		}
		top := s.Sub(d).Minutes()
		bottom := max(e.Sub(d).Minutes(), top)
		bs = append(bs, timedBlock{ev: ev, top: top, bottom: bottom})
	}
	slices.SortStableFunc(bs, func(x, y timedBlock) int {
		return cmp.Or(cmp.Compare(x.top, y.top), cmp.Compare(y.bottom, x.bottom), cmp.Compare(x.ev.ID, y.ev.ID))
	})
	var cols []float64 // each column's end, in the cluster under way
	from, clusterEnd := 0, -1.0
	end := func(b timedBlock) float64 { return max(b.bottom, b.top+minBlock) }
	closeCluster := func(to int) {
		for i := from; i < to; i++ {
			bs[i].cols = len(cols)
		}
	}
	for i := range bs {
		b := &bs[i]
		if b.top >= clusterEnd {
			closeCluster(i)
			cols, from = cols[:0], i
		}
		col := slices.IndexFunc(cols, func(e float64) bool { return e <= b.top })
		if col < 0 {
			col = len(cols)
			cols = append(cols, 0)
		}
		cols[col] = end(*b)
		b.col = col
		clusterEnd = max(clusterEnd, end(*b))
	}
	closeCluster(len(bs))
	return bs
}
