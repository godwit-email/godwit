package i18n

import (
	"time"

	mygoi18n "github.com/egoist/mygo/i18n"
)

// regionKnown is the regional formats SetRegion recorded, and whether it
// recorded any (its hour cycle says so).
func regionKnown() (mygoi18n.Region, bool) {
	r, _ := region.Load().(mygoi18n.Region)
	return r, r.HourCycle == 12 || r.HourCycle == 24
}

// formatLocale is the locale dates are written in: the interface's language
// with the system's regional formats (Region.FormatLocale), or the language
// alone while the system named none.
func formatLocale() string {
	if r, ok := regionKnown(); ok {
		return r.FormatLocale(Locale())
	}
	return Locale()
}

// FirstWeekday is the day the user's weeks start on: the system's regional
// formats', or, until SetRegion says, the interface locale's (CLDR: Monday
// for en-GB, de, tr, zh-CN; Sunday for en).
func FirstWeekday() time.Weekday {
	if r, ok := regionKnown(); ok {
		return r.FirstWeekday
	}
	return mygoi18n.FirstWeekday(Locale())
}

// FormatSkeleton writes t's date, in t's own zone, with the fields of a CLDR
// skeleton ("yMMMM" December 2026, "MMMMEEEEd" Thursday, December 10), in
// the interface's language and the system's regional formats. Times go
// through FormatTime, which follows the system's hour cycle.
func FormatSkeleton(t time.Time, skeleton string) string {
	return mygoi18n.FormatDate(formatLocale(), t, mygoi18n.DateOptions{Skeleton: skeleton})
}

// FormatDateSpan writes the days from a to b (both included) with the
// fields of a skeleton, once what they share: "Dec 7 – 13, 2026",
// "Nov 30 – Dec 6, 2026".
func FormatDateSpan(a, b time.Time, skeleton string) string {
	return mygoi18n.FormatDateRange(formatLocale(), a, b, mygoi18n.DateOptions{Skeleton: skeleton})
}

// FormatTimeRange writes the times from a to b of one day in the system's
// hour cycle: "15:30 – 15:45", or "3:30 – 3:45 PM" in 12 hours.
func FormatTimeRange(a, b time.Time) string {
	if r, ok := regionKnown(); ok && r.HourCycle == 12 {
		return mygoi18n.FormatDateRange(r.FormatLocale(Locale()), a, b, mygoi18n.DateOptions{Skeleton: "jm"})
	}
	return FormatTime(a) + " – " + FormatTime(b.In(a.Location()))
}

// FormatHour is the label of an hour of a day's grid in the system's hour
// cycle: "09:00", or "9 AM" in 12 hours.
func FormatHour(t time.Time) string {
	if r, ok := regionKnown(); ok && r.HourCycle == 12 {
		return mygoi18n.FormatDate(r.FormatLocale(Locale()), t, mygoi18n.DateOptions{Skeleton: "j"})
	}
	return t.Format("15:04")
}

// Weekdays are the names of the days of the week in the interface's
// language, by time.Weekday (Sunday first), abbreviated: "Mon", "Pzt", "周一".
func Weekdays() [7]string {
	return mygoi18n.Weekdays(formatLocale(), mygoi18n.Abbreviated, true)
}
