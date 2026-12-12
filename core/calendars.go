package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/caldav"
	"github.com/zalando/go-keyring"
)

// Read-only CalDAV calendars (ADR 0059): a calendar source is one sign-in to a
// CalDAV server, a mail account's (Google, iCloud, Fastmail: its 日历 switch)
// or a standalone CalDAV calendar account's; its calendars are cached in the
// local database with their event instances, about two months back and twelve
// months ahead. Godwit only reads them: it never writes to the server and never
// answers an invitation.

const (
	// ProviderGoogleCalDAV is the OAuth provider of Google's CalDAV consent:
	// the calendar scope only, signed in apart from the mail account's.
	ProviderGoogleCalDAV = "google_caldav"

	// CalendarSyncInterval is how often the backend checks every calendar source.
	CalendarSyncInterval = 15 * time.Minute
)

// A calendar source's or calendar's status, as an address book's.
const (
	CalendarStatusOK     = "ok"
	CalendarStatusError  = "error"           // the last sync failed; retried at the next round
	CalendarStatusReauth = "reauth_required" // the server refused the sign-in: the user signs in again
)

// An attendee's participation status (iCalendar PARTSTAT, lowercased).
const (
	AttendeeAccepted    = "accepted"
	AttendeeDeclined    = "declined"
	AttendeeTentative   = "tentative"
	AttendeeNeedsAction = "needs-action"
	AttendeeDelegated   = "delegated"
)

// An event's status (iCalendar STATUS, lowercased).
const (
	EventConfirmed = "confirmed"
	EventTentative = "tentative"
	EventCancelled = "cancelled"
)

// The kind of an event's video call link.
const (
	ConferenceMeet  = "meet"  // Google Meet
	ConferenceZoom  = "zoom"  // Zoom
	ConferenceTeams = "teams" // Microsoft Teams
	ConferenceOther = "other" // another service's link from CONFERENCE or X-GOOGLE-CONFERENCE
)

var (
	ErrCalendarSourceNotFound = errors.New("calendar source not found")
	ErrCalendarNotFound       = errors.New("calendar not found")
	ErrCalendarEventNotFound  = errors.New("calendar event not found")
	ErrNoCalendars            = errors.New("no calendars found on this server")
)

// CalendarSourceInput adds a calendar source. With Account set it is that mail
// account's (Preset must be LinkedCalendarPreset's): a password preset signs in
// with the account's username and keychain password, Google with OAuthFlowID
// (a ProviderGoogleCalDAV flow). Without Account it is a standalone CalDAV
// calendar account: Preset (icloud, fastmail, google, custom), URL for custom,
// Username and Password or OAuthFlowID. SyncLater returns once the source is
// saved and runs its first sync in the background (CalendarsChanged when done).
type CalendarSourceInput struct {
	Preset, Name, URL, Username, Password, OAuthFlowID string
	Client                                             OAuthClient
	Account                                            int64
	SyncLater                                          bool
}

// CalendarSource is one sign-in to a CalDAV server and its cached calendars.
// Account is the mail account it belongs to (removed with it), 0 for a
// standalone CalDAV calendar account. Status is CalendarStatusOK, Error or
// Reauth; StatusDetail is why ("auth_rejected", "token_revoked",
// "client_rejected", "credentials_missing", "keychain_unavailable",
// "network_error", "sync_failed", "invalid_url"), as an address book's.
type CalendarSource struct {
	ID                                    int64
	Account                               int64
	Preset, Name, URL, AuthType, Username string
	Status, StatusDetail                  string
	SortOrder                             int // its place in the accounts list (a linked one's is its account's)
	LastSyncedAt                          time.Time
	Calendars                             []Calendar
}

// Calendar is one calendar of a source (a CalDAV calendar collection with
// events), as Google Calendar's list on the left shows it.
type Calendar struct {
	ID      int64
	Source  int64  // its CalendarSource
	Account int64  // its source's mail account, 0 for a standalone one
	Email   string // the address its source signs in as
	Name    string
	// Color is the server's (Apple's calendar-color, as #RRGGBB); "" when it
	// has none, and the interface picks one by ID.
	Color string
	// Shown is the user's checkbox: a hidden calendar keeps syncing, its events
	// are left out of CalendarEvents and UpcomingCalendarEvents.
	Shown bool
	// ReadOnly is the server's word that the user cannot change it (no write
	// privilege): a holiday or birthday calendar, one shared read-only. Godwit
	// never writes to any calendar either way.
	ReadOnly bool
	// Primary is the source's own default calendar (Google: the one named by
	// the account's address); Mine is a calendar the signed-in user owns, as
	// Google's 我的日历 (My calendars). Others' and subscribed ones are not Mine.
	Primary, Mine bool
	Position      int // its order within its source
	LastSyncedAt  time.Time
	// Error is why its last sync failed ("" when it did not): a StatusDetail
	// key, or "forbidden" when the server refused this calendar alone.
	Error string
}

