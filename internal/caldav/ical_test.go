package caldav

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func crlf(s string) string { return strings.ReplaceAll(strings.TrimLeft(s, "\n"), "\n", "\r\n") }

func TestParseUnfoldsAndUnescapes(t *testing.T) {
	doc := crlf(`
BEGIN:VCALENDAR
BEGIN:VEVENT
UID:a@x
SUMMARY:Planning\, Q1\; review \\ notes\nline two
DESCRIPTION:a long line that is fol
 ded in the mid
	dle
ATTENDEE;CN="Doe, Jane";PARTSTAT=ACCEPTED;X-NOTE=^'quoted^':mailto:jane@example.com
END:VEVENT
END:VCALENDAR
`)
	top, err := Parse(doc)
	require.NoError(t, err)
	require.Len(t, top, 1)
	ev := top[0].Children[0]
	assert.Equal(t, "Planning, Q1; review \\ notes\nline two", ev.Text("SUMMARY"))
	assert.Equal(t, "a long line that is folded in the middle", ev.Text("DESCRIPTION"))
	at := ev.Get("ATTENDEE")
	require.NotNil(t, at)
	assert.Equal(t, "Doe, Jane", at.Param("CN"))
	assert.Equal(t, "ACCEPTED", at.Param("PARTSTAT"))
	assert.Equal(t, `"quoted"`, at.Param("X-NOTE"))
	assert.Equal(t, "mailto:jane@example.com", at.Value)

	_, err = Parse("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nEND:VCALENDAR\r\n")
	assert.Error(t, err, "an END that does not close the open component")
	_, err = Parse("hello")
	assert.Error(t, err)
}

func mustObject(t *testing.T, doc string) *Object {
	t.Helper()
	o, err := ParseObject(crlf(doc), time.UTC)
	require.NoError(t, err)
	return o
}

func ist() *time.Location {
	l, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		panic(err)
	}
	return l
}

// weekly is Google's shape of a weekly meeting on Tuesday, Wednesday and
// Thursday at 10:00 Istanbul time, with one instance moved and one cancelled.
const weekly = `
BEGIN:VCALENDAR
PRODID:-//Google Inc//Google Calendar 70.9054//EN
VERSION:2.0
BEGIN:VTIMEZONE
TZID:Europe/Istanbul
X-LIC-LOCATION:Europe/Istanbul
BEGIN:STANDARD
TZOFFSETFROM:+0300
TZOFFSETTO:+0300
TZNAME:GMT+3
DTSTART:19700101T000000
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:20261201T100000
DTEND;TZID=Europe/Istanbul:20261201T103000
RRULE:FREQ=WEEKLY;BYDAY=TU,WE,TH
EXDATE;TZID=Europe/Istanbul:20261210T100000
UID:standup@google.com
SUMMARY:Standup
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:20261209T140000
DTEND;TZID=Europe/Istanbul:20261209T143000
RECURRENCE-ID;TZID=Europe/Istanbul:20261209T100000
UID:standup@google.com
SUMMARY:Standup (moved)
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:20261208T100000
DTEND;TZID=Europe/Istanbul:20261208T103000
RECURRENCE-ID;TZID=Europe/Istanbul:20261208T100000
UID:standup@google.com
STATUS:CANCELLED
SUMMARY:Standup
END:VEVENT
END:VCALENDAR
`

func starts(occ []Occurrence, loc *time.Location) []string {
	var out []string
	for _, o := range occ {
		if o.AllDay {
			out = append(out, o.Start.Format("2006-01-02")+"/"+o.End.Format("2006-01-02"))
			continue
		}
		out = append(out, o.Start.In(loc).Format("Mon 01-02 15:04"))
	}
	return out
}

func TestExpandWeeklyWithOverrides(t *testing.T) {
	o := mustObject(t, weekly)
	l := ist()
	occ := o.Expand(Window{time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2026, 12, 18, 0, 0, 0, 0, l)}, 0)
	assert.Equal(t, []string{
		"Tue 12-01 10:00", "Wed 12-02 10:00", "Thu 12-03 10:00",
		// 12-08 cancelled; 12-09 moved to 14:00; 12-10 excluded
		"Wed 12-09 14:00",
		"Tue 12-15 10:00", "Wed 12-16 10:00", "Thu 12-17 10:00",
	}, starts(occ, l))
	moved := occ[3]
	assert.Equal(t, "Standup (moved)", moved.Event.Text("SUMMARY"))
	assert.Equal(t, time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC), moved.Key, "keyed by its original start")
	assert.Equal(t, 30*time.Minute, moved.End.Sub(moved.Start))
	for _, x := range occ {
		assert.True(t, x.Recurring)
		assert.Equal(t, "FREQ=WEEKLY;BYDAY=TU,WE,TH", x.RRule)
		assert.Equal(t, "Europe/Istanbul", x.TZ)
	}
	// A window far ahead starts where it should, without walking from DTSTART.
	far := o.Expand(Window{time.Date(2027, 11, 1, 0, 0, 0, 0, l), time.Date(2027, 11, 6, 0, 0, 0, 0, l)}, 0)
	assert.Equal(t, []string{"Tue 11-02 10:00", "Wed 11-03 10:00", "Thu 11-04 10:00"}, starts(far, l))
}

