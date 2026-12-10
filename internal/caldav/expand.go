package caldav

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Object is one calendar object resource (one href): its VEVENTs, a
// recurring event's master with its overrides (RECURRENCE-ID), and the zones
// they are written in.
type Object struct {
	Events []*Component
	Zones  *Zones
}

// ParseObject reads a calendar object resource. local is the zone of
// floating times (nil: time.Local).
func ParseObject(doc string, local *time.Location) (*Object, error) {
	top, err := Parse(doc)
	if err != nil {
		return nil, err
	}
	var cal *Component
	for _, c := range top {
		if c.Name == "VCALENDAR" {
			cal = c
			break
		}
	}
	if cal == nil {
		return nil, ErrICalendar
	}
	o := &Object{Zones: NewZones(cal, local)}
	for _, c := range cal.Children {
		if c.Name == "VEVENT" {
			o.Events = append(o.Events, c)
		}
	}
	return o, nil
}

// Occurrence is one instance of an event within a window.
type Occurrence struct {
	// Event is the VEVENT it takes its properties from: the master, or the
	// override of this instance.
	Event *Component
	// UID is the event's; Key is the instance's original start (its
	// RECURRENCE-ID), as an instant (a date at 00:00 UTC).
	UID string
	Key time.Time
	// Start and End are instants; an all-day one's are dates at 00:00 UTC.
	Start, End time.Time
	AllDay     bool
	Recurring  bool
	// TZ is the IANA zone the instance is written in, "" for UTC, floating or a date.
	TZ string
	// RRule is the master's RRULE value, "" for a one-off.
	RRule string
}

// Window is [From, To): instants.
type Window struct{ From, To time.Time }

// overlaps reports whether [s, e) meets w; a zero-length event at From counts.
func (w Window) overlaps(s, e time.Time, allDay bool) bool {
	from, to := w.From, w.To
	if allDay { // dates: a day more on each side, for the reader's zone
		from, to = from.Add(-24*time.Hour), to.Add(24*time.Hour)
	}
	return s.Before(to) && (e.After(from) || !s.Before(from))
}