// CalendarEvent is one occurrence of an event: a one-off event, or one
// instance of a recurring one (Recurring), each with its own ID.
type CalendarEvent struct {
	ID         int64
	CalendarID int64
	UID        string // the iCalendar UID, shared by every instance of a recurring event
	// Start and End are instants (UTC; show them in the local zone), End
	// exclusive. An AllDay event's are dates: 00:00 UTC of its first day and of
	// the day after its last; show them as dates (y, m, d) without converting.
	Start, End time.Time
	AllDay     bool
	TimeZone   string // the IANA zone the event was written in, "" for UTC, floating or all-day
	Summary    string
	Location   string
	// Color is the event's own color (#RRGGBB), "" for its calendar's.
	Color string
	// Status is EventConfirmed, EventTentative or EventCancelled. A cancelled
	// instance of a recurring event is left out, as Google Calendar does.
	Status string
	// SelfStatus is the user's own answer (Attendee*) when the user is an
	// attendee, "" otherwise: a declined one is shown struck through.
	SelfStatus string
	Busy       bool // TRANSP:OPAQUE: blocks time; false for free (transparent) events
	Recurring  bool
	// ConferenceKind is Conference* when the event has a video call link,
	// ConferenceURL the link (Google Meet's, or a Zoom or Teams link found in
	// CONFERENCE, X-GOOGLE-CONFERENCE, the location or the description).
	ConferenceKind, ConferenceURL string
}

// CalendarAttendee is an event's ATTENDEE or ORGANIZER.
type CalendarAttendee struct {
	Name, Email string
	// Status is Attendee*; "" for an organizer who is not also an attendee.
	Status string
	// Role is "required", "optional", "chair" or "non-participant".
	Role string
	// Kind is the iCalendar CUTYPE, lowercased: "individual", "group",
	// "resource", "room"; "" when the server gives none (an individual).
	Kind      string
	Organizer bool // the event's organizer
	Self      bool // one of the source's or its mail account's addresses
}

// CalendarEventDetail is an event's popover: the occurrence and what only it shows.
type CalendarEventDetail struct {
	CalendarEvent
	Description string // plain text
	URL         string // the event's URL property
	// Phone is the dial-in number of the event's call, when the server says
	// (Google's "Join by phone"); PhonePIN its PIN, PhoneMoreURL the page of
	// more numbers.
	Phone, PhonePIN, PhoneMoreURL string
	Organizer                     CalendarAttendee // zero when the event has none
	// Attendees are the guests, the organizer among them (Organizer) when the
	// server lists it as an attendee, as Google does.
	Attendees []CalendarAttendee
	// RRule is the recurring event's rule (RFC 5545 RRULE value, e.g.
	// "FREQ=WEEKLY;BYDAY=TU,WE,TH"), "" for a one-off event; calfmt.Recurrence
	// puts it in words ("Weekly on Tuesday, Wednesday, Thursday").
	RRule string
}

// LinkedCalendarPreset is the preset of the calendars acc's credentials
// reach, "" when its provider has no CalDAV of its own.
func LinkedCalendarPreset(acc Account) string {
	return LinkedAddressBookPreset(acc)
}

var calendarPresetURLs = map[string]string{
	PresetICloud:   "https://caldav.icloud.com",
	PresetFastmail: "https://caldav.fastmail.com",
	PresetGoogle:   "https://apidata.googleusercontent.com/caldav/v2/",
}

// SetCalendarPresetURLForTest overrides a preset's default URL until t ends.
func SetCalendarPresetURLForTest(t interface{ Cleanup(func()) }, preset, rawURL string) {
	prev := maps.Clone(calendarPresetURLs)
	calendarPresetURLs[preset] = rawURL
	t.Cleanup(func() { calendarPresetURLs = prev })
}

type calendarSourceRecord struct {
	CalendarSource
	OAuthClientID string
}

// csPriority orders calendar sources (as cs) by the accounts list, as abPriority.
const csPriority = `COALESCE((SELECT position FROM accounts WHERE id = cs.account_id), cs.sort_order), cs.account_id IS NULL, COALESCE(cs.account_id, cs.id)`

// csCols are scanCalendarSource's columns of calendar_sources cs.
const csCols = `cs.id, cs.preset, cs.name, cs.url, cs.auth_type, cs.username, cs.oauth_client_id,
	COALESCE((SELECT position FROM accounts WHERE id = cs.account_id), cs.sort_order), cs.status, cs.status_detail, cs.last_synced_at, COALESCE(cs.account_id, 0)`

// calCols are scanCalendar's columns of calendars c joined with their source cs.
const calCols = `c.id, c.source_id, COALESCE(cs.account_id, 0), COALESCE((SELECT email FROM accounts WHERE id = cs.account_id), cs.username),
	c.name, c.color, c.shown, c.read_only, c.is_primary, c.mine, c.position, c.last_synced_at, c.error`

// evCols are scanCalendarEvent's columns of calendar_events e.
const evCols = `e.id, e.calendar_id, e.uid, e.start, e.end, e.all_day, e.tz, e.summary, e.location, e.color,
	e.status, e.self_status, e.busy, e.recurring, e.conference_kind, e.conference_url`

func unixTime(v any) time.Time {
	if ts := store.Int(v); ts > 0 {
		return time.Unix(ts, 0).UTC()
	}
	return time.Time{}
}

func scanCalendarSource(r []any) calendarSourceRecord {
	return calendarSourceRecord{
		CalendarSource: CalendarSource{
			ID:           store.Int(r[0]),
			Preset:       store.Str(r[1]),
			Name:         store.Str(r[2]),
			URL:          store.Str(r[3]),
			AuthType:     store.Str(r[4]),
			Username:     store.Str(r[5]),
			SortOrder:    int(store.Int(r[7])),
			Status:       store.Str(r[8]),
			StatusDetail: store.Str(r[9]),
			LastSyncedAt: unixTime(r[10]),
			Account:      store.Int(r[11]),
		},
		OAuthClientID: store.Str(r[6]),
	}
}