func TestExpandServerExpandedInstances(t *testing.T) {
	// What a server that honours <C:expand> sends: instances in UTC, no master.
	o := mustObject(t, `
BEGIN:VCALENDAR
BEGIN:VEVENT
UID:standup@google.com
RECURRENCE-ID:20261201T070000Z
DTSTART:20261201T070000Z
DTEND:20261201T073000Z
SUMMARY:Standup
END:VEVENT
BEGIN:VEVENT
UID:standup@google.com
RECURRENCE-ID:20261209T070000Z
DTSTART:20261209T110000Z
DTEND:20261209T113000Z
SUMMARY:Standup (moved)
END:VEVENT
END:VCALENDAR
`)
	occ := o.Expand(Window{time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}, 0)
	require.Len(t, occ, 2)
	assert.True(t, occ[0].Recurring)
	assert.Equal(t, time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC), occ[1].Key)
	assert.Equal(t, "", occ[1].TZ)
}

func TestExpandAllDayMultiDay(t *testing.T) {
	o := mustObject(t, `
BEGIN:VCALENDAR
BEGIN:VEVENT
UID:offsite
DTSTART;VALUE=DATE:20261214
DTEND;VALUE=DATE:20261217
SUMMARY:Offsite
TRANSP:TRANSPARENT
END:VEVENT
BEGIN:VEVENT
UID:holiday
DTSTART;VALUE=DATE:20261229
SUMMARY:No DTEND
END:VEVENT
END:VCALENDAR
`)
	occ := o.Expand(Window{time.Date(2026, 12, 1, 0, 0, 0, 0, ist()), time.Date(2027, 1, 1, 0, 0, 0, 0, ist())}, 0)
	assert.Equal(t, []string{"2026-12-14/2026-12-17", "2026-12-29/2026-12-30"}, starts(occ, time.UTC))
	assert.True(t, occ[0].AllDay)
	assert.True(t, ReadEvent(occ[0].Event).Transparent)
}

func TestRules(t *testing.T) {
	l := ist()
	for _, tc := range []struct {
		name, dtstart, rule string
		from, to            time.Time
		want                []string
	}{
		{"monthly second tuesday", "20261208T090000", "FREQ=MONTHLY;BYDAY=2TU",
			time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2027, 3, 1, 0, 0, 0, 0, l),
			[]string{"Tue 12-08 09:00", "Tue 01-12 09:00", "Tue 02-09 09:00"}},
		{"last weekday of the month", "20261231T090000", "FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1;COUNT=3",
			time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2027, 12, 1, 0, 0, 0, 0, l),
			[]string{"Thu 12-31 09:00", "Fri 01-29 09:00", "Fri 02-26 09:00"}},
		{"every 2 weeks on monday until", "20261207T080000", "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO;UNTIL=20270201T000000Z",
			time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2027, 6, 1, 0, 0, 0, 0, l),
			[]string{"Mon 12-07 08:00", "Mon 12-21 08:00", "Mon 01-04 08:00", "Mon 01-18 08:00"}},
		{"yearly on december 10", "20241210T120000", "FREQ=YEARLY",
			time.Date(2026, 1, 1, 0, 0, 0, 0, l), time.Date(2028, 1, 1, 0, 0, 0, 0, l),
			[]string{"Thu 12-10 12:00", "Fri 12-10 12:00"}},
		{"daily count", "20261210T070000", "FREQ=DAILY;COUNT=3",
			time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2027, 1, 1, 0, 0, 0, 0, l),
			[]string{"Thu 12-10 07:00", "Fri 12-11 07:00", "Sat 12-12 07:00"}},
		{"monthly on the 31st skips short months", "20261031T100000", "FREQ=MONTHLY;BYMONTHDAY=31",
			time.Date(2026, 10, 1, 0, 0, 0, 0, l), time.Date(2027, 2, 1, 0, 0, 0, 0, l),
			[]string{"Sat 10-31 10:00", "Thu 12-31 10:00", "Sun 01-31 10:00"}},
		{"weekly with WKST=SU and interval 2", "19970805T090000", "FREQ=WEEKLY;INTERVAL=2;COUNT=4;BYDAY=TU,SU;WKST=SU",
			time.Date(1997, 8, 1, 0, 0, 0, 0, l), time.Date(1997, 9, 30, 0, 0, 0, 0, l),
			[]string{"Tue 08-05 09:00", "Sun 08-17 09:00", "Tue 08-19 09:00", "Sun 08-31 09:00"}},
		{"yearly by month and ordinal day", "20261126T180000", "FREQ=YEARLY;BYMONTH=11;BYDAY=4TH",
			time.Date(2026, 1, 1, 0, 0, 0, 0, l), time.Date(2028, 12, 31, 0, 0, 0, 0, l),
			[]string{"Thu 11-26 18:00", "Thu 11-25 18:00", "Thu 11-23 18:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := mustObject(t, "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:r\nDTSTART;TZID=Europe/Istanbul:"+tc.dtstart+"\nDURATION:PT1H\nRRULE:"+tc.rule+"\nEND:VEVENT\nEND:VCALENDAR\n")
			assert.Equal(t, tc.want, starts(o.Expand(Window{tc.from, tc.to}, 0), l))
		})
	}
}

