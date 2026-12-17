package testmail

import (
	"crypto/tls"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// CalDAVRequest records one HTTP request to the fake CalDAV server.
type CalDAVRequest struct {
	Method, Path, Depth string
	ReportKind          string // calendar-query, calendar-multiget, sync-collection
	HasAuth             bool
}

type calObject struct {
	data, etag string
	rev        int
	deleted    bool
}

// CalDAVCalendar is a calendar of the fake server.
type CalDAVCalendar struct {
	ID, Name, Color string
	Order           int
	// Privileges are the current-user-privilege-set's (nil: none listed, as Google).
	Privileges []string
	// Components is the supported-calendar-component-set (nil: VEVENT).
	Components []string
	Shared     bool // calendarserver.org's shared: another user's, shared with this one

	rev, minValidRev int
	objects          map[string]*calObject // by name
}

// CalDAV is an in-process HTTPS CalDAV server for tests, shaped as Google's:
// /.well-known/caldav redirects to the principal /caldav/v2/<user>/user,
// whose calendar-home-set is /caldav/v2/<user>/; each calendar is
// /caldav/v2/<calendar id>/events/. It answers PROPFIND, calendar-query
// (every object: Godwit filters to its window), calendar-multiget and
// sync-collection (RFC 6578), with Basic or OAuth auth and faults. It never
// accepts a write.
type CalDAV struct {
	t   testing.TB
	srv *httptest.Server

	mu         sync.Mutex
	user, pass string
	oauthValid func(string) bool
	rejectAuth bool
	homeStatus int // a status the home's Depth 1 PROPFIND answers with (Google's 503)
	syncLimit  int // changes per sync-collection answer before it is cut (507)
	noSync     bool
	forbidden  map[string]bool
	cals       map[string]*CalDAVCalendar
	order      []string
	requests   []CalDAVRequest
	writesSeen int
}

// StartCalDAV starts a fake HTTPS CalDAV server for user (an address) with
// Basic credentials user/secret.
func StartCalDAV(t testing.TB, user string) *CalDAV {
	t.Helper()
	s := &CalDAV{t: t, user: user, pass: "secret", cals: map[string]*CalDAVCalendar{}, forbidden: map[string]bool{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{CardDAVCert()}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s.srv = srv
	return s
}

func (s *CalDAV) URL() string { return s.srv.URL }

// calSegment escapes a calendar ID as Google does in its paths: # and @ too.
func calSegment(id string) string {
	return strings.ReplaceAll(url.PathEscape(id), "@", "%40")
}

// CalendarHref is calendar id's path.
func CalendarHref(id string) string { return "/caldav/v2/" + calSegment(id) + "/events/" }

func (s *CalDAV) principalPath() string { return "/caldav/v2/" + calSegment(s.user) + "/user" }
func (s *CalDAV) homePath() string      { return "/caldav/v2/" + calSegment(s.user) + "/" }

// SetBasicAuth makes user/pass the only Basic credentials accepted.
func (s *CalDAV) SetBasicAuth(user, pass string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass, s.oauthValid = pass, nil
	if user != "" {
		s.user = user
	}
}

// SetOAuthValidator accepts Bearer tokens fn approves (and no Basic).
func (s *CalDAV) SetOAuthValidator(fn func(token string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauthValid = fn
}

// RejectAuth makes every request 401.
func (s *CalDAV) RejectAuth(reject bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectAuth = reject
}

// SetHomeStatus makes the home's Depth 1 PROPFIND answer status (0: normally).
func (s *CalDAV) SetHomeStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.homeStatus = status
}

// SetSyncLimit cuts sync-collection answers after n changes (0: never), as Google does with 507.
func (s *CalDAV) SetSyncLimit(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncLimit = n
}

// DisableSyncCollection makes sync-collection REPORTs fail (501).
func (s *CalDAV) DisableSyncCollection(off bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noSync = off
}

// Forbid makes calendar id's REPORTs 403.
func (s *CalDAV) Forbid(id string, forbid bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forbidden[id] = forbid
}

// InvalidateSyncTokens makes every sync token given so far unknown.
func (s *CalDAV) InvalidateSyncTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cals {
		c.rev++
		c.minValidRev = c.rev
	}
}

// PutCalendar adds or replaces calendar c's properties (its events stay).
func (s *CalDAV) PutCalendar(c CalDAVCalendar) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.cals[c.ID]; ok {
		c.rev, c.minValidRev, c.objects = cur.rev+1, cur.minValidRev, cur.objects
	} else {
		c.objects = map[string]*calObject{}
		s.order = append(s.order, c.ID)
	}
	cp := c
	s.cals[c.ID] = &cp
}

// RemoveCalendar removes calendar id.
func (s *CalDAV) RemoveCalendar(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cals, id)
	s.order = slices.DeleteFunc(s.order, func(x string) bool { return x == id })
}