func scanCalendar(r []any) Calendar {
	return Calendar{
		ID:           store.Int(r[0]),
		Source:       store.Int(r[1]),
		Account:      store.Int(r[2]),
		Email:        store.Str(r[3]),
		Name:         store.Str(r[4]),
		Color:        store.Str(r[5]),
		Shown:        store.Int(r[6]) != 0,
		ReadOnly:     store.Int(r[7]) != 0,
		Primary:      store.Int(r[8]) != 0,
		Mine:         store.Int(r[9]) != 0,
		Position:     int(store.Int(r[10])),
		LastSyncedAt: unixTime(r[11]),
		Error:        store.Str(r[12]),
	}
}

func scanCalendarEvent(r []any) CalendarEvent {
	return CalendarEvent{
		ID:             store.Int(r[0]),
		CalendarID:     store.Int(r[1]),
		UID:            store.Str(r[2]),
		Start:          time.Unix(store.Int(r[3]), 0).UTC(),
		End:            time.Unix(store.Int(r[4]), 0).UTC(),
		AllDay:         store.Int(r[5]) != 0,
		TimeZone:       store.Str(r[6]),
		Summary:        store.Str(r[7]),
		Location:       store.Str(r[8]),
		Color:          store.Str(r[9]),
		Status:         store.Str(r[10]),
		SelfStatus:     store.Str(r[11]),
		Busy:           store.Int(r[12]) != 0,
		Recurring:      store.Int(r[13]) != 0,
		ConferenceKind: store.Str(r[14]),
		ConferenceURL:  store.Str(r[15]),
	}
}

func mapCalDAVErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, caldav.ErrInvalidURL):
		return ErrBaseURLInvalid
	case errors.Is(err, caldav.ErrScheme):
		return ErrBaseURLScheme
	case errors.Is(err, caldav.ErrAuthFailed):
		return backend.ErrAuthFailed
	case errors.Is(err, caldav.ErrNoCalendars):
		return ErrNoCalendars
	}
	return err
}

func (s *Service) notifyCalendarsChanged() {
	s.bus.Publish(events.Event{Type: events.CalendarsChanged})
}

func normalizeCalendarPreset(in CalendarSourceInput) (preset, authType, rawURL string, err error) {
	preset = strings.ToLower(strings.TrimSpace(in.Preset))
	if preset == "" {
		preset = PresetCustom
		if in.OAuthFlowID != "" {
			preset = PresetGoogle
		}
	}
	switch preset {
	case PresetICloud, PresetFastmail:
		authType = "password"
	case PresetGoogle:
		authType = "oauth"
	case PresetCustom:
		authType = "password"
		if in.OAuthFlowID != "" {
			authType = "oauth"
		}
	default:
		return "", "", "", fmt.Errorf("unknown calendar preset %q", in.Preset)
	}
	rawURL = strings.TrimSpace(in.URL)
	if rawURL == "" {
		rawURL = calendarPresetURLs[preset]
	}
	return preset, authType, rawURL, nil
}

// calendarEffectiveURL is the start URL AddCalendarSource dials for in, "" when it has none.
func calendarEffectiveURL(in CalendarSourceInput) string {
	_, _, rawURL, err := normalizeCalendarPreset(in)
	if err != nil {
		return ""
	}
	u, err := caldav.NormalizeURL(rawURL)
	if err != nil {
		return ""
	}
	return u.String()
}

// auditCalendarSync audits a call that reaches source id's server now (0:
// every one SyncCalendars(0) reaches), by its host, before it dials (ADR 0003).
func (s *Service) auditCalendarSync(ctx context.Context, action string, id int64) error {
	if _, ok := apiAudit(ctx, action, id); !ok {
		return nil
	}
	var dests []string
	if id >= 0 {
		q, args := "SELECT url FROM calendar_sources cs WHERE url != '' AND id = ?", []any{id}
		if id == 0 {
			q, args = "SELECT url FROM calendar_sources cs WHERE url != '' AND status != '"+CalendarStatusReauth+"' ORDER BY "+csPriority, nil
		}
		rows, err := s.db.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		for _, r := range rows.Values {
			dests = append(dests, store.Str(r[0]))
		}
	}
	return s.auditAPI(ctx, action, id, dests...)
}

func defaultCalendarSourceName(preset string, home *url.URL) string {
	switch preset {
	case PresetICloud:
		return "iCloud"
	case PresetFastmail:
		return "Fastmail"
	case PresetGoogle:
		return "Google"
	}
	if home != nil && home.Hostname() != "" {
		return home.Hostname()
	}
	return "CalDAV"
}

func (s *Service) calendarFlowGrant(flowID, wantEmail string) (oauthGrant, error) {
	s.oauthMu.Lock()
	g, ok := s.grants[flowID]
	s.oauthMu.Unlock()
	if !ok {
		return oauthGrant{}, ErrUnknownFlow
	}
	if g.provider != ProviderGoogleCalDAV {
		return oauthGrant{}, ErrProviderMismatch
	}
	if wantEmail != "" && g.Email != "" && !strings.EqualFold(g.Email, strings.TrimSpace(wantEmail)) {
		return oauthGrant{}, ErrWrongAccount
	}
	return g, nil
}

