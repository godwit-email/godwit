package caldav

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Rule is an RRULE (RFC 5545 3.3.10). Godwit expands FREQ YEARLY, MONTHLY,
// WEEKLY, DAILY, HOURLY and MINUTELY with INTERVAL, COUNT, UNTIL, BYMONTH,
// BYYEARDAY, BYMONTHDAY, BYDAY (with ordinals), BYHOUR, BYMINUTE, BYSECOND,
// BYSETPOS and WKST; BYWEEKNO is read and ignored.
type Rule struct {
	Freq       string // YEARLY, MONTHLY, WEEKLY, DAILY, HOURLY, MINUTELY, SECONDLY
	Interval   int    // 1 when absent
	Count      int    // 0: none
	Until      *Value // nil: none
	ByDay      []WeekdayNum
	ByMonthDay []int
	ByMonth    []int
	ByYearDay  []int
	ByWeekNo   []int
	ByHour     []int
	ByMinute   []int
	BySecond   []int
	BySetPos   []int
	Wkst       time.Weekday // Monday when absent
}

// WeekdayNum is a BYDAY entry: N 0 for every such weekday, 2 for the
// second, -1 for the last.
type WeekdayNum struct {
	N   int
	Day time.Weekday
}

var weekdayCodes = map[string]time.Weekday{
	"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday,
	"TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday,
}

// ErrRule is an RRULE Godwit cannot read.
var ErrRule = errors.New("caldav: bad RRULE")

// ParseRule reads an RRULE value, "FREQ=WEEKLY;BYDAY=TU,WE,TH".
func ParseRule(s string) (*Rule, error) {
	r := &Rule{Interval: 1, Wkst: time.Monday}
	for _, part := range strings.Split(strings.TrimSpace(s), ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			if strings.TrimSpace(part) == "" {
				continue
			}
			return nil, fmt.Errorf("%w: %q", ErrRule, part)
		}
		k, v = strings.ToUpper(strings.TrimSpace(k)), strings.TrimSpace(v)
		var err error
		switch k {
		case "FREQ":
			r.Freq = strings.ToUpper(v)
		case "INTERVAL":
			r.Interval, err = strconv.Atoi(v)
			if r.Interval < 1 {
				r.Interval = 1
			}
		case "COUNT":
			r.Count, err = strconv.Atoi(v)
		case "UNTIL":
			var u Value
			u, err = parseValue(v, "", false)
			r.Until = &u
		case "BYDAY":
			for _, d := range strings.Split(v, ",") {
				d = strings.ToUpper(strings.TrimSpace(d))
				if len(d) < 2 {
					return nil, fmt.Errorf("%w: BYDAY %q", ErrRule, v)
				}
				wd, ok := weekdayCodes[d[len(d)-2:]]
				if !ok {
					return nil, fmt.Errorf("%w: BYDAY %q", ErrRule, v)
				}
				n := 0
				if num := d[:len(d)-2]; num != "" {
					if n, err = strconv.Atoi(strings.TrimPrefix(num, "+")); err != nil {
						return nil, fmt.Errorf("%w: BYDAY %q", ErrRule, v)
					}
				}
				r.ByDay = append(r.ByDay, WeekdayNum{N: n, Day: wd})
			}
		case "BYMONTHDAY":
			r.ByMonthDay, err = intList(v)
		case "BYMONTH":
			r.ByMonth, err = intList(v)
		case "BYYEARDAY":
			r.ByYearDay, err = intList(v)
		case "BYWEEKNO":
			r.ByWeekNo, err = intList(v)
		case "BYHOUR":
			r.ByHour, err = intList(v)
		case "BYMINUTE":
			r.ByMinute, err = intList(v)
		case "BYSECOND":
			r.BySecond, err = intList(v)
		case "BYSETPOS":
			r.BySetPos, err = intList(v)
		case "WKST":
			wd, ok := weekdayCodes[strings.ToUpper(v)]
			if !ok {
				return nil, fmt.Errorf("%w: WKST %q", ErrRule, v)
			}
			r.Wkst = wd
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrRule, k, err)
		}
	}
	switch r.Freq {
	case "YEARLY", "MONTHLY", "WEEKLY", "DAILY", "HOURLY", "MINUTELY", "SECONDLY":
	default:
		return nil, fmt.Errorf("%w: FREQ %q", ErrRule, r.Freq)
	}
	return r, nil
}