// Expand returns the object's occurrences that meet w, in order of start,
// at most limit (0: no limit). Cancelled events and instances, EXDATEs and
// moved instances' original times are left out; RDATEs and overrides are in.
func (o *Object) Expand(w Window, limit int) []Occurrence {
	byUID := map[string][]*Component{}
	var uids []string
	for _, e := range o.Events {
		uid := strings.TrimSpace(e.Text("UID"))
		if _, ok := byUID[uid]; !ok {
			uids = append(uids, uid)
		}
		byUID[uid] = append(byUID[uid], e)
	}
	var out []Occurrence
	for _, uid := range uids {
		out = append(out, o.expandUID(uid, byUID[uid], w, limit)...)
	}
	slices.SortStableFunc(out, func(a, b Occurrence) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(a.UID, b.UID)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

type timing struct {
	start  Value
	startI time.Time
	dur    time.Duration
	allDay bool
	tz     string
}

// timingOf reads an event's DTSTART and its length (DTEND or DURATION).
// fallback is the length when it has neither (an override's: its master's).
func (o *Object) timingOf(e *Component, fallback *time.Duration) (timing, bool) {
	vals, err := propValues(e.Get("DTSTART"))
	if err != nil || len(vals) == 0 {
		return timing{}, false
	}
	t := timing{start: vals[0], allDay: vals[0].IsDate()}
	t.startI = o.Zones.Instant(t.start)
	t.tz = o.Zones.ZoneName(t.start)
	switch {
	case e.Get("DTEND") != nil:
		if ends, err := propValues(e.Get("DTEND")); err == nil && len(ends) > 0 {
			if t.allDay {
				t.dur = ends[0].Wall.Sub(t.start.Wall)
			} else {
				t.dur = o.Zones.Instant(ends[0]).Sub(t.startI)
			}
		}
	case e.Get("DURATION") != nil:
		t.dur, _ = parseDuration(e.Text("DURATION"))
	case fallback != nil:
		t.dur = *fallback
	case t.allDay:
		t.dur = 24 * time.Hour
	}
	if t.dur < 0 {
		t.dur = 0
	}
	if t.allDay && t.dur < 24*time.Hour {
		t.dur = 24 * time.Hour
	}
	return t, true
}

func cancelled(e *Component) bool {
	return strings.EqualFold(strings.TrimSpace(e.Text("STATUS")), "CANCELLED")
}

// instant reads a RECURRENCE-ID or EXDATE value as the key it matches: an
// instant, a date at 00:00 UTC for an all-day master.
func (o *Object) key(v Value, allDay bool) time.Time {
	if allDay {
		return dateOf(v.Wall)
	}
	if v.IsDate() { // a date against a timed master: its day, in the master's terms
		return v.Wall
	}
	return o.Zones.Instant(v)
}

func (o *Object) expandUID(uid string, comps []*Component, w Window, limit int) []Occurrence {
	var master *Component
	overrides := map[time.Time]*Component{}
	var loose []*Component // overrides before the master is known
	for _, c := range comps {
		if c.Get("RECURRENCE-ID") == nil {
			if master == nil {
				master = c
			}
			continue
		}
		loose = append(loose, c)
	}
	var out []Occurrence
	add := func(e *Component, key time.Time, t timing, recurring bool, rrule string) {
		end := t.startI.Add(t.dur)
		if !w.overlaps(t.startI, end, t.allDay) {
			return
		}
		out = append(out, Occurrence{Event: e, UID: uid, Key: key, Start: t.startI, End: end, AllDay: t.allDay, Recurring: recurring, TZ: t.tz, RRule: rrule})
	}
	if master == nil { // only instances: the server sent them alone, or expanded them
		for _, c := range loose {
			if cancelled(c) {
				continue
			}
			if t, ok := o.timingOf(c, nil); ok {
				rid, _ := propValues(c.Get("RECURRENCE-ID"))
				key := t.startI
				if len(rid) > 0 {
					key = o.key(rid[0], t.allDay)
				}
				add(c, key, t, true, "")
			}
		}
		return out
	}
	mt, ok := o.timingOf(master, nil)
	if !ok || cancelled(master) {
		return nil
	}
	for _, c := range loose {
		if rid, err := propValues(c.Get("RECURRENCE-ID")); err == nil && len(rid) > 0 {
			overrides[o.key(rid[0], mt.allDay)] = c
		}
	}
	rrule := ""
	var rule *Rule
	if p := master.Get("RRULE"); p != nil {
		if r, err := ParseRule(p.Value); err == nil {
			rule, rrule = r, strings.TrimSpace(p.Value)
		}
	}
	rdates := master.All("RDATE")
	recurring := rule != nil || len(rdates) > 0
	if !recurring {
		if len(overrides) == 0 {
			add(master, mt.startI, mt, false, "")
			return out
		}
		recurring = true // a lone override of a one-off: treat as an instance
	}

	// The keys: the rule's, RDATEs, less EXDATEs.
	keys := map[time.Time]bool{}
	var order []time.Time
	push := func(k time.Time) {
		if !keys[k] {
			keys[k] = true
			order = append(order, k)
		}
	}
	toKey := func(wall time.Time) time.Time {
		return o.key(Value{Wall: wall, Kind: mt.start.Kind, TZID: mt.start.TZID}, mt.allDay)
	}
	margin := mt.dur + 48*time.Hour
	if rule != nil {
		from := w.From.Add(-margin).UTC()
		stopWall := w.To.Add(48 * time.Hour).UTC()
		until := time.Time{}
		untilDate := false
		if rule.Until != nil {
			untilDate = rule.Until.IsDate()
			switch {
			case untilDate:
				until = rule.Until.Wall
			case rule.Until.Kind == KindUTC:
				until = rule.Until.Wall
			default: // floating or zoned UNTIL: in the master's terms
				until = o.Zones.Instant(Value{Wall: rule.Until.Wall, Kind: mt.start.Kind, TZID: mt.start.TZID})
			}
		}
		n := 0
		rule.each(mt.start.Wall, from, stopWall, func(wall time.Time) bool {
			if wall.After(stopWall) {
				return false
			}
			if !until.IsZero() {
				if untilDate && dateOf(wall).After(until) {
					return false
				}
				if !untilDate && toKey(wall).After(until) {
					return false
				}
			}
			n++
			if limit > 0 && n > 4*limit+1000 {
				return false
			}
			push(toKey(wall))
			return true
		})
	} else {
		push(mt.startI)
	}
	for _, p := range rdates {
		vals, _ := propValues(&p)
		for _, v := range vals {
			push(o.key(v, mt.allDay))
		}
	}
	excluded := map[time.Time]bool{}
	for _, p := range master.All("EXDATE") {
		vals, _ := propValues(&p)
		for _, v := range vals {
			k := o.key(v, mt.allDay)
			delete(keys, k)
			excluded[k] = true
		}
	}
	slices.SortFunc(order, func(a, b time.Time) int { return a.Compare(b) })
	used := map[time.Time]bool{}
	for _, k := range order {
		if !keys[k] {
			continue
		}
		if ov := overrides[k]; ov != nil {
			used[k] = true
			if cancelled(ov) {
				continue
			}
			if t, ok := o.timingOf(ov, &mt.dur); ok {
				add(ov, k, t, true, rrule)
			}
			continue
		}
		t := mt
		t.startI = k
		add(master, k, t, true, rrule)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	// Overrides of instances the rule does not make (moved there by
	// THISANDFUTURE, or an RDATE the master lost): shown as they are.
	for k, ov := range overrides {
		if used[k] || keys[k] || excluded[k] || cancelled(ov) { // keys[k]: past limit
			continue
		}
		if t, ok := o.timingOf(ov, &mt.dur); ok {
			add(ov, k, t, true, rrule)
		}
	}
	return out
}

// parseDuration reads an RFC 5545 duration: [+-]P[nW][nD][T[nH][nM][nS]].
func parseDuration(s string) (time.Duration, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimLeft(s, "+-")
	if !strings.HasPrefix(s, "P") {
		return 0, false
	}
	s = s[1:]
	var d time.Duration
	inTime := false
	num := ""
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			num += string(r)
		case r == 'T':
			inTime = true
		default:
			n, err := strconv.Atoi(num)
			if err != nil {
				return 0, false
			}
			num = ""
			switch {
			case r == 'W':
				d += time.Duration(n) * 7 * 24 * time.Hour
			case r == 'D':
				d += time.Duration(n) * 24 * time.Hour
			case r == 'H' && inTime:
				d += time.Duration(n) * time.Hour
			case r == 'M' && inTime:
				d += time.Duration(n) * time.Minute
			case r == 'S' && inTime:
				d += time.Duration(n) * time.Second
			default:
				return 0, false
			}
		}
	}
	if neg {
		d = -d
	}
	return d, true
}