// calendarRow is a server's calendar as Godwit keeps it.
type calendarRow struct {
	caldav.Calendar
	primary, mine, readOnly bool
	position                int
}

// arrangeCalendars says which calendars are the user's own and orders them
// as Google Calendar's list: the primary, the user's own, then the others.
// google: the source is Google's, whose hrefs name its calendar IDs; user is
// the address the source signs in as.
func arrangeCalendars(google bool, user string, cals []caldav.Calendar) []calendarRow {
	rows := make([]calendarRow, len(cals))
	firstMine := -1
	for i, c := range cals {
		r := calendarRow{Calendar: c, mine: !c.Delegated && !c.Shared, readOnly: c.ReadOnly}
		if id := caldav.GoogleCalendarID(c.Href); google && id != "" {
			lid := strings.ToLower(id)
			switch {
			case strings.EqualFold(id, user):
				r.primary, r.mine = true, true
			case strings.HasSuffix(lid, "@group.v.calendar.google.com"): // holidays, birthdays: Google's own
				r.readOnly = true
				r.mine = strings.Contains(lid, "#contacts@")
			case strings.HasSuffix(lid, "@import.calendar.google.com"): // subscribed by URL
				r.readOnly, r.mine = true, false
			case strings.HasSuffix(lid, "@group.calendar.google.com"): // a secondary calendar
			default: // another person's calendar
				r.mine = false
			}
		} else if r.mine && firstMine < 0 && !google {
			firstMine = i
		}
		rows[i] = r
	}
	if firstMine >= 0 {
		// The server's first own calendar by its order: its default.
		best := firstMine
		for i, r := range rows {
			if r.mine && r.Order < rows[best].Order {
				best = i
			}
		}
		rows[best].primary = true
	}
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	rank := func(r calendarRow) int {
		switch {
		case r.primary:
			return 0
		case r.mine:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(order, func(a, b int) int {
		ra, rb := rows[a], rows[b]
		return cmp.Or(cmp.Compare(rank(ra), rank(rb)), cmp.Compare(ra.Order, rb.Order),
			cmp.Compare(strings.ToLower(ra.Name), strings.ToLower(rb.Name)), cmp.Compare(ra.Href, rb.Href))
	})
	out := make([]calendarRow, len(rows))
	for pos, i := range order {
		out[pos] = rows[i]
		out[pos].position = pos
	}
	return out
}

func (s *Service) calendarSourceRecord(ctx context.Context, id int64) (calendarSourceRecord, error) {
	rows, err := s.db.Query(ctx, `SELECT `+csCols+` FROM calendar_sources cs WHERE cs.id = ?`, id)
	if err != nil {
		return calendarSourceRecord{}, err
	}
	if len(rows.Values) == 0 {
		return calendarSourceRecord{}, ErrCalendarSourceNotFound
	}
	return scanCalendarSource(rows.Values[0]), nil
}

// resolveCalendarSourceClient is the OAuth client calendar source id was added with, zero for the public one.
func (s *Service) resolveCalendarSourceClient(ctx context.Context, id int64) (OAuthClient, error) {
	rec, err := s.calendarSourceRecord(ctx, id)
	if err != nil || rec.OAuthClientID == "" {
		return OAuthClient{}, err
	}
	secret, err := keychainGet(s.calendarOAuthClientUser(id))
	if err != nil {
		return OAuthClient{}, fmt.Errorf("read the OAuth client secret from the keychain: %w", err)
	}
	return OAuthClient{ID: rec.OAuthClientID, Secret: secret}, nil
}

// calendarsOf returns the calendars of sources ids (nil: every source), by
// the accounts list's order then each source's.
func (s *Service) calendarsOf(ctx context.Context, ids []int64) ([]Calendar, error) {
	q := `SELECT ` + calCols + ` FROM calendars c JOIN calendar_sources cs ON cs.id = c.source_id`
	var args []any
	if ids != nil {
		if len(ids) == 0 {
			return nil, nil
		}
		q += ` WHERE c.source_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := s.db.Query(ctx, q+` ORDER BY `+csPriority+`, c.position, c.id`, args...)
	if err != nil {
		return nil, err
	}
	out := make([]Calendar, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = scanCalendar(r)
	}
	return out, nil
}

func (s *Service) getCalendarSource(ctx context.Context, id int64) (CalendarSource, error) {
	rec, err := s.calendarSourceRecord(ctx, id)
	if err != nil {
		return CalendarSource{}, err
	}
	if rec.Calendars, err = s.calendarsOf(ctx, []int64{id}); err != nil {
		return CalendarSource{}, err
	}
	return rec.CalendarSource, nil
}

// ListCalendarSources returns every calendar source with its calendars, in the
// accounts list's order: Settings' 日历 sections.
func (s *Service) ListCalendarSources(ctx context.Context) ([]CalendarSource, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	rows, err := s.db.Query(ctx, `SELECT `+csCols+` FROM calendar_sources cs ORDER BY `+csPriority)
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	cals, err := s.calendarsOf(ctx, nil)
	if err != nil {
		return nil, err
	}
	bySource := map[int64][]Calendar{}
	for _, c := range cals {
		bySource[c.Source] = append(bySource[c.Source], c)
	}
	out := make([]CalendarSource, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = scanCalendarSource(r).CalendarSource
		out[i].Calendars = bySource[out[i].ID]
	}
	return out, nil
}

// AddCalendarSource discovers the server's calendars with in's sign-in, stores
// the credentials in the keychain (a linked password source uses its
// account's), saves the source and its calendars, all shown, and syncs them
// (later, with SyncLater). It reaches the server now and every
// CalendarSyncInterval after (audited, ADR 0003). A mail account whose
// calendars are on already gets its source back as it is.
func (s *Service) AddCalendarSource(ctx context.Context, in CalendarSourceInput) (CalendarSource, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarSource{}, err
	}
	defer end()
	var dests []string
	if u := calendarEffectiveURL(in); u != "" {
		dests = []string{u}
	}
	if err := s.auditAPI(ctx, "AddCalendarSource", 0, dests...); err != nil {
		return CalendarSource{}, err
	}
	if err := s.KeychainStatus(ctx); err != nil {
		return CalendarSource{}, err
	}
	preset, authType, rawURL, err := normalizeCalendarPreset(in)
	if err != nil {
		return CalendarSource{}, err
	}
	startURL, err := caldav.NormalizeURL(rawURL)
	if err != nil {
		return CalendarSource{}, mapCalDAVErr(err)
	}
	// linked reuses the account's password: no copy is kept, and the server
	// refusing it leaves the source waiting for one of its own.
	linked := in.Account != 0 && authType == "password"
	if in.Account != 0 {
		acc, err := s.account(ctx, in.Account)
		if err != nil {
			return CalendarSource{}, err
		}
		if p := LinkedCalendarPreset(acc); p == "" || p != preset {
			return CalendarSource{}, fmt.Errorf("account %d has no %q calendars", in.Account, preset)
		}
		rows, err := s.db.Query(ctx, "SELECT id FROM calendar_sources WHERE account_id = ?", in.Account)
		if err != nil {
			return CalendarSource{}, err
		}
		if len(rows.Values) > 0 {
			return s.getCalendarSource(ctx, store.Int(rows.Values[0][0]))
		}
		// Google's sign-in is the address's; a password one, the account's username.
		in.Username = acc.Email
		if linked {
			in.Username = cmp.Or(acc.Username, acc.Email)
			if in.Password, err = keychainGet(s.keyringUser(acc.ID)); err != nil {
				return CalendarSource{}, err
			}
		}
	}

	var (
		creds    caldav.Credentials
		grant    oauthGrant
		username string
		secret   string
		client   OAuthClient
	)
	if authType == "oauth" {
		if grant, err = s.calendarFlowGrant(in.OAuthFlowID, in.Username); err != nil {
			return CalendarSource{}, err
		}
		if grant.RefreshToken == "" {
			return CalendarSource{}, errors.New("the provider granted no refresh token")
		}
		keychainValues.Add(grant.AccessToken)
		keychainValues.Add(grant.RefreshToken)
		s.secrets.Add(grant.AccessToken)
		s.secrets.Add(grant.RefreshToken)
		creds.BearerToken = grant.AccessToken
		username = cmp.Or(strings.TrimSpace(in.Username), grant.Email)
		secret = grant.RefreshToken
		client = grant.client
		if in.Client.ID != "" {
			client = in.Client
		}
	} else {
		username, secret = strings.TrimSpace(in.Username), in.Password
		if username == "" || secret == "" {
			return CalendarSource{}, backend.ErrAuthFailed
		}
		s.secrets.Add(secret)
		creds.Username, creds.Password = username, secret
	}

	googleUser := ""
	if preset == PresetGoogle {
		googleUser = username
	}
	home, disc, err := s.caldavClient().Discover(ctx, startURL, creds, googleUser)
	refused := linked && errors.Is(err, caldav.ErrAuthFailed)
	if err != nil && !refused {
		return CalendarSource{}, mapCalDAVErr(err)
	}
	status, detail := CalendarStatusOK, ""
	if refused {
		home, status, detail = startURL.String(), CalendarStatusReauth, "auth_rejected"
	}
	homeURL, _ := url.Parse(home)
	if authType == "oauth" {
		if _, ok := s.takeGrant(in.OAuthFlowID); !ok {
			return CalendarSource{}, ErrUnknownFlow
		}
	}

	name := cmp.Or(strings.TrimSpace(in.Name), defaultCalendarSourceName(preset, homeURL))
	var account any // NULL: standalone, last in the accounts list
	if in.Account != 0 {
		account = in.Account
	}
	s.cal.writeMu.Lock()
	res, err := s.db.Execute(ctx, `INSERT INTO calendar_sources
		(preset, name, url, auth_type, username, oauth_client_id, sort_order, status, status_detail, last_synced_at, created_at, account_id)
		VALUES (?, ?, ?, ?, ?, ?, (`+nextListPosition+`), ?, ?, 0, ?, ?)`,
		preset, name, home, authType, username, client.ID, status, detail, s.clk().Now().Unix(), account)
	if err != nil {
		s.cal.writeMu.Unlock()
		return CalendarSource{}, err
	}
	id := res.LastInsertID
	undo := func() {
		s.forgetCalendarSource(id)
		_, _ = s.db.Execute(context.WithoutCancel(ctx), "DELETE FROM calendar_sources WHERE id = ?", id)
		s.cal.writeMu.Unlock()
	}
	if !linked { // a linked one signs in with the account's entry (calendarCredentials)
		if err := keychainSet(s.calendarKeyringUser(id), secret); err != nil {
			undo()
			return CalendarSource{}, fmt.Errorf("save credentials to keychain: %w", err)
		}
	}
	if client.ID != "" && client.Secret != "" {
		s.secrets.Add(client.Secret)
		if err := keychainSet(s.calendarOAuthClientUser(id), client.Secret); err != nil {
			undo()
			return CalendarSource{}, fmt.Errorf("save OAuth client secret to keychain: %w", err)
		}
	}
	if authType == "oauth" {
		s.cacheCalendarToken(id, grant.Grant)
	}
	rows := arrangeCalendars(preset == PresetGoogle || caldav.IsGoogle(startURL), username, disc)
	stmts := make([]sqlite.Statement, len(rows))
	for i, r := range rows {
		stmts[i] = insertCalendarStmt(id, r)
	}
	if len(stmts) > 0 {
		if _, err := s.db.Transaction(context.WithoutCancel(ctx), stmts); err != nil {
			undo()
			return CalendarSource{}, err
		}
	}
	s.cal.writeMu.Unlock()

	switch {
	case refused:
	case in.SyncLater:
		go func() {
			ctx, end, err := s.begin(context.Background(), 0)
			if err != nil {
				return
			}
			defer end()
			_ = s.syncOneCalendarSource(ctx, id)
			s.notifyCalendarsChanged()
		}()
	default:
		_ = s.syncOneCalendarSource(ctx, id)
	}
	if s.opts.AutoSync {
		s.armCalendarTimer(CalendarSyncInterval)
	}
	s.notifyCalendarsChanged()
	return s.getCalendarSource(ctx, id)
}

func insertCalendarStmt(source int64, r calendarRow) sqlite.Statement {
	return sqlite.Statement{
		SQL: `INSERT INTO calendars (source_id, href, name, color, position, shown, read_only, is_primary, mine)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		Args: []any{source, r.Href, r.Name, r.Color, r.position, b2i(r.readOnly), b2i(r.primary), b2i(r.mine)},
	}
}

// RemoveCalendarSource deletes the source with its calendars and cached events
// and its keychain entries: a mail account's 日历 switch turned off.
func (s *Service) RemoveCalendarSource(ctx context.Context, id int64) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	s.cal.writeMu.Lock()
	// Durable before its keychain entries go: power loss must not bring the row back without them.
	res, err := s.db.DurableExecute(ctx, "DELETE FROM calendar_sources WHERE id = ?", id)
	s.cal.writeMu.Unlock()
	if err != nil {
		return err
	}
	if res.Changes == 0 {
		return ErrCalendarSourceNotFound
	}
	kerr := s.forgetCalendarSource(id)
	s.notifyCalendarsChanged()
	return kerr
}

// RenameCalendarSource sets the name a standalone source shows under; blank names are refused.
func (s *Service) RenameCalendarSource(ctx context.Context, id int64, name string) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a calendar account needs a name")
	}
	res, err := s.db.Execute(ctx, "UPDATE calendar_sources SET name = ? WHERE id = ?", name, id)
	if err != nil {
		return err
	}
	if res.Changes == 0 {
		return ErrCalendarSourceNotFound
	}
	s.notifyCalendarsChanged()
	return nil
}