func intList(v string) ([]int, error) {
	var out []int
	for _, s := range strings.Split(v, ",") {
		n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(s), "+"))
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// maxPeriods bounds one expansion's periods past where it starts, so a rule
// that matches nothing (BYMONTHDAY=31;BYMONTH=2) still ends.
const maxPeriods = 100000

// each calls fn with the rule's occurrences of dtstart (a wall clock), in
// order, dtstart first, until fn returns false, COUNT is reached or a
// period begins after stop (zero: no bound). Without COUNT, periods wholly
// before from are skipped. UNTIL is the caller's: it compares instants.
func (r *Rule) each(dtstart, from, stop time.Time, fn func(time.Time) bool) {
	if !fn(dtstart) {
		return
	}
	emitted := 1
	if r.Count > 0 && emitted >= r.Count {
		return
	}
	interval := max(r.Interval, 1)
	p0 := 0
	if r.Count == 0 && from.After(dtstart) {
		p0 = max(r.periodsBetween(dtstart, from)-1, 0) / interval * interval
	}
	for p := p0; p < p0+maxPeriods*interval; p += interval {
		if !stop.IsZero() && r.periodStart(dtstart, p).After(stop) {
			return
		}
		for _, t := range r.candidates(dtstart, p) {
			if !t.After(dtstart) {
				continue
			}
			if !fn(t) {
				return
			}
			emitted++
			if r.Count > 0 && emitted >= r.Count {
				return
			}
		}
	}
}

func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func weekStart(d time.Time, wkst time.Weekday) time.Time {
	return d.AddDate(0, 0, -((int(d.Weekday()) - int(wkst) + 7) % 7))
}

func daysIn(y int, m time.Month) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// periodsBetween is how many whole periods lie from dtstart's to t's.
func (r *Rule) periodsBetween(dtstart, t time.Time) int {
	switch r.Freq {
	case "YEARLY":
		return t.Year() - dtstart.Year()
	case "MONTHLY":
		return (t.Year()-dtstart.Year())*12 + int(t.Month()) - int(dtstart.Month())
	case "WEEKLY":
		return int(weekStart(dateOf(t), r.Wkst).Sub(weekStart(dateOf(dtstart), r.Wkst)).Hours() / (24 * 7))
	case "DAILY":
		return int(dateOf(t).Sub(dateOf(dtstart)).Hours() / 24)
	case "HOURLY":
		return int(t.Sub(dtstart) / time.Hour)
	case "MINUTELY":
		return int(t.Sub(dtstart) / time.Minute)
	}
	return int(t.Sub(dtstart) / time.Second)
}

// periodStart is when period p begins (a wall clock).
func (r *Rule) periodStart(dtstart time.Time, p int) time.Time {
	switch r.Freq {
	case "YEARLY":
		return time.Date(dtstart.Year()+p, 1, 1, 0, 0, 0, 0, time.UTC)
	case "MONTHLY":
		return time.Date(dtstart.Year(), dtstart.Month()+time.Month(p), 1, 0, 0, 0, 0, time.UTC)
	case "WEEKLY":
		return weekStart(dateOf(dtstart), r.Wkst).AddDate(0, 0, 7*p)
	case "DAILY":
		return dateOf(dtstart).AddDate(0, 0, p)
	case "HOURLY":
		return dtstart.Add(time.Duration(p) * time.Hour)
	case "MINUTELY":
		return dtstart.Add(time.Duration(p) * time.Minute)
	}
	return dtstart.Add(time.Duration(p) * time.Second)
}

