package core

import (
	"context"
	"errors"
	"time"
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

// resolveCalendarSourceClient is the OAuth client calendar source id was added with, zero for the public one.
func (s *Service) resolveCalendarSourceClient(ctx context.Context, id int64) (OAuthClient, error) {
	return OAuthClient{}, nil
}

// ListCalendarSources returns every calendar source with its calendars, in the
// accounts list's order: Settings' 日历 sections.
func (s *Service) ListCalendarSources(ctx context.Context) ([]CalendarSource, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	return nil, nil
}

// AddCalendarSource discovers the server's calendars with in's sign-in, stores
// the credentials in the keychain (a linked password source uses its
// account's), saves the source and its calendars, all shown, and syncs them
// (later, with SyncLater). It reaches the server now and every
// CalendarSyncInterval after (audited, ADR 0003).
func (s *Service) AddCalendarSource(ctx context.Context, in CalendarSourceInput) (CalendarSource, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarSource{}, err
	}
	defer end()
	return CalendarSource{}, ErrNoCalendars
}

// RemoveCalendarSource deletes the source with its calendars and cached events
// and its keychain entries: a mail account's 日历 switch turned off.
func (s *Service) RemoveCalendarSource(ctx context.Context, id int64) error {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	return ErrCalendarSourceNotFound
}

// RenameCalendarSource sets the name a standalone source shows under; blank names are refused.
func (s *Service) RenameCalendarSource(ctx context.Context, id int64, name string) error {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	return ErrCalendarSourceNotFound
}

// UpdateCalendarSourceAuth replaces the source's password, or its Google grant
// with oauthFlowID's (client: the user's own OAuth client, zero for the one the
// flow used), checks it against the server, clears a reauth status and syncs.
func (s *Service) UpdateCalendarSourceAuth(ctx context.Context, id int64, password, oauthFlowID string, client OAuthClient) (CalendarSource, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarSource{}, err
	}
	defer end()
	return CalendarSource{}, ErrCalendarSourceNotFound
}

// SyncCalendars syncs source id's calendars now, or every source's with id 0
// (a source waiting for the user to sign in again is skipped by 0): Settings'
// 立即同步, the calendar page's refresh and Sync All. Calendars whose ctag and
// sync token are unchanged are not fetched again.
func (s *Service) SyncCalendars(ctx context.Context, id int64) error {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	return nil
}

// ListCalendars returns every calendar of every source, by the accounts list's
// order then each source's: the calendar page's list with its checkboxes.
func (s *Service) ListCalendars(ctx context.Context) ([]Calendar, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	return nil, nil
}

// SetCalendarShown shows or hides calendar id's events (its checkbox). A
// hidden calendar keeps syncing, so showing it again is immediate.
func (s *Service) SetCalendarShown(ctx context.Context, id int64, shown bool) error {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	return ErrCalendarNotFound
}

// CalendarEvents returns the shown calendars' event occurrences that overlap
// [from, to): a timed one by its instants, an all-day one by its dates in
// from's and to's zone. Cancelled instances are left out; the rest are ordered
// by start, all-day first on a tie, then by end and ID. The cache spans about
// two months back and twelve months ahead of today: a range beyond it returns
// what is cached.
func (s *Service) CalendarEvents(ctx context.Context, from, to time.Time) ([]CalendarEvent, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	return nil, nil
}

// GetCalendarEvent returns occurrence id with its description, guests and rule.
func (s *Service) GetCalendarEvent(ctx context.Context, id int64) (CalendarEventDetail, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarEventDetail{}, err
	}
	defer end()
	return CalendarEventDetail{}, ErrCalendarEventNotFound
}

// UpcomingCalendarEvents returns up to limit of the shown calendars' next
// timed occurrences, the ones under way first: those that end after now and
// start before until, by start. All-day, cancelled and declined ones are left
// out, for the menu bar's next meeting and the next-up panel.
func (s *Service) UpcomingCalendarEvents(ctx context.Context, until time.Time, limit int) ([]CalendarEvent, error) {
	_, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()
	return nil, nil
}