// UpdateCalendarSourceAuth replaces the source's password, or its Google grant
// with oauthFlowID's (client: the user's own OAuth client, zero for the one the
// flow used), checks it against the server, clears a reauth status and syncs.
func (s *Service) UpdateCalendarSourceAuth(ctx context.Context, id int64, password, oauthFlowID string, client OAuthClient) (CalendarSource, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarSource{}, err
	}
	defer end()
	if err := s.auditCalendarSync(ctx, "UpdateCalendarSourceAuth", id); err != nil {
		return CalendarSource{}, err
	}
	rec, err := s.calendarSourceRecord(ctx, id)
	if err != nil {
		return CalendarSource{}, err
	}
	homeURL, err := caldav.NormalizeURL(rec.URL)
	if err != nil {
		return CalendarSource{}, mapCalDAVErr(err)
	}
	cals, err := s.calendarsOf(ctx, []int64{id})
	if err != nil {
		return CalendarSource{}, err
	}
	googleUser := ""
	if rec.Preset == PresetGoogle {
		googleUser = rec.Username
	}
	// check signs in with creds: the calendars' listing, or discovery for a
	// source whose sign-in was refused before any was found.
	check := func(creds caldav.Credentials) (string, error) {
		if len(cals) == 0 {
			home, _, err := s.caldavClient().Discover(ctx, homeURL, creds, googleUser)
			return home, mapCalDAVErr(err)
		}
		_, err := s.caldavClient().ListCalendars(ctx, homeURL, creds)
		if errors.Is(err, caldav.ErrTruncated) {
			err = nil
		}
		return rec.URL, mapCalDAVErr(err)
	}

	if rec.AuthType == "oauth" {
		g, err := s.calendarFlowGrant(oauthFlowID, rec.Username)
		if err != nil {
			return CalendarSource{}, err
		}
		if g.RefreshToken == "" {
			return CalendarSource{}, errors.New("the provider granted no refresh token")
		}
		keychainValues.Add(g.AccessToken)
		keychainValues.Add(g.RefreshToken)
		s.secrets.Add(g.AccessToken)
		s.secrets.Add(g.RefreshToken)
		home, err := check(caldav.Credentials{BearerToken: g.AccessToken})
		if err != nil {
			return CalendarSource{}, err
		}
		sem := s.calendarRefreshLock(id)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return CalendarSource{}, ctx.Err()
		}
		err = func() error {
			defer func() { <-sem }()
			if _, ok := s.takeGrant(oauthFlowID); !ok {
				return ErrUnknownFlow
			}
			chosen := g.client
			if client.ID != "" {
				chosen = client
			}
			if err := keychainSet(s.calendarKeyringUser(id), g.RefreshToken); err != nil {
				return fmt.Errorf("save credentials to keychain: %w", err)
			}
			if chosen.ID != "" && chosen.Secret != "" {
				s.secrets.Add(chosen.Secret)
				if err := keychainSet(s.calendarOAuthClientUser(id), chosen.Secret); err != nil {
					return fmt.Errorf("save OAuth client secret to keychain: %w", err)
				}
			} else {
				_ = keychainDelete(s.calendarOAuthClientUser(id))
			}
			s.cacheCalendarToken(id, g.Grant)
			_, err := s.db.Execute(ctx, "UPDATE calendar_sources SET url = ?, oauth_client_id = ?, status = 'ok', status_detail = '' WHERE id = ?", home, chosen.ID, id)
			return err
		}()
		if err != nil {
			return CalendarSource{}, err
		}
	} else {
		if password == "" {
			return CalendarSource{}, backend.ErrAuthFailed
		}
		s.secrets.Add(password)
		home, err := check(caldav.Credentials{Username: rec.Username, Password: password})
		if err != nil {
			return CalendarSource{}, err
		}
		if err := keychainSet(s.calendarKeyringUser(id), password); err != nil {
			return CalendarSource{}, fmt.Errorf("save credentials to keychain: %w", err)
		}
		if _, err := s.db.Execute(ctx, "UPDATE calendar_sources SET url = ?, status = 'ok', status_detail = '' WHERE id = ?", home, id); err != nil {
			return CalendarSource{}, err
		}
	}
	s.clearCalendarBackoff(id)
	_ = s.syncOneCalendarSource(ctx, id)
	if s.opts.AutoSync {
		s.armCalendarTimer(CalendarSyncInterval)
	}
	s.notifyCalendarsChanged()
	return s.getCalendarSource(ctx, id)
}