func TestExpandRDateAndDaylightSaving(t *testing.T) {
	o := mustObject(t, `
BEGIN:VCALENDAR
BEGIN:VEVENT
UID:ny
DTSTART;TZID=America/New_York:20270310T090000
DTEND;TZID=America/New_York:20270310T100000
RRULE:FREQ=DAILY;COUNT=5
RDATE;TZID=America/New_York:20270320T090000
END:VEVENT
END:VCALENDAR
`)
	ny, _ := time.LoadLocation("America/New_York")
	occ := o.Expand(Window{time.Date(2027, 3, 1, 0, 0, 0, 0, ny), time.Date(2027, 4, 1, 0, 0, 0, 0, ny)}, 0)
	assert.Equal(t, []string{"Wed 03-10 09:00", "Thu 03-11 09:00", "Fri 03-12 09:00", "Sat 03-13 09:00", "Sun 03-14 09:00", "Sat 03-20 09:00"}, starts(occ, ny),
		"09:00 local on both sides of the change")
}

func TestZones(t *testing.T) {
	assert.Equal(t, "Europe/Istanbul", LoadZone("Turkey Standard Time").String())
	assert.Equal(t, "Europe/Berlin", LoadZone("/mozilla.org/20050126_1/Europe/Berlin").String())
	assert.Nil(t, LoadZone("Nowhere Standard Time"))

	// A TZID Go does not know: the VTIMEZONE's own offsets.
	o := mustObject(t, `
BEGIN:VCALENDAR
BEGIN:VTIMEZONE
TZID:Custom Zone
BEGIN:STANDARD
DTSTART:19701025T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:19700329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
END:DAYLIGHT
END:VTIMEZONE
BEGIN:VEVENT
UID:w
DTSTART;TZID=Custom Zone:20260715T100000
DTEND;TZID=Custom Zone:20260715T110000
END:VEVENT
BEGIN:VEVENT
UID:x
DTSTART;TZID=Custom Zone:20261215T100000
DTEND;TZID=Custom Zone:20261215T110000
END:VEVENT
END:VCALENDAR
`)
	occ := o.Expand(Window{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}, 0)
	require.Len(t, occ, 2)
	assert.Equal(t, time.Date(2026, 7, 15, 8, 0, 0, 0, time.UTC), occ[0].Start, "summer: +02:00")
	assert.Equal(t, time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), occ[1].Start, "winter: +01:00")
}