// PutEvent adds or replaces object name (an iCalendar text, LF or CRLF) in calendar id.
func (s *CalDAV) PutEvent(id, name, ics string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[id]
	if c == nil {
		s.t.Fatalf("testmail: no calendar %q", id)
	}
	c.rev++
	ics = strings.ReplaceAll(strings.ReplaceAll(ics, "\r\n", "\n"), "\n", "\r\n")
	c.objects[name] = &calObject{data: ics, etag: fmt.Sprintf("\"%d\"", c.rev), rev: c.rev}
}

// DeleteEvent deletes object name of calendar id.
func (s *CalDAV) DeleteEvent(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cals[id]
	if o := c.objects[name]; o != nil {
		c.rev++
		o.deleted, o.rev = true, c.rev
	}
}

// Requests returns the requests so far.
func (s *CalDAV) Requests() []CalDAVRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// ResetRequests forgets the requests so far.
func (s *CalDAV) ResetRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// Writes counts requests that would change something (PUT, DELETE, PROPPATCH, …): never answered.
func (s *CalDAV) Writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writesSeen
}

func (s *CalDAV) checkAuthLocked(r *http.Request) bool {
	if s.rejectAuth {
		return false
	}
	if s.oauthValid != nil {
		h, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		return ok && s.oauthValid(h)
	}
	u, p, ok := r.BasicAuth()
	return ok && u == s.user && p == s.pass
}

func syncToken(c *CalDAVCalendar) string { return "https://fake.invalid/sync/" + strconv.Itoa(c.rev) }