// SyncCalendars syncs source id's calendars now, or every source's with id 0
// (a source waiting for the user to sign in again is skipped by 0): Settings'
// 立即同步, the calendar page's refresh and Sync All. Calendars whose ctag and
// sync token are unchanged are not fetched again.
func (s *Service) SyncCalendars(ctx context.Context, id int64) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	if err := s.auditCalendarSync(ctx, "SyncCalendars", id); err != nil {
		return err
	}
	if id < 0 {
		return ErrCalendarSourceNotFound
	}
	if id > 0 {
		err := s.syncOneCalendarSource(ctx, id)
		if !errors.Is(err, ErrCalendarSourceNotFound) {
			s.notifyCalendarsChanged()
		}
		return err
	}
	rows, err := s.db.Query(ctx, "SELECT cs.id FROM calendar_sources cs WHERE cs.status != '"+CalendarStatusReauth+"' ORDER BY "+csPriority)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows.Values {
		if err := s.syncOneCalendarSource(ctx, store.Int(r[0])); err != nil && !errors.Is(err, ErrCalendarSourceNotFound) {
			errs = append(errs, err)
		}
	}
	if len(rows.Values) > 0 {
		s.notifyCalendarsChanged()
	}
	return errors.Join(errs...)
}

// ListCalendars returns every calendar of every source, by the accounts list's
// order then each source's: the calendar page's list with its checkboxes.
func (s *Service) ListCalendars(ctx context.Context) ([]Calendar, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	return s.calendarsOf(ctx, nil)
}

