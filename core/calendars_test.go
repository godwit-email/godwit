package core

import (
	"slices"
	"testing"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/internal/testclock"
	"github.com/godwit-email/godwit/core/internal/testmail"
	"github.com/godwit-email/godwit/core/internal/testoauth"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/caldav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// calNow is the tests' now: Wednesday 2 December 2026, 07:10 UTC (10:10 in Istanbul).
var calNow = time.Date(2026, 12, 2, 7, 10, 0, 0, time.UTC)

// calMonday is the Monday of calNow's week, SeedGoogle's.
var calMonday = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

func istanbul(t *testing.T) *time.Location {
	l, err := time.LoadLocation("Europe/Istanbul")
	require.NoError(t, err)
	return l
}

func newCalendarService(t *testing.T) (*Service, *testclock.Clock) {
	t.Helper()
	s := newCardDAVService(t, t.TempDir(), false)
	clock := testclock.New(calNow)
	s.SetClockForTest(clock)
	return s, clock
}

func googleCalDAVSignIn(t *testing.T, s *Service, srv *testmail.CalDAV) func(email string, c OAuthClient) string {
	oa := testoauth.Start(t)
	setFor(t, &oauthConfig, func(providerID string) (auth.OAuthConfig, error) {
		require.Equal(t, ProviderGoogleCalDAV, providerID)
		cfg := oa.Config("openid", "email", auth.GoogleCalendarScope)
		return cfg, nil
	})
	srv.SetOAuthValidator(oa.ValidAccess)
	return func(email string, c OAuthClient) string {
		flowID, authURL, err := s.BeginOAuth(bg, ProviderGoogleCalDAV, email, c)
		require.NoError(t, err)
		ch := await(s, flowID)
		oa.Browse(t, authURL, email)
		require.NoError(t, recvAwait(t, ch).err)
		return flowID
	}
}

func summaries(evs []CalendarEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Summary
	}
	return out
}

func findEvent(t *testing.T, evs []CalendarEvent, summary string) CalendarEvent {
	t.Helper()
	i := slices.IndexFunc(evs, func(e CalendarEvent) bool { return e.Summary == summary })
	require.GreaterOrEqual(t, i, 0, "no %q among %v", summary, summaries(evs))
	return evs[i]
}

func countRows(t *testing.T, s *Service, table string) int64 {
	r, err := s.db.Query(bg, "SELECT COUNT(*) FROM "+table)
	require.NoError(t, err)
	return store.Int(r.Values[0][0])
}

func reports(reqs []testmail.CalDAVRequest) []string {
	var out []string
	for _, r := range reqs {
		if r.Method == "REPORT" {
			out = append(out, r.ReportKind+" "+r.Path)
		}
	}
	return out
}