func (s *CalDAV) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	s.mu.Lock()
	defer s.mu.Unlock()
	req := CalDAVRequest{Method: r.Method, Path: r.URL.EscapedPath(), Depth: r.Header.Get("Depth"), HasAuth: r.Header.Get("Authorization") != ""}
	if r.Method == "REPORT" {
		req.ReportKind = rootName(body)
	}
	s.requests = append(s.requests, req)
	if r.Method != "PROPFIND" && r.Method != "REPORT" {
		s.writesSeen++
		http.Error(w, "read only", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/.well-known/caldav" {
		http.Redirect(w, r, s.principalPath(), http.StatusMovedPermanently)
		return
	}
	if !s.checkAuthLocked(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	p := r.URL.EscapedPath()
	switch {
	case p == s.principalPath() && r.Method == "PROPFIND":
		s.multistatus(w, s.response(p, `<d:resourcetype><d:principal/></d:resourcetype>`+s.principalProps()))
		return
	case p == s.homePath() && r.Method == "PROPFIND":
		if r.Header.Get("Depth") == "1" && s.homeStatus != 0 {
			http.Error(w, "unavailable", s.homeStatus)
			return
		}
		out := s.response(p, `<d:resourcetype><d:collection/></d:resourcetype>`+s.principalProps())
		if r.Header.Get("Depth") == "1" {
			for _, id := range s.order {
				out += s.calendarResponse(s.cals[id])
			}
		}
		s.multistatus(w, out)
		return
	}
	c := s.calendarAt(p)
	if c == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == "PROPFIND" {
		out := s.calendarResponse(c)
		if r.Header.Get("Depth") == "1" {
			for _, name := range sortedNames(c) {
				if o := c.objects[name]; !o.deleted {
					out += s.response(CalendarHref(c.ID)+name, `<d:getetag>`+xmlEsc(o.etag)+`</d:getetag>`)
				}
			}
		}
		s.multistatus(w, out)
		return
	}
	if s.forbidden[c.ID] {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	switch req.ReportKind {
	case "calendar-query":
		var out string
		for _, name := range sortedNames(c) {
			if o := c.objects[name]; !o.deleted {
				out += s.dataResponse(c, name, o)
			}
		}
		s.multistatus(w, out)
	case "calendar-multiget":
		var out string
		for _, h := range hrefsIn(body) {
			name := strings.TrimPrefix(h, CalendarHref(c.ID))
			if o := c.objects[name]; o != nil && !o.deleted {
				out += s.dataResponse(c, name, o)
			} else {
				out += `<d:response><d:href>` + xmlEsc(h) + `</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>`
			}
		}
		s.multistatus(w, out)
	case "sync-collection":
		s.syncCollection(w, c, body)
	default:
		http.Error(w, "unsupported report", http.StatusBadRequest)
	}
}

func (s *CalDAV) syncCollection(w http.ResponseWriter, c *CalDAVCalendar, body []byte) {
	if s.noSync {
		http.Error(w, "not implemented", http.StatusNotImplemented)
		return
	}
	var q struct {
		Token string `xml:"sync-token"`
	}
	_ = xml.Unmarshal(body, &q)
	from, err := strconv.Atoi(strings.TrimPrefix(q.Token, "https://fake.invalid/sync/"))
	if err != nil || from < c.minValidRev || from > c.rev {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><d:error xmlns:d="DAV:"><d:valid-sync-token/></d:error>`)
		return
	}
	type change struct {
		name string
		o    *calObject
	}
	var changes []change
	for name, o := range c.objects {
		if o.rev > from {
			changes = append(changes, change{name, o})
		}
	}
	slices.SortFunc(changes, func(a, b change) int { return a.o.rev - b.o.rev })
	token, out := c.rev, ""
	if s.syncLimit > 0 && len(changes) > s.syncLimit {
		changes = changes[:s.syncLimit]
		token = changes[len(changes)-1].o.rev
		out += `<d:response><d:href>` + CalendarHref(c.ID) + `</d:href><d:status>HTTP/1.1 507 Insufficient Storage</d:status></d:response>`
	}
	for _, ch := range changes {
		h := CalendarHref(c.ID) + ch.name
		if ch.o.deleted {
			out += `<d:response><d:href>` + h + `</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>`
		} else {
			out += s.response(h, `<d:getetag>`+xmlEsc(ch.o.etag)+`</d:getetag>`)
		}
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">`+
		out+`<d:sync-token>https://fake.invalid/sync/`+strconv.Itoa(token)+`</d:sync-token></d:multistatus>`)
}

func sortedNames(c *CalDAVCalendar) []string {
	names := make([]string, 0, len(c.objects))
	for n := range c.objects {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (s *CalDAV) calendarAt(p string) *CalDAVCalendar {
	rest, ok := strings.CutPrefix(p, "/caldav/v2/")
	if !ok {
		return nil
	}
	seg, tail, _ := strings.Cut(rest, "/")
	id, err := url.PathUnescape(seg)
	if err != nil {
		return nil
	}
	c := s.cals[id]
	if c == nil || !strings.HasPrefix(tail, "events") {
		return nil
	}
	return c
}

func (s *CalDAV) principalProps() string {
	return `<d:current-user-principal><d:href>` + s.principalPath() + `</d:href></d:current-user-principal>` +
		`<c:calendar-home-set><d:href>` + s.homePath() + `</d:href></c:calendar-home-set>`
}

func (s *CalDAV) calendarResponse(c *CalDAVCalendar) string {
	rt := `<d:collection/><c:calendar/>`
	if c.Shared {
		rt += `<cs:shared/>`
	}
	props := `<d:resourcetype>` + rt + `</d:resourcetype><d:displayname>` + xmlEsc(c.Name) + `</d:displayname>` +
		`<cs:getctag>ctag-` + strconv.Itoa(c.rev) + `</cs:getctag><d:sync-token>` + syncToken(c) + `</d:sync-token>`
	if c.Color != "" {
		props += `<a:calendar-color>` + xmlEsc(c.Color) + `</a:calendar-color>`
	}
	if c.Order != 0 {
		props += `<a:calendar-order>` + strconv.Itoa(c.Order) + `</a:calendar-order>`
	}
	comps := c.Components
	if comps == nil {
		comps = []string{"VEVENT"}
	}
	props += `<c:supported-calendar-component-set>`
	for _, k := range comps {
		props += `<c:comp name="` + k + `"/>`
	}
	props += `</c:supported-calendar-component-set>`
	if c.Privileges != nil {
		props += `<d:current-user-privilege-set>`
		for _, p := range c.Privileges {
			props += `<d:privilege><d:` + p + `/></d:privilege>`
		}
		props += `</d:current-user-privilege-set>`
	}
	return s.response(CalendarHref(c.ID), props)
}

func (s *CalDAV) dataResponse(c *CalDAVCalendar, name string, o *calObject) string {
	return s.response(CalendarHref(c.ID)+name, `<d:getetag>`+xmlEsc(o.etag)+`</d:getetag><c:calendar-data>`+xmlEsc(o.data)+`</c:calendar-data>`)
}

func (s *CalDAV) response(href, props string) string {
	return `<d:response><d:href>` + href + `</d:href><d:propstat><d:prop>` + props +
		`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
}

func (s *CalDAV) multistatus(w http.ResponseWriter, responses string) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" `+
		`xmlns:cs="http://calendarserver.org/ns/" xmlns:a="http://apple.com/ns/ical/">`+responses+`</d:multistatus>`)
}

func rootName(body []byte) string {
	d := xml.NewDecoder(strings.NewReader(string(body)))
	for {
		tok, err := d.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local
		}
	}
}

func hrefsIn(body []byte) []string {
	var q struct {
		Hrefs []string `xml:"href"`
	}
	_ = xml.Unmarshal(body, &q)
	return q.Hrefs
}

// Google-style calendar IDs SeedGoogle puts on a server.
const (
	GoogleHolidaysTR = "en.turkish#holiday@group.v.calendar.google.com"
	GoogleBirthdays  = "addressbook#contacts@group.v.calendar.google.com"
	GoogleTeam       = "team123@group.calendar.google.com"
	GoogleShared     = "colleague@example.org"
)

// SeedGoogle fills the server with a Google account's calendars around the
// week starting on monday (a Monday, any zone): the user's own (weekly
// standup on Tuesday, Wednesday and Thursday at 10:00 Istanbul time, the
// second Wednesday's moved to 14:00 and the second Tuesday's cancelled; a
// Meet call with guests who answered differently and a phone dial-in; a
// three-day all-day offsite), a team calendar, birthdays, a colleague's
// shared calendar and Turkey's holidays.
func (s *CalDAV) SeedGoogle(monday time.Time) {
	day := func(n int) string { return monday.AddDate(0, 0, n).Format("20060102") }
	user := s.user
	s.PutCalendar(CalDAVCalendar{ID: user, Name: user, Color: "#9FE1E7FF"})
	s.PutCalendar(CalDAVCalendar{ID: GoogleTeam, Name: "Team", Color: "#F83A22"})
	s.PutCalendar(CalDAVCalendar{ID: GoogleBirthdays, Name: "Birthdays", Color: "#92E1C0"})
	s.PutCalendar(CalDAVCalendar{ID: GoogleShared, Name: "Colleague", Color: "#B99AFF"})
	s.PutCalendar(CalDAVCalendar{ID: GoogleHolidaysTR, Name: "Holidays in Turkey", Color: "#16A765"})
	tz := `BEGIN:VTIMEZONE
TZID:Europe/Istanbul
X-LIC-LOCATION:Europe/Istanbul
BEGIN:STANDARD
TZOFFSETFROM:+0300
TZOFFSETTO:+0300
TZNAME:GMT+3
DTSTART:19700101T000000
END:STANDARD
END:VTIMEZONE
`
	s.PutEvent(user, "standup.ics", `BEGIN:VCALENDAR
PRODID:-//Google Inc//Google Calendar 70.9054//EN
VERSION:2.0
`+tz+`BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:`+day(1)+`T100000
DTEND;TZID=Europe/Istanbul:`+day(1)+`T103000
RRULE:FREQ=WEEKLY;BYDAY=TU,WE,TH
UID:standup@google.com
SUMMARY:Standup
ORGANIZER;CN=`+user+`:mailto:`+user+`
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;CN=`+user+`:mailto:`+user+`
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;CN=Ayşe:mailto:ayse@example.org
X-GOOGLE-CONFERENCE:https://meet.google.com/aaa-bbbb-ccc
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:`+day(9)+`T140000
DTEND;TZID=Europe/Istanbul:`+day(9)+`T143000
RECURRENCE-ID;TZID=Europe/Istanbul:`+day(9)+`T100000
UID:standup@google.com
SUMMARY:Standup (moved)
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:`+day(8)+`T100000
DTEND;TZID=Europe/Istanbul:`+day(8)+`T103000
RECURRENCE-ID;TZID=Europe/Istanbul:`+day(8)+`T100000
UID:standup@google.com
STATUS:CANCELLED
SUMMARY:Standup
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(user, "roadmap.ics", `BEGIN:VCALENDAR
PRODID:-//Google Inc//Google Calendar 70.9054//EN
VERSION:2.0
`+tz+`BEGIN:VEVENT
DTSTART;TZID=Europe/Istanbul:`+day(3)+`T150000
DTEND;TZID=Europe/Istanbul:`+day(3)+`T160000
UID:roadmap@google.com
SUMMARY:Roadmap review
LOCATION:Room 1
ORGANIZER;CN=Ayşe:mailto:ayse@example.org
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;CN=Ayşe:mailto:ayse@example.org
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=TENTATIVE;CN=Me:mailto:`+user+`
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=OPT-PARTICIPANT;PARTSTAT=DECLINED;CN=Bob:mailto:bob@example.org
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;CN=Can:mailto:can@example.org
ATTENDEE;CUTYPE=RESOURCE;PARTSTAT=ACCEPTED;CN=Room 1:mailto:c_1@resource.calendar.google.com
X-GOOGLE-CONFERENCE:https://meet.google.com/abc-defg-hij
DESCRIPTION:Quarterly roadmap.\n\n-::~:~::~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~::~:~::-\nJoin with Google Meet: https://meet.google.com/abc-defg-hij\n\nJoin by phone\n(TR) +90 212 900 0000 PIN: 123 456 789#\n\nMore phone numbers: https://tel.meet/abc-defg-hij?pin=123456789\n\nPlease do not edit this section.\n-::~:~::~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~:~::~:~::-
STATUS:CONFIRMED
TRANSP:OPAQUE
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(user, "offsite.ics", `BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART;VALUE=DATE:`+day(14)+`
DTEND;VALUE=DATE:`+day(17)+`
UID:offsite@google.com
SUMMARY:Offsite
TRANSP:TRANSPARENT
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(GoogleTeam, "planning.ics", `BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART:`+day(4)+`T090000Z
DTEND:`+day(4)+`T100000Z
UID:planning@google.com
SUMMARY:Sprint planning
LOCATION:https://us02web.zoom.us/j/8123456789
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(GoogleBirthdays, "bday.ics", `BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART;VALUE=DATE:`+day(2)+`
DTEND;VALUE=DATE:`+day(3)+`
RRULE:FREQ=YEARLY
UID:bday-ayse@google.com
SUMMARY:Ayşe's birthday
TRANSP:TRANSPARENT
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(GoogleShared, "lunch.ics", `BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART:`+day(2)+`T100000Z
DTEND:`+day(2)+`T110000Z
UID:lunch@google.com
SUMMARY:Colleague's lunch
END:VEVENT
END:VCALENDAR
`)
	s.PutEvent(GoogleHolidaysTR, "republic.ics", `BEGIN:VCALENDAR
BEGIN:VEVENT
DTSTART;VALUE=DATE:`+day(5)+`
DTEND;VALUE=DATE:`+day(6)+`
UID:holiday-1@google.com
SUMMARY:Public holiday
TRANSP:TRANSPARENT
END:VEVENT
END:VCALENDAR
`)
}