const googleMeeting = `
BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART:20261215T080000Z
DTEND:20261215T090000Z
UID:meet@google.com
ORGANIZER;CN=Sam:mailto:sam@example.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;RSVP=TRUE
 ;CN=Sam;X-NUM-GUESTS=0:mailto:sam@example.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=DECLINED;CN=Ayşe;X-NUM-GUESTS=0:mailto:ayse@example.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=OPT-PARTICIPANT;PARTSTAT=TENTATIVE;CN=bob@example.com:mailto:bob@example.com
ATTENDEE;CUTYPE=RESOURCE;PARTSTAT=NEEDS-ACTION;CN=Room 1:mailto:c_188@resource.calendar.google.com
X-GOOGLE-CONFERENCE:https://meet.google.com/abc-defg-hij
DESCRIPTION:Agenda: <b>roadmap</b><br>See <a href="https://example.com/doc">the doc</a>\n\n-::~:~::~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~::~:~::-\nJoin with Google Meet: https://meet.google.com/abc-defg-hij\n\nJoin by phone\n(TR) +90 212 900 0000 PIN: 123 456 789#\n\nMore phone numbers: https://tel.meet/abc-defg-hij?pin=123456789\n\nLearn more about Meet at: https://support.google.com/a/users/answer/9282720\n\nPlease do not edit this section.\n-::~:~::~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~::~:~::-
LOCATION:Room 1
SEQUENCE:0
STATUS:CONFIRMED
SUMMARY:Roadmap
TRANSP:OPAQUE
END:VEVENT
END:VCALENDAR
`

func TestReadGoogleEvent(t *testing.T) {
	o := mustObject(t, googleMeeting)
	ev := ReadEvent(o.Events[0])
	assert.Equal(t, "Roadmap", ev.Summary)
	assert.Equal(t, "confirmed", ev.Status)
	assert.False(t, ev.Transparent)
	assert.Equal(t, "meet", ev.ConferenceKind)
	assert.Equal(t, "https://meet.google.com/abc-defg-hij", ev.ConferenceURL)
	assert.Equal(t, "+90 212 900 0000", ev.Phone)
	assert.Equal(t, "123456789#", ev.PhonePIN)
	assert.Equal(t, "https://tel.meet/abc-defg-hij?pin=123456789", ev.PhoneMoreURL)
	assert.Equal(t, "Agenda: roadmap\nSee the doc (https://example.com/doc)", ev.Description, "Google's call section and HTML gone")
	require.NotNil(t, ev.Organizer)
	assert.Equal(t, "sam@example.com", ev.Organizer.Email)
	require.Len(t, ev.Attendees, 4)
	assert.Equal(t, Attendee{Name: "Sam", Email: "sam@example.com", Status: "accepted", Role: "required", Kind: "individual"}, ev.Attendees[0])
	assert.Equal(t, "declined", ev.Attendees[1].Status)
	assert.Equal(t, "Ayşe", ev.Attendees[1].Name)
	assert.Equal(t, Attendee{Email: "bob@example.com", Status: "tentative", Role: "optional", Kind: "individual"}, ev.Attendees[2], "a CN that is the address is no name")
	assert.Equal(t, "resource", ev.Attendees[3].Kind)
}

func TestConferenceLinks(t *testing.T) {
	for _, tc := range []struct{ doc, kind, url, phone string }{
		{"LOCATION:https://us02web.zoom.us/j/8123456789?pwd=abc", "zoom", "https://us02web.zoom.us/j/8123456789?pwd=abc", ""},
		{"DESCRIPTION:Join: https://teams.microsoft.com/l/meetup-join/19%3ameeting_x%40thread.v2/0?context=y.", "teams", "https://teams.microsoft.com/l/meetup-join/19%3ameeting_x%40thread.v2/0?context=y", ""},
		{"CONFERENCE;VALUE=URI;FEATURE=VIDEO;LABEL=Join:https://jitsi.example.org/room\nCONFERENCE;VALUE=URI;FEATURE=PHONE:tel:+1-555-0100,,4242#", "other", "https://jitsi.example.org/room", "+1-555-0100"},
		{"LOCATION:Office", "", "", ""},
	} {
		o := mustObject(t, "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:c\nDTSTART:20261210T100000Z\n"+tc.doc+"\nEND:VEVENT\nEND:VCALENDAR\n")
		ev := ReadEvent(o.Events[0])
		assert.Equal(t, tc.kind, ev.ConferenceKind, tc.doc)
		assert.Equal(t, tc.url, ev.ConferenceURL, tc.doc)
		assert.Equal(t, tc.phone, ev.Phone, tc.doc)
	}
}

func TestHexColor(t *testing.T) {
	assert.Equal(t, "#9FE1E7", HexColor("#9fe1e7FF"))
	assert.Equal(t, "#AABBCC", HexColor("#abc"))
	assert.Equal(t, "", HexColor("teal"))
}

func TestDuration(t *testing.T) {
	d, ok := parseDuration("P1DT2H30M")
	assert.True(t, ok)
	assert.Equal(t, 26*time.Hour+30*time.Minute, d)
	d, _ = parseDuration("-PT15M")
	assert.Equal(t, -15*time.Minute, d)
	d, _ = parseDuration("P2W")
	assert.Equal(t, 14*24*time.Hour, d)
}