// SetCalendarShown shows or hides calendar id's events (its checkbox). A
// hidden calendar keeps syncing, so showing it again is immediate.
func (s *Service) SetCalendarShown(ctx context.Context, id int64, shown bool) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	res, err := s.db.Execute(ctx, "UPDATE calendars SET shown = ? WHERE id = ?", b2i(shown), id)
	if err != nil {
		return err
	}
	if res.Changes == 0 {
		return ErrCalendarNotFound
	}
	s.notifyCalendarsChanged()
	return nil
}

// dateOf is t's date in its own zone, as 00:00 UTC.
func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// maxCalendarEvents bounds one CalendarEvents answer.
const maxCalendarEvents = 20000

// CalendarEvents returns the shown calendars' event occurrences that overlap
// [from, to): a timed one by its instants, an all-day one by its dates in
// from's and to's zone. Cancelled instances are left out; the rest are ordered
// by start, all-day first on a tie, then by end and ID. The cache spans about
// two months back and twelve months ahead of today: a range beyond it returns
// what is cached.
func (s *Service) CalendarEvents(ctx context.Context, from, to time.Time) ([]CalendarEvent, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	if !to.After(from) {
		return nil, nil
	}
	fromD, toD := dateOf(from), dateOf(to)
	if to.Hour() != 0 || to.Minute() != 0 || to.Second() != 0 || to.Nanosecond() != 0 {
		toD = toD.AddDate(0, 0, 1) // to's day is in part
	}
	rows, err := s.db.Query(ctx, `SELECT `+evCols+` FROM calendar_events e JOIN calendars c ON c.id = e.calendar_id
		WHERE c.shown = 1 AND e.status != '`+EventCancelled+`' AND (
			(e.all_day = 0 AND e.start < ? AND (e.end > ? OR e.start >= ?)) OR
			(e.all_day = 1 AND e.start < ? AND e.end > ?))
		ORDER BY e.start, e.all_day DESC, e.end, e.id LIMIT ?`,
		to.Unix(), from.Unix(), from.Unix(), toD.Unix(), fromD.Unix(), maxCalendarEvents)
	if err != nil {
		return nil, err
	}
	out := make([]CalendarEvent, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = scanCalendarEvent(r)
	}
	return out, nil
}

