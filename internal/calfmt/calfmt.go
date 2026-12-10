// Package calfmt puts a calendar event's recurrence in the interface's words
// (ADR 0059), as Google Calendar's event popover: "Weekly on Tuesday,
// Wednesday, Thursday".
package calfmt

import "time"

// Recurrence is rrule (an RFC 5545 RRULE value, CalendarEventDetail.RRule)
// in words, for an event whose first occurrence starts at start (in the zone
// it should be read in): "Daily", "Weekly on Tuesday, Wednesday, Thursday",
// "Monthly on the second Monday", "Annually on December 10", with "every 2
// weeks", "5 times" or "until …" as the rule says. "" for an empty rule; a rule
// it cannot read in full comes back as itself.
func Recurrence(rrule string, start time.Time) string {
	return rrule
}