func TestGoogleCalendarsLinkedToGmail(t *testing.T) {
	s, clock := newCalendarService(t)
	const me = "alice@gmail.com"
	srv := testmail.StartCalDAV(t, me)
	srv.SeedGoogle(calMonday)
	SetCalendarPresetURLForTest(t, PresetGoogle, srv.URL())
	signIn := googleCalDAVSignIn(t, s, srv)
	acc := addLinkableAccount(t, s, "gmail", me)
	require.Equal(t, PresetGoogle, LinkedCalendarPreset(acc))

	src, err := s.AddCalendarSource(bg, CalendarSourceInput{Account: acc.ID, Preset: PresetGoogle, OAuthFlowID: signIn(me, OAuthClient{})})
	require.NoError(t, err)
	assert.Equal(t, acc.ID, src.Account)
	assert.Equal(t, "oauth", src.AuthType)
	assert.Equal(t, CalendarStatusOK, src.Status)
	assert.False(t, src.LastSyncedAt.IsZero())

	// Google Calendar's list: the primary, the user's own, then others'.
	var names []string
	for _, c := range src.Calendars {
		names = append(names, c.Name)
		assert.Equal(t, me, c.Email)
		assert.True(t, c.Shown)
		assert.Empty(t, c.Error)
	}
	assert.Equal(t, []string{me, "Birthdays", "Team", "Colleague", "Holidays in Turkey"}, names)
	cal := map[string]Calendar{}
	for _, c := range src.Calendars {
		cal[c.Name] = c
	}
	assert.True(t, cal[me].Primary && cal[me].Mine && !cal[me].ReadOnly)
	assert.Equal(t, "#9FE1E7", cal[me].Color, "#RRGGBBAA loses its alpha")
	assert.True(t, cal["Team"].Mine && !cal["Team"].Primary)
	assert.True(t, cal["Birthdays"].Mine && cal["Birthdays"].ReadOnly)
	assert.False(t, cal["Colleague"].Mine)
	assert.True(t, cal["Holidays in Turkey"].ReadOnly && !cal["Holidays in Turkey"].Mine)

	// A second switch-on gives the same source back.
	again, err := s.AddCalendarSource(bg, CalendarSourceInput{Account: acc.ID, Preset: PresetGoogle})
	require.NoError(t, err)
	assert.Equal(t, src.ID, again.ID)

	ist := istanbul(t)
	week := time.Date(2026, 11, 30, 0, 0, 0, 0, ist)
	evs, err := s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.Equal(t, []string{"Standup", "Ayşe's birthday", "Standup", "Colleague's lunch", "Standup", "Roadmap review", "Sprint planning", "Public holiday"}, summaries(evs),
		"by start; an all-day one first on its day")
	tue := evs[0]
	assert.Equal(t, time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC), tue.Start, "10:00 in Istanbul")
	assert.Equal(t, 30*time.Minute, tue.End.Sub(tue.Start))
	assert.Equal(t, "Europe/Istanbul", tue.TimeZone)
	assert.True(t, tue.Recurring)
	assert.Equal(t, ConferenceMeet, tue.ConferenceKind)
	assert.Equal(t, "https://meet.google.com/aaa-bbbb-ccc", tue.ConferenceURL)
	assert.Equal(t, AttendeeAccepted, tue.SelfStatus)
	assert.Equal(t, cal[me].ID, tue.CalendarID)
	bday := evs[1]
	assert.True(t, bday.AllDay)
	assert.Equal(t, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), bday.Start)
	assert.Equal(t, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), bday.End)
	assert.False(t, bday.Busy)
	assert.True(t, bday.Recurring)
	planning := findEvent(t, evs, "Sprint planning")
	assert.Equal(t, ConferenceZoom, planning.ConferenceKind)
	assert.Empty(t, planning.TimeZone, "UTC")

	// The second week: Tuesday's cancelled, Wednesday's moved to 14:00.
	evs, err = s.CalendarEvents(bg, week.AddDate(0, 0, 7), week.AddDate(0, 0, 14))
	require.NoError(t, err)
	var standups []string
	for _, e := range evs {
		if e.UID == "standup@google.com" {
			standups = append(standups, e.Summary+" "+e.Start.In(ist).Format("Mon 15:04"))
		}
	}
	assert.Equal(t, []string{"Standup (moved) Wed 14:00", "Standup Thu 10:00"}, standups)

	// The three-day offsite meets a range on its middle day, by dates in the range's zone.
	evs, err = s.CalendarEvents(bg, week.AddDate(0, 0, 15), week.AddDate(0, 0, 16))
	require.NoError(t, err)
	assert.Contains(t, summaries(evs), "Offsite")
	evs, err = s.CalendarEvents(bg, week.AddDate(0, 0, 17), week.AddDate(0, 0, 18))
	require.NoError(t, err)
	assert.NotContains(t, summaries(evs), "Offsite", "its end is exclusive")

	// The popover.
	evs, err = s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	roadmap := findEvent(t, evs, "Roadmap review")
	assert.Equal(t, AttendeeTentative, roadmap.SelfStatus)
	d, err := s.GetCalendarEvent(bg, roadmap.ID)
	require.NoError(t, err)
	assert.Equal(t, "Room 1", d.Location)
	assert.Equal(t, "Quarterly roadmap.", d.Description, "Google's call section goes")
	assert.Equal(t, "https://meet.google.com/abc-defg-hij", d.ConferenceURL)
	assert.Equal(t, "+90 212 900 0000", d.Phone)
	assert.Equal(t, "123456789#", d.PhonePIN)
	assert.Equal(t, "https://tel.meet/abc-defg-hij?pin=123456789", d.PhoneMoreURL)
	assert.Empty(t, d.RRule)
	assert.Equal(t, CalendarAttendee{Name: "Ayşe", Email: "ayse@example.org", Role: "chair", Organizer: true}, d.Organizer)
	require.Len(t, d.Attendees, 5)
	assert.Equal(t, CalendarAttendee{Name: "Ayşe", Email: "ayse@example.org", Status: AttendeeAccepted, Role: "required", Kind: "individual", Organizer: true}, d.Attendees[0])
	assert.Equal(t, CalendarAttendee{Name: "Me", Email: me, Status: AttendeeTentative, Role: "required", Kind: "individual", Self: true}, d.Attendees[1])
	assert.Equal(t, AttendeeDeclined, d.Attendees[2].Status)
	assert.Equal(t, "optional", d.Attendees[2].Role)
	assert.Equal(t, AttendeeNeedsAction, d.Attendees[3].Status)
	assert.Equal(t, "resource", d.Attendees[4].Kind)
	sd, err := s.GetCalendarEvent(bg, evs[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "FREQ=WEEKLY;BYDAY=TU,WE,TH", sd.RRule)
	assert.True(t, sd.Organizer.Self)
	_, err = s.GetCalendarEvent(bg, 1<<40)
	assert.ErrorIs(t, err, ErrCalendarEventNotFound)

	// Under way first, then by start; all-day ones left out.
	up, err := s.UpcomingCalendarEvents(bg, calNow.Add(48*time.Hour), 3)
	require.NoError(t, err)
	assert.Equal(t, []string{"Standup", "Colleague's lunch", "Standup"}, summaries(up))
	assert.True(t, up[0].Start.Before(calNow), "the one under way")

	// Nothing changed: no event is fetched again.
	ids := map[string]int64{}
	for _, e := range evs {
		ids[e.Summary+e.Start.String()] = e.ID
	}
	srv.ResetRequests()
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	assert.Empty(t, reports(srv.Requests()), "ctag and sync token unchanged")

	// One change: that calendar's delta only; the others' ids stay.
	srv.PutEvent(testmail.GoogleTeam, "retro.ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:retro\nDTSTART:20261203T120000Z\nDTEND:20261203T130000Z\nSUMMARY:Retro\nEND:VEVENT\nEND:VCALENDAR\n")
	srv.PutEvent(me, "skip.ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:skip\nDTSTART:20261202T080000Z\nDTEND:20261202T090000Z\nSUMMARY:Declined one\n"+
		"ATTENDEE;PARTSTAT=DECLINED:mailto:"+me+"\nEND:VEVENT\nEND:VCALENDAR\n")
	srv.ResetRequests()
	require.NoError(t, s.SyncCalendars(bg, 0))
	teamHref, meHref := testmail.CalendarHref(testmail.GoogleTeam), testmail.CalendarHref(me)
	assert.ElementsMatch(t, []string{"sync-collection " + meHref, "calendar-multiget " + meHref, "sync-collection " + teamHref, "calendar-multiget " + teamHref}, reports(srv.Requests()))
	evs, err = s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.Contains(t, summaries(evs), "Retro")
	for _, e := range evs {
		if id, ok := ids[e.Summary+e.Start.String()]; ok {
			assert.Equal(t, id, e.ID, "%s keeps its id", e.Summary)
		}
	}
	assert.Equal(t, AttendeeDeclined, findEvent(t, evs, "Declined one").SelfStatus)
	up, err = s.UpcomingCalendarEvents(bg, calNow.Add(48*time.Hour), 10)
	require.NoError(t, err)
	assert.NotContains(t, summaries(up), "Declined one")

	// Deleted on the server: gone here.
	srv.DeleteEvent(testmail.GoogleTeam, "retro.ics")
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	evs, err = s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.NotContains(t, summaries(evs), "Retro")

	// Hidden: out of the lists, still synced.
	team := cal["Team"].ID
	require.NoError(t, s.SetCalendarShown(bg, team, false))
	srv.PutEvent(testmail.GoogleTeam, "late.ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:late\nDTSTART:20261204T150000Z\nDTEND:20261204T160000Z\nSUMMARY:Late\nEND:VEVENT\nEND:VCALENDAR\n")
	require.NoError(t, s.SyncCalendars(bg, 0))
	evs, err = s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.NotContains(t, summaries(evs), "Sprint planning")
	assert.NotContains(t, summaries(evs), "Late")
	require.NoError(t, s.SetCalendarShown(bg, team, true))
	evs, err = s.CalendarEvents(bg, week, week.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.Contains(t, summaries(evs), "Late", "synced while hidden")
	assert.ErrorIs(t, s.SetCalendarShown(bg, 1<<40, true), ErrCalendarNotFound)

	// A day later the window moves: each calendar is fetched in full once.
	clock.Advance(24 * time.Hour)
	srv.ResetRequests()
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	queries := 0
	for _, r := range reports(srv.Requests()) {
		assert.Contains(t, r, "calendar-query")
		queries++
	}
	assert.Equal(t, 5, queries)

	// The token expires: refreshed. Revoked: the source waits for a sign-in.
	clock.Advance(2 * time.Hour)
	require.NoError(t, s.SyncCalendars(bg, src.ID))

	// Removing the account removes its calendars, their events and its keychain entries.
	require.NoError(t, s.RemoveAccount(bg, acc.ID))
	for _, tbl := range []string{"calendar_sources", "calendars", "calendar_objects", "calendar_events"} {
		assert.Zero(t, countRows(t, s, tbl), tbl)
	}
	_, err = keychainGet(s.calendarKeyringUser(src.ID))
	assert.ErrorIs(t, err, keyring.ErrNotFound)
	assert.Zero(t, srv.Writes(), "never a write")
}

func TestGoogleCalendarRevokedWaitsForSignIn(t *testing.T) {
	s, clock := newCalendarService(t)
	const me = "alice@gmail.com"
	srv := testmail.StartCalDAV(t, me)
	srv.SeedGoogle(calMonday)
	SetCalendarPresetURLForTest(t, PresetGoogle, srv.URL())
	signIn := googleCalDAVSignIn(t, s, srv)

	_, err := s.AddCalendarSource(bg, CalendarSourceInput{Preset: PresetGoogle, OAuthFlowID: signIn("bob@gmail.com", OAuthClient{}), Username: me})
	assert.ErrorIs(t, err, ErrWrongAccount)

	src, err := s.AddCalendarSource(bg, CalendarSourceInput{Preset: PresetGoogle, OAuthFlowID: signIn(me, OAuthClient{})})
	require.NoError(t, err)
	assert.Equal(t, "Google", src.Name)
	assert.Zero(t, src.Account)
	assert.Equal(t, me, src.Username)

	srv.RejectAuth(true)
	clock.Advance(2 * time.Hour)
	srv.PutEvent(me, "x.ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:x\nDTSTART:20261203T120000Z\nSUMMARY:X\nEND:VEVENT\nEND:VCALENDAR\n")
	require.ErrorIs(t, s.SyncCalendars(bg, src.ID), backend.ErrAuthFailed)
	srcs, err := s.ListCalendarSources(bg)
	require.NoError(t, err)
	assert.Equal(t, CalendarStatusReauth, srcs[0].Status)
	assert.Equal(t, "auth_rejected", srcs[0].StatusDetail)
	require.NoError(t, s.SyncCalendars(bg, 0), "0 skips a source waiting for its sign-in")

	srv.RejectAuth(false)
	updated, err := s.UpdateCalendarSourceAuth(bg, src.ID, "", signIn(me, OAuthClient{CalendarSource: src.ID}), OAuthClient{})
	require.NoError(t, err)
	assert.Equal(t, CalendarStatusOK, updated.Status)
	evs, err := s.CalendarEvents(bg, calMonday, calMonday.AddDate(0, 0, 7))
	require.NoError(t, err)
	assert.Contains(t, summaries(evs), "X")
}

func TestICloudCalendarsLinkedPassword(t *testing.T) {
	s, _ := newCalendarService(t)
	srv := testmail.StartCalDAV(t, "alice") // alice / secret, as the account
	srv.PutCalendar(testmail.CalDAVCalendar{ID: "home", Name: "Home", Color: "#1BADF8", Order: 2, Privileges: []string{"read", "write"}})
	srv.PutCalendar(testmail.CalDAVCalendar{ID: "work", Name: "Work", Order: 1, Privileges: []string{"read", "write"}})
	srv.PutCalendar(testmail.CalDAVCalendar{ID: "family", Name: "Family", Shared: true, Privileges: []string{"read"}})
	srv.PutCalendar(testmail.CalDAVCalendar{ID: "reminders", Name: "Reminders", Components: []string{"VTODO"}})
	for i := range 3 {
		srv.PutEvent("home", "e"+string(rune('a'+i))+".ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:e"+string(rune('a'+i))+
			"\nDTSTART:2026120"+string(rune('3'+i))+"T120000Z\nDURATION:PT1H\nSUMMARY:E"+string(rune('a'+i))+"\nEND:VEVENT\nEND:VCALENDAR\n")
	}
	SetCalendarPresetURLForTest(t, PresetICloud, srv.URL())

	acc := addLinkableAccount(t, s, "icloud", "alice@icloud.com")
	_, err := s.AddCalendarSource(bg, CalendarSourceInput{Account: acc.ID, Preset: PresetFastmail})
	require.Error(t, err, "the preset must be the account's")
	src, err := s.AddCalendarSource(bg, CalendarSourceInput{Account: acc.ID, Preset: PresetICloud})
	require.NoError(t, err)
	assert.Equal(t, "iCloud", src.Name)
	var names []string
	for _, c := range src.Calendars {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"Work", "Home", "Family"}, names, "the task list is left out; own ones by the server's order")
	assert.True(t, src.Calendars[0].Primary)
	assert.False(t, src.Calendars[2].Mine)
	assert.True(t, src.Calendars[2].ReadOnly)
	assert.Equal(t, "alice@icloud.com", src.Calendars[0].Email)
	_, err = keychainGet(s.calendarKeyringUser(src.ID))
	assert.ErrorIs(t, err, keyring.ErrNotFound, "a linked source reads the account's password, no copy")

	// A cut sync-collection is asked again until done.
	srv.SetSyncLimit(1)
	for _, n := range []string{"x", "y", "z"} {
		srv.PutEvent("home", n+".ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:"+n+"\nDTSTART;VALUE=DATE:20261210\nSUMMARY:"+n+"\nEND:VEVENT\nEND:VCALENDAR\n")
	}
	srv.DeleteEvent("home", "ea.ics")
	srv.ResetRequests()
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	syncs := 0
	for _, r := range reports(srv.Requests()) {
		if r == "sync-collection "+testmail.CalendarHref("home") {
			syncs++
		}
	}
	assert.Equal(t, 4, syncs, "three changes and a deletion, one at a time")
	evs, err := s.CalendarEvents(bg, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, []string{"Eb", "Ec", "x", "y", "z"}, summaries(evs))

	// A token the server forgot: the window in full.
	srv.SetSyncLimit(0)
	srv.InvalidateSyncTokens()
	srv.ResetRequests()
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	assert.Contains(t, reports(srv.Requests()), "calendar-query "+testmail.CalendarHref("home"))
	evs, err = s.CalendarEvents(bg, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Len(t, evs, 5)

	// One calendar refused: its error, the rest fine.
	srv.Forbid("work", true)
	srv.PutEvent("work", "w.ics", "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:w\nDTSTART:20261204T120000Z\nSUMMARY:W\nEND:VEVENT\nEND:VCALENDAR\n")
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	cals, err := s.ListCalendars(bg)
	require.NoError(t, err)
	assert.Equal(t, "forbidden", cals[0].Error)
	srcs, err := s.ListCalendarSources(bg)
	require.NoError(t, err)
	assert.Equal(t, CalendarStatusOK, srcs[0].Status)
	srv.Forbid("work", false)
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	cals, err = s.ListCalendars(bg)
	require.NoError(t, err)
	assert.Empty(t, cals[0].Error)

	// A calendar removed on the server goes with its events.
	srv.RemoveCalendar("home")
	require.NoError(t, s.SyncCalendars(bg, src.ID))
	cals, err = s.ListCalendars(bg)
	require.NoError(t, err)
	assert.Len(t, cals, 2)
	evs, err = s.CalendarEvents(bg, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, []string{"W"}, summaries(evs))

	// The account's password refused: the source waits for one of its own.
	srv.SetBasicAuth("", "changed")
	require.ErrorIs(t, s.SyncCalendars(bg, src.ID), backend.ErrAuthFailed)
	_, err = s.UpdateCalendarSourceAuth(bg, src.ID, "wrong", "", OAuthClient{})
	require.ErrorIs(t, err, backend.ErrAuthFailed)
	updated, err := s.UpdateCalendarSourceAuth(bg, src.ID, "changed", "", OAuthClient{})
	require.NoError(t, err)
	assert.Equal(t, CalendarStatusOK, updated.Status)
	pw, err := keychainGet(s.calendarKeyringUser(src.ID))
	require.NoError(t, err)
	assert.Equal(t, "changed", pw)

	require.NoError(t, s.RemoveCalendarSource(bg, src.ID))
	assert.ErrorIs(t, s.RemoveCalendarSource(bg, src.ID), ErrCalendarSourceNotFound)
	_, err = keychainGet(s.calendarKeyringUser(src.ID))
	assert.ErrorIs(t, err, keyring.ErrNotFound)
	assert.Zero(t, countRows(t, s, "calendar_events"))
	assert.Zero(t, srv.Writes())
}

func TestStandaloneCalendarSourceInAccountsList(t *testing.T) {
	s, _ := newCalendarService(t)
	srv := testmail.StartCalDAV(t, "carol")
	srv.SetBasicAuth("carol", "pw")
	srv.PutCalendar(testmail.CalDAVCalendar{ID: "cal", Name: "Calendar"})
	acc := addLinkableAccount(t, s, "other", "a@example.com")

	_, err := s.AddCalendarSource(bg, CalendarSourceInput{Preset: PresetCustom, URL: srv.URL(), Username: "carol", Password: "nope"})
	require.ErrorIs(t, err, backend.ErrAuthFailed)
	_, err = s.AddCalendarSource(bg, CalendarSourceInput{Preset: PresetCustom, URL: "http://example.com", Username: "carol", Password: "pw"})
	require.ErrorIs(t, err, ErrBaseURLScheme)

	src, err := s.AddCalendarSource(bg, CalendarSourceInput{Preset: PresetCustom, URL: srv.URL(), Username: "carol", Password: "pw", SyncLater: true})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", src.Name)
	assert.Equal(t, 1, src.SortOrder, "after the mail account")
	pw, err := keychainGet(s.calendarKeyringUser(src.ID))
	require.NoError(t, err)
	assert.Equal(t, "pw", pw)

	// Standalone sources are rows of the accounts list.
	err = s.ReorderAccountEntries(bg, []AccountEntry{{Account: acc.ID}})
	require.Error(t, err, "every row must be named")
	require.NoError(t, s.ReorderAccountEntries(bg, []AccountEntry{{CalendarSource: src.ID}, {Account: acc.ID}}))
	srcs, err := s.ListCalendarSources(bg)
	require.NoError(t, err)
	assert.Equal(t, 0, srcs[0].SortOrder)

	require.NoError(t, s.RenameCalendarSource(bg, src.ID, " Work CalDAV "))
	require.Error(t, s.RenameCalendarSource(bg, src.ID, " "))
	srcs, err = s.ListCalendarSources(bg)
	require.NoError(t, err)
	assert.Equal(t, "Work CalDAV", srcs[0].Name)
	assert.ErrorIs(t, s.SyncCalendars(bg, -1), ErrCalendarSourceNotFound)
	assert.ErrorIs(t, s.SyncCalendars(bg, 1<<40), ErrCalendarSourceNotFound)
}

func TestArrangeCalendarsDelegated(t *testing.T) {
	rows := arrangeCalendars(false, "me", []caldav.Calendar{
		{Href: "/b/", Name: "Boss", Delegated: true},
		{Href: "/a/", Name: "Mine"},
	})
	assert.Equal(t, "Mine", rows[0].Name)
	assert.True(t, rows[0].primary)
	assert.False(t, rows[1].mine)
}

func TestCalendarWindow(t *testing.T) {
	w := calendarWindow(time.Date(2026, 12, 10, 23, 59, 0, 0, time.UTC))
	assert.Equal(t, time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), w.From)
	assert.Equal(t, time.Date(2027, 12, 11, 0, 0, 0, 0, time.UTC), w.To)
}
