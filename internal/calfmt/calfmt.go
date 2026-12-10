// Package calfmt puts a calendar event's recurrence in the interface's words
// (ADR 0059), as Google Calendar's event popover: "Weekly on Tuesday,
// Wednesday, Thursday".
package calfmt

import (
	"slices"
	"strings"
	"time"

	mygoi18n "github.com/egoist/mygo/i18n"
	"github.com/godwit-email/godwit/internal/caldav"
	"github.com/godwit-email/godwit/internal/i18n"
)

// Recurrence is rrule (an RFC 5545 RRULE value, CalendarEventDetail.RRule)
// in words, for an event whose first occurrence starts at start (in the zone
// it should be read in): "Daily", "Weekly on Tuesday, Wednesday, Thursday",
// "Every 2 weeks on Monday", "Monthly on the second Tuesday", "Annually on
// December 10", with ", 5 times" or ", until Dec 31, 2026" as the rule says.
// "" for an empty rule; a rule it cannot put in words comes back as itself.
func Recurrence(rrule string, start time.Time) string {
	rrule = strings.TrimSpace(rrule)
	if rrule == "" {
		return ""
	}
	r, err := caldav.ParseRule(rrule)
	if err != nil {
		return rrule
	}
	s, ok := phrase(r, start)
	if !ok {
		return rrule
	}
	switch {
	case r.Count > 0:
		s = i18n.Tf("calendar.repeat.count", s, r.Count)
	case r.Until != nil:
		until := r.Until.Wall
		if r.Until.Kind == caldav.KindUTC && start.Location() != time.UTC {
			until = until.In(start.Location())
		}
		s = i18n.Tf("calendar.repeat.until", s, mygoi18n.FormatDate(i18n.Locale(), until, mygoi18n.DateOptions{Skeleton: "yMMMd"}))
	}
	return s
}

// phrase is the rule without its end, and whether Godwit can say it.
func phrase(r *caldav.Rule, start time.Time) (string, bool) {
	if len(r.ByHour) > 0 || len(r.ByMinute) > 0 || len(r.BySecond) > 0 || len(r.ByYearDay) > 0 || len(r.ByWeekNo) > 0 {
		return "", false
	}
	n := r.Interval
	switch r.Freq {
	case "DAILY":
		if len(r.ByMonth) > 0 || len(r.ByMonthDay) > 0 || len(r.BySetPos) > 0 {
			return "", false
		}
		if len(r.ByDay) > 0 {
			if n == 1 && workweek(r.ByDay) {
				return i18n.T("calendar.repeat.weekdays"), true
			}
			return weekly(r, n, start)
		}
		return i18n.Tf("calendar.repeat.daily", n), true
	case "WEEKLY":
		if len(r.ByMonth) > 0 || len(r.ByMonthDay) > 0 || len(r.BySetPos) > 0 {
			return "", false
		}
		if n == 1 && workweek(r.ByDay) {
			return i18n.T("calendar.repeat.weekdays"), true
		}
		return weekly(r, n, start)
	case "MONTHLY":
		if len(r.ByMonth) > 0 {
			return "", false
		}
		return monthly(r, n, start)
	case "YEARLY":
		return yearly(r, n, start)
	}
	return "", false
}

// workweek: Monday to Friday, every one of them.
func workweek(days []caldav.WeekdayNum) bool {
	if len(days) != 5 {
		return false
	}
	for _, d := range days {
		if d.N != 0 || d.Day == time.Saturday || d.Day == time.Sunday {
			return false
		}
	}
	return true
}

func weekdayNames() [7]string { return mygoi18n.Weekdays(i18n.Locale(), mygoi18n.Wide, false) }

func weekly(r *caldav.Rule, n int, start time.Time) (string, bool) {
	days := []time.Weekday{start.Weekday()}
	if len(r.ByDay) > 0 {
		days = days[:0]
		for _, d := range r.ByDay {
			if d.N != 0 {
				return "", false
			}
			days = append(days, d.Day)
		}
	}
	// In the week's order from its first day (WKST, Monday by default).
	slices.SortFunc(days, func(a, b time.Weekday) int {
		return (int(a)-int(r.Wkst)+7)%7 - (int(b)-int(r.Wkst)+7)%7
	})
	days = slices.Compact(days)
	names := weekdayNames()
	list := make([]string, len(days))
	for i, d := range days {
		list[i] = names[d]
	}
	return i18n.Tf("calendar.repeat.weekly", n, strings.Join(list, i18n.T("calendar.repeat.sep"))), true
}

// nth is "second Tuesday" (k 1 to 5, -1 the last) in the language's words.
func nth(k int, day time.Weekday) (string, bool) {
	if k == 0 || k > 5 || k < -1 {
		return "", false
	}
	if k < 0 {
		k = 9 // the catalog's "other": the last
	}
	return i18n.Tf("calendar.repeat.nth", k, int(day), weekdayNames()[day]), true
}

func monthly(r *caldav.Rule, n int, start time.Time) (string, bool) {
	switch {
	case len(r.ByDay) == 0 && len(r.BySetPos) == 0 && len(r.ByMonthDay) <= 1:
		day := start.Day()
		if len(r.ByMonthDay) == 1 {
			day = r.ByMonthDay[0]
		}
		switch {
		case day == -1:
			return i18n.Tf("calendar.repeat.monthly_last_day", n), true
		case day >= 1 && day <= 31:
			return i18n.Tf("calendar.repeat.monthly_day", n, day), true
		}
	case len(r.ByDay) == 1 && len(r.ByMonthDay) == 0:
		k := r.ByDay[0].N
		if len(r.BySetPos) == 1 && k == 0 {
			k = r.BySetPos[0]
		} else if len(r.BySetPos) > 0 {
			return "", false
		}
		if k == 0 { // every such weekday of the month: not a monthly phrase Godwit has
			return "", false
		}
		if s, ok := nth(k, r.ByDay[0].Day); ok {
			return i18n.Tf("calendar.repeat.monthly_nth", n, s), true
		}
	}
	return "", false
}

func yearly(r *caldav.Rule, n int, start time.Time) (string, bool) {
	if len(r.BySetPos) > 0 || len(r.ByMonth) > 1 {
		return "", false
	}
	month := start.Month()
	if len(r.ByMonth) == 1 {
		month = time.Month(r.ByMonth[0])
	}
	if month < time.January || month > time.December {
		return "", false
	}
	switch {
	case len(r.ByDay) == 0 && len(r.ByMonthDay) <= 1:
		day := start.Day()
		if len(r.ByMonthDay) == 1 {
			day = r.ByMonthDay[0]
		}
		if day < 1 || day > 31 {
			return "", false
		}
		date := time.Date(2000, month, day, 12, 0, 0, 0, time.UTC) // a leap year: Feb 29 is a date
		return i18n.Tf("calendar.repeat.yearly", n, mygoi18n.FormatDate(i18n.Locale(), date, mygoi18n.DateOptions{Skeleton: "MMMMd"})), true
	case len(r.ByDay) == 1 && len(r.ByMonthDay) == 0 && len(r.ByMonth) == 1:
		s, ok := nth(r.ByDay[0].N, r.ByDay[0].Day)
		if !ok {
			return "", false
		}
		return i18n.Tf("calendar.repeat.yearly_nth", n, s, mygoi18n.Months(i18n.Locale(), mygoi18n.Wide, false)[month-1]), true
	}
	return "", false
}