// candidates are period p's occurrences, sorted, BYSETPOS applied.
func (r *Rule) candidates(dt time.Time, p int) []time.Time {
	var days []time.Time
	switch r.Freq {
	case "YEARLY":
		days = r.yearDays(dt.Year()+p, dt)
	case "MONTHLY":
		m := time.Date(dt.Year(), dt.Month()+time.Month(p), 1, 0, 0, 0, 0, time.UTC)
		if len(r.ByMonth) > 0 && !slices.Contains(r.ByMonth, int(m.Month())) {
			return nil
		}
		days = r.monthDays(m.Year(), m.Month(), dt)
	case "WEEKLY":
		ws := weekStart(dateOf(dt), r.Wkst).AddDate(0, 0, 7*p)
		if len(r.ByDay) > 0 {
			for _, bd := range r.ByDay {
				days = append(days, ws.AddDate(0, 0, (int(bd.Day)-int(r.Wkst)+7)%7))
			}
		} else {
			days = append(days, ws.AddDate(0, 0, (int(dt.Weekday())-int(r.Wkst)+7)%7))
		}
		days = slices.DeleteFunc(days, func(d time.Time) bool {
			return len(r.ByMonth) > 0 && !slices.Contains(r.ByMonth, int(d.Month()))
		})
	case "DAILY":
		d := dateOf(dt).AddDate(0, 0, p)
		if r.dayAllowed(d) {
			days = []time.Time{d}
		}
	default: // HOURLY, MINUTELY, SECONDLY: one time a period, filtered
		t := r.periodStart(dt, p)
		if !r.dayAllowed(dateOf(t)) ||
			len(r.ByHour) > 0 && !slices.Contains(r.ByHour, t.Hour()) ||
			len(r.ByMinute) > 0 && !slices.Contains(r.ByMinute, t.Minute()) {
			return nil
		}
		return []time.Time{t}
	}
	out := r.times(days, dt)
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	out = slices.CompactFunc(out, func(a, b time.Time) bool { return a.Equal(b) })
	if len(r.BySetPos) == 0 {
		return out
	}
	var picked []time.Time
	for _, pos := range r.BySetPos {
		i := pos - 1
		if pos < 0 {
			i = len(out) + pos
		}
		if i >= 0 && i < len(out) {
			picked = append(picked, out[i])
		}
	}
	slices.SortFunc(picked, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(picked, func(a, b time.Time) bool { return a.Equal(b) })
}

// dayAllowed applies BYMONTH, BYMONTHDAY, BYYEARDAY and BYDAY as limits (DAILY and finer).
func (r *Rule) dayAllowed(d time.Time) bool {
	if len(r.ByMonth) > 0 && !slices.Contains(r.ByMonth, int(d.Month())) {
		return false
	}
	if len(r.ByMonthDay) > 0 {
		n, last := d.Day(), daysIn(d.Year(), d.Month())
		if !slices.ContainsFunc(r.ByMonthDay, func(md int) bool { return md == n || md < 0 && last+md+1 == n }) {
			return false
		}
	}
	if len(r.ByYearDay) > 0 {
		n, last := d.YearDay(), time.Date(d.Year(), 12, 31, 0, 0, 0, 0, time.UTC).YearDay()
		if !slices.ContainsFunc(r.ByYearDay, func(yd int) bool { return yd == n || yd < 0 && last+yd+1 == n }) {
			return false
		}
	}
	if len(r.ByDay) > 0 && !slices.ContainsFunc(r.ByDay, func(bd WeekdayNum) bool { return bd.Day == d.Weekday() }) {
		return false
	}
	return true
}

// times puts each day at BYHOUR, BYMINUTE and BYSECOND, or dt's time of day.
func (r *Rule) times(days []time.Time, dt time.Time) []time.Time {
	hours, mins, secs := r.ByHour, r.ByMinute, r.BySecond
	if len(hours) == 0 {
		hours = []int{dt.Hour()}
	}
	if len(mins) == 0 {
		mins = []int{dt.Minute()}
	}
	if len(secs) == 0 {
		secs = []int{dt.Second()}
	}
	out := make([]time.Time, 0, len(days)*len(hours)*len(mins)*len(secs))
	for _, d := range days {
		for _, h := range hours {
			for _, m := range mins {
				for _, s := range secs {
					out = append(out, time.Date(d.Year(), d.Month(), d.Day(), h, m, s, 0, time.UTC))
				}
			}
		}
	}
	return out
}

// monthDays are month m's days by BYMONTHDAY and BYDAY (ordinals within the
// month), or dt's day of the month.
func (r *Rule) monthDays(y int, m time.Month, dt time.Time) []time.Time {
	last := daysIn(y, m)
	var byMD, byD []time.Time
	for _, md := range r.ByMonthDay {
		if md < 0 {
			md = last + md + 1
		}
		if md >= 1 && md <= last {
			byMD = append(byMD, time.Date(y, m, md, 0, 0, 0, 0, time.UTC))
		}
	}
	first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	for _, bd := range r.ByDay {
		byD = append(byD, nthWeekdays(first, last, bd)...)
	}
	switch {
	case len(r.ByMonthDay) > 0 && len(r.ByDay) > 0:
		return slices.DeleteFunc(byMD, func(d time.Time) bool {
			return !slices.ContainsFunc(byD, func(x time.Time) bool { return x.Equal(d) })
		})
	case len(r.ByMonthDay) > 0:
		return byMD
	case len(r.ByDay) > 0:
		return byD
	}
	if dt.Day() > last {
		return nil
	}
	return []time.Time{time.Date(y, m, dt.Day(), 0, 0, 0, 0, time.UTC)}
}

// nthWeekdays are bd's days among the n days from first: every such weekday,
// or the Nth (from the end when negative).
func nthWeekdays(first time.Time, n int, bd WeekdayNum) []time.Time {
	off := (int(bd.Day) - int(first.Weekday()) + 7) % 7
	var all []time.Time
	for d := off; d < n; d += 7 {
		all = append(all, first.AddDate(0, 0, d))
	}
	switch {
	case bd.N == 0:
		return all
	case bd.N > 0 && bd.N <= len(all):
		return all[bd.N-1 : bd.N]
	case bd.N < 0 && -bd.N <= len(all):
		return all[len(all)+bd.N : len(all)+bd.N+1]
	}
	return nil
}

// yearDays are year y's days of a YEARLY rule.
func (r *Rule) yearDays(y int, dt time.Time) []time.Time {
	jan1 := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
	nDays := time.Date(y, 12, 31, 0, 0, 0, 0, time.UTC).YearDay()
	var out []time.Time
	switch {
	case len(r.ByMonth) > 0:
		for _, mo := range r.ByMonth {
			if mo < 1 || mo > 12 {
				continue
			}
			out = append(out, r.monthDays(y, time.Month(mo), dt)...)
		}
		if len(r.ByYearDay) > 0 {
			out = slices.DeleteFunc(out, func(d time.Time) bool { return !r.yearDayIn(d) })
		}
	case len(r.ByYearDay) > 0:
		for _, yd := range r.ByYearDay {
			if yd < 0 {
				yd = nDays + yd + 1
			}
			if yd >= 1 && yd <= nDays {
				d := jan1.AddDate(0, 0, yd-1)
				if len(r.ByDay) == 0 || slices.ContainsFunc(r.ByDay, func(bd WeekdayNum) bool { return bd.Day == d.Weekday() }) {
					out = append(out, d)
				}
			}
		}
	case len(r.ByMonthDay) > 0:
		for mo := time.January; mo <= time.December; mo++ {
			out = append(out, r.monthDays(y, mo, dt)...)
		}
	case len(r.ByDay) > 0: // ordinals within the year
		for _, bd := range r.ByDay {
			out = append(out, nthWeekdays(jan1, nDays, bd)...)
		}
	default:
		if dt.Day() <= daysIn(y, dt.Month()) {
			out = append(out, time.Date(y, dt.Month(), dt.Day(), 0, 0, 0, 0, time.UTC))
		}
	}
	return out
}

func (r *Rule) yearDayIn(d time.Time) bool {
	n, last := d.YearDay(), time.Date(d.Year(), 12, 31, 0, 0, 0, 0, time.UTC).YearDay()
	return slices.ContainsFunc(r.ByYearDay, func(yd int) bool { return yd == n || yd < 0 && last+yd+1 == n })
}