// UpcomingCalendarEvents returns up to limit of the shown calendars' next
// timed occurrences, the ones under way first: those that end after now and
// start before until, by start. All-day, cancelled and declined ones are left
// out, for the menu bar's next meeting and the next-up panel.
func (s *Service) UpcomingCalendarEvents(ctx context.Context, until time.Time, limit int) ([]CalendarEvent, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	now := s.clk().Now().Unix()
	rows, err := s.db.Query(ctx, `SELECT `+evCols+` FROM calendar_events e JOIN calendars c ON c.id = e.calendar_id
		WHERE c.shown = 1 AND e.all_day = 0 AND e.status != '`+EventCancelled+`' AND e.self_status != '`+AttendeeDeclined+`'
			AND e.end > ? AND e.start < ?
		ORDER BY e.start > ?, e.start, e.end, e.id LIMIT ?`, now, until.Unix(), now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]CalendarEvent, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = scanCalendarEvent(r)
	}
	return out, nil
}

// GetCalendarEvent returns occurrence id with its description, guests and rule.
func (s *Service) GetCalendarEvent(ctx context.Context, id int64) (CalendarEventDetail, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarEventDetail{}, err
	}
	defer end()
	rows, err := s.db.Query(ctx, `SELECT `+evCols+`, e.rkey, o.data, COALESCE((SELECT email FROM accounts WHERE id = cs.account_id), ''), cs.username
		FROM calendar_events e JOIN calendar_objects o ON o.id = e.object_id
		JOIN calendars c ON c.id = e.calendar_id JOIN calendar_sources cs ON cs.id = c.source_id
		WHERE e.id = ?`, id)
	if err != nil {
		return CalendarEventDetail{}, err
	}
	if len(rows.Values) == 0 {
		return CalendarEventDetail{}, ErrCalendarEventNotFound
	}
	r := rows.Values[0]
	d := CalendarEventDetail{CalendarEvent: scanCalendarEvent(r)}
	key := time.Unix(store.Int(r[16]), 0).UTC()
	obj, err := caldav.ParseObject(store.Str(r[17]), time.Local)
	if err != nil {
		return d, nil // what the row has
	}
	self := selfAddresses(store.Str(r[18]), store.Str(r[19]))
	occ := obj.Expand(caldav.Window{From: d.Start.Add(-48 * time.Hour), To: d.End.Add(48 * time.Hour)}, 0)
	i := slices.IndexFunc(occ, func(o caldav.Occurrence) bool { return o.UID == d.UID && o.Key.Equal(key) })
	if i < 0 {
		return d, nil
	}
	o := occ[i]
	ev := caldav.ReadEvent(o.Event)
	d.Description, d.URL = ev.Description, ev.URL
	d.Phone, d.PhonePIN, d.PhoneMoreURL = ev.Phone, ev.PhonePIN, ev.PhoneMoreURL
	d.RRule = o.RRule
	orgEmail := ""
	if ev.Organizer != nil {
		orgEmail = ev.Organizer.Email
		d.Organizer = calendarAttendee(*ev.Organizer, self)
		d.Organizer.Organizer = true
	}
	for _, a := range ev.Attendees {
		at := calendarAttendee(a, self)
		at.Organizer = orgEmail != "" && strings.EqualFold(a.Email, orgEmail)
		d.Attendees = append(d.Attendees, at)
	}
	return d, nil
}

func calendarAttendee(a caldav.Attendee, self map[string]bool) CalendarAttendee {
	return CalendarAttendee{
		Name: a.Name, Email: a.Email, Status: a.Status, Role: a.Role, Kind: a.Kind,
		Self: a.Email != "" && self[strings.ToLower(a.Email)],
	}
}

// selfAddresses are the addresses a source's user answers as: its mail
// account's and the one it signs in with.
func selfAddresses(addrs ...string) map[string]bool {
	m := map[string]bool{}
	for _, a := range addrs {
		if a = strings.ToLower(strings.TrimSpace(a)); strings.Contains(a, "@") {
			m[a] = true
		}
	}
	return m
}

// calendarSelfStatus is the user's own answer to ev, "" when the user is not among its attendees.
func calendarSelfStatus(ev caldav.Event, self map[string]bool) string {
	for _, a := range ev.Attendees {
		if a.Email != "" && self[strings.ToLower(a.Email)] {
			return a.Status
		}
	}
	return ""
}

// forgetCalendarSource drops a deleted source's tokens, backoff and keychain entries.
func (s *Service) forgetCalendarSource(id int64) error {
	s.cal.tokMu.Lock()
	delete(s.cal.tokens, id)
	delete(s.cal.refresh, id)
	delete(s.cal.backoff, id)
	s.cal.tokMu.Unlock()
	var errs []error
	for _, u := range []string{s.calendarKeyringUser(id), s.calendarOAuthClientUser(id)} {
		if err := keychainDelete(u); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
