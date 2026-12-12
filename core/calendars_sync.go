package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/backend/conn"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/caldav"
	"github.com/zalando/go-keyring"
)

// calendarState is the calendar sync's (ADR 0059).
type calendarState struct {
	writeMu     sync.Mutex                // serializes calendar writes against sync commits
	syncing     sync.Map                  // source id -> *sync.Mutex: one sync of a source at a time
	tokMu       sync.Mutex                // guards tokens, refresh and backoff
	tokens      map[int64]auth.Grant      // OAuth access tokens by source
	refresh     map[int64]chan struct{}   // per-source OAuth refresh semaphores
	backoff     map[int64]calendarBackoff // failing sources the background sync leaves alone a while
	timerMu     sync.Mutex                // guards timerStop and timerActive
	timerStop   func() bool
	timerActive bool
	wake        chan struct{} // wakes the background loop
}

type calendarBackoff struct {
	fails int
	until time.Time
}

const (
	// calendarSourceTimeout bounds one source's background sync.
	calendarSourceTimeout = 5 * time.Minute
	// maxCalendarBackoff is the longest a failing source waits between tries.
	maxCalendarBackoff = 4 * time.Hour
	// maxOccurrences bounds one event's occurrences in the window.
	maxOccurrences = 1500
	// calendarBatch is how many statements a sync commits at once.
	calendarBatch = 400
)

func (s *Service) calendarKeyringUser(id int64) string {
	return s.installID + "/calendar:" + strconv.FormatInt(id, 10)
}

func (s *Service) calendarOAuthClientUser(id int64) string {
	return s.calendarKeyringUser(id) + "/oauth-client"
}

func (s *Service) caldavClient() *caldav.Client {
	return caldav.NewClient(conn.HTTPTransport())
}

// calendarWindow is the span cached for a sync at now: about two months back
// and twelve ahead, from 00:00 UTC of a day, so it moves on once a day.
func calendarWindow(now time.Time) caldav.Window {
	d := dateOf(now.UTC())
	return caldav.Window{From: d.AddDate(0, -2, -1), To: d.AddDate(1, 0, 1)}
}

func (s *Service) cacheCalendarToken(id int64, g auth.Grant) {
	keychainValues.Add(g.AccessToken)
	s.secrets.Add(g.AccessToken)
	if !g.Expiry.IsZero() {
		if ttl := time.Until(g.Expiry); ttl > 0 {
			g.Expiry = s.clk().Now().Add(ttl)
		}
	}
	s.cal.tokMu.Lock()
	if s.cal.tokens == nil {
		s.cal.tokens = map[int64]auth.Grant{}
	}
	s.cal.tokens[id] = g
	s.cal.tokMu.Unlock()
}

func (s *Service) calendarRefreshLock(id int64) chan struct{} {
	s.cal.tokMu.Lock()
	defer s.cal.tokMu.Unlock()
	if s.cal.refresh == nil {
		s.cal.refresh = map[int64]chan struct{}{}
	}
	ch := s.cal.refresh[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.cal.refresh[id] = ch
	}
	return ch
}

func (s *Service) setCalendarSourceStatus(ctx context.Context, id int64, status, detail string) {
	_, _ = s.db.Execute(context.WithoutCancel(ctx), "UPDATE calendar_sources SET status = ?, status_detail = ? WHERE id = ?", status, detail, id)
}

func (s *Service) readCalendarSecret(ctx context.Context, id int64, user string) (string, error) {
	v, err := keychainGet(user)
	switch {
	case errors.Is(err, keyring.ErrNotFound):
		s.setCalendarSourceStatus(ctx, id, CalendarStatusReauth, "credentials_missing")
		return "", fmt.Errorf("%w: %w", backend.ErrAuthFailed, err)
	case err != nil:
		s.setCalendarSourceStatus(ctx, id, CalendarStatusError, "keychain_unavailable")
		return "", err
	}
	s.secrets.Add(v)
	return v, nil
}

// calendarCredentials signs source rec in: its password (a linked one's
// account's, until the server refused it and the user gave one of its own),
// or a Google access token, refreshed when it expires or rejectedToken is it.
func (s *Service) calendarCredentials(ctx context.Context, rec calendarSourceRecord, rejectedToken string) (caldav.Credentials, error) {
	if rec.AuthType != "oauth" {
		user := s.calendarKeyringUser(rec.ID)
		if rec.Account != 0 {
			if _, err := keychainGet(user); errors.Is(err, keyring.ErrNotFound) {
				user = s.keyringUser(rec.Account)
			}
		}
		pw, err := s.readCalendarSecret(ctx, rec.ID, user)
		if err != nil {
			return caldav.Credentials{}, err
		}
		return caldav.Credentials{Username: rec.Username, Password: pw}, nil
	}
	fresh := func() (string, bool) {
		s.cal.tokMu.Lock()
		g := s.cal.tokens[rec.ID]
		s.cal.tokMu.Unlock()
		return g.AccessToken, g.AccessToken != "" && g.AccessToken != rejectedToken && s.clk().Now().Add(time.Minute).Before(g.Expiry)
	}
	if tok, ok := fresh(); ok {
		return caldav.Credentials{BearerToken: tok}, nil
	}
	sem := s.calendarRefreshLock(rec.ID)
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return caldav.Credentials{}, ctx.Err()
	}
	if tok, ok := fresh(); ok {
		return caldav.Credentials{BearerToken: tok}, nil
	}
	rt, err := s.readCalendarSecret(ctx, rec.ID, s.calendarKeyringUser(rec.ID))
	if err != nil {
		return caldav.Credentials{}, err
	}
	cfg, err := oauthConfig(ProviderGoogleCalDAV)
	if err != nil {
		return caldav.Credentials{}, err
	}
	if rec.OAuthClientID != "" {
		secret, err := s.readCalendarSecret(ctx, rec.ID, s.calendarOAuthClientUser(rec.ID))
		if err != nil {
			return caldav.Credentials{}, err
		}
		cfg.ClientID, cfg.ClientSecret = rec.OAuthClientID, secret
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	g, err := auth.Refresh(rctx, cfg, oauthHTTP(), rt)
	cancel()
	switch {
	case errors.Is(err, auth.ErrInvalidGrant):
		s.setCalendarSourceStatus(ctx, rec.ID, CalendarStatusReauth, "token_revoked")
		return caldav.Credentials{}, fmt.Errorf("%w: %w", backend.ErrAuthFailed, err)
	case errors.Is(err, auth.ErrInvalidClient):
		s.setCalendarSourceStatus(ctx, rec.ID, CalendarStatusReauth, "client_rejected")
		return caldav.Credentials{}, fmt.Errorf("%w: %w", backend.ErrAuthFailed, err)
	case err != nil:
		s.setCalendarSourceStatus(ctx, rec.ID, CalendarStatusError, "network_error")
		return caldav.Credentials{}, err
	}
	if g.RefreshToken != "" {
		s.secrets.Add(g.RefreshToken)
		if err := keychainSet(s.calendarKeyringUser(rec.ID), g.RefreshToken); err != nil {
			s.setCalendarSourceStatus(ctx, rec.ID, CalendarStatusError, "keychain_unavailable")
			return caldav.Credentials{}, err
		}
	}
	s.cacheCalendarToken(rec.ID, g)
	return caldav.Credentials{BearerToken: g.AccessToken}, nil
}

// calendarErrDetail is the status detail of a failed sync.
func calendarErrDetail(err error) string {
	var ne net.Error
	if errors.As(err, &ne) {
		return "network_error"
	}
	return "sync_failed"
}

// syncOneCalendarSource checks source id's calendars and fetches the ones
// that changed, recording its status.
func (s *Service) syncOneCalendarSource(ctx context.Context, id int64) error {
	mu, _ := s.cal.syncing.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	rec, err := s.calendarSourceRecord(ctx, id)
	if err != nil {
		return err
	}
	home, err := caldav.NormalizeURL(rec.URL)
	if err != nil {
		s.setCalendarSourceStatus(ctx, id, CalendarStatusError, "invalid_url")
		return mapCalDAVErr(err)
	}
	creds, err := s.calendarCredentials(ctx, rec, "")
	if err != nil {
		return err
	}
	err = s.syncCalendarSource(ctx, rec, home, creds)
	if errors.Is(err, caldav.ErrAuthFailed) && rec.AuthType == "oauth" && creds.BearerToken != "" {
		if creds, err = s.calendarCredentials(ctx, rec, creds.BearerToken); err != nil {
			return err
		}
		err = s.syncCalendarSource(ctx, rec, home, creds)
	}
	switch {
	case errors.Is(err, errCalendarSourceGone):
		return ErrCalendarSourceNotFound
	case errors.Is(err, caldav.ErrAuthFailed):
		s.setCalendarSourceStatus(ctx, id, CalendarStatusReauth, "auth_rejected")
		return backend.ErrAuthFailed
	case err != nil:
		if ctx.Err() == nil {
			s.setCalendarSourceStatus(ctx, id, CalendarStatusError, calendarErrDetail(err))
		}
		return mapCalDAVErr(err)
	}
	_, _ = s.db.Execute(ctx, "UPDATE calendar_sources SET status = 'ok', status_detail = '', last_synced_at = ? WHERE id = ?", s.clk().Now().Unix(), id)
	return nil
}

var errCalendarSourceGone = errors.New("calendar source removed during its sync")

// localCalendar is a calendar's row as a sync reads it.
type localCalendar struct {
	id                int64
	href, ctag, token string
	windowFrom        int64
	errKey            string
	name, color       string
	position          int
	readOnly, primary bool
	mine              bool
}

func (s *Service) syncCalendarSource(ctx context.Context, rec calendarSourceRecord, home *url.URL, creds caldav.Credentials) error {
	client := s.caldavClient()
	remote, err := client.ListCalendars(ctx, home, creds)
	// A listing cut short, or one with no calendar at all (a server's bad
	// moment more likely than a user without any), removes none.
	partial := errors.Is(err, caldav.ErrTruncated) || len(remote) == 0
	if err != nil && !errors.Is(err, caldav.ErrTruncated) {
		return err
	}
	google := rec.Preset == PresetGoogle || caldav.IsGoogle(home)
	arranged := arrangeCalendars(google, rec.Username, remote)

	s.cal.writeMu.Lock()
	local, err := s.localCalendars(ctx, rec.ID)
	if err != nil {
		s.cal.writeMu.Unlock()
		return err
	}
	if chk, err := s.db.Query(ctx, "SELECT 1 FROM calendar_sources WHERE id = ?", rec.ID); err != nil || len(chk.Values) == 0 {
		s.cal.writeMu.Unlock()
		if err == nil {
			err = errCalendarSourceGone
		}
		return err
	}
	byHref := map[string]localCalendar{}
	for _, l := range local {
		byHref[l.href] = l
	}
	var stmts []sqlite.Statement
	seen := map[string]bool{}
	for _, r := range arranged {
		seen[r.Href] = true
		cur, ok := byHref[r.Href]
		if !ok {
			stmts = append(stmts, insertCalendarStmt(rec.ID, r))
			continue
		}
		if cur.name != r.Name || cur.color != r.Color || cur.position != r.position || cur.readOnly != r.readOnly || cur.primary != r.primary || cur.mine != r.mine {
			stmts = append(stmts, sqlite.Statement{
				SQL:  "UPDATE calendars SET name = ?, color = ?, position = ?, read_only = ?, is_primary = ?, mine = ? WHERE id = ?",
				Args: []any{r.Name, r.Color, r.position, b2i(r.readOnly), b2i(r.primary), b2i(r.mine), cur.id},
			})
		}
	}
	if !partial {
		for href, cur := range byHref {
			if !seen[href] {
				stmts = append(stmts, sqlite.Statement{SQL: "DELETE FROM calendars WHERE id = ?", Args: []any{cur.id}})
			}
		}
	}
	if len(stmts) > 0 {
		if _, err := s.db.Transaction(ctx, stmts); err != nil {
			s.cal.writeMu.Unlock()
			return err
		}
	}
	local, err = s.localCalendars(ctx, rec.ID)
	s.cal.writeMu.Unlock()
	if err != nil {
		return err
	}

	acctEmail := ""
	if rec.Account != 0 {
		if acc, err := s.account(ctx, rec.Account); err == nil {
			acctEmail = acc.Email
		}
	}
	f := calendarFetch{s: s, client: client, home: home, creds: creds, self: selfAddresses(acctEmail, rec.Username),
		window: calendarWindow(s.clk().Now())}
	remoteBy := map[string]caldav.Calendar{}
	for _, r := range remote {
		remoteBy[r.Href] = r
	}
	var errs []error
	for _, l := range local {
		r, ok := remoteBy[l.href]
		if !ok {
			continue // not listed this time (a partial listing): kept as it was
		}
		err := f.calendar(ctx, l, r)
		switch {
		case err == nil:
			continue
		case errors.Is(err, caldav.ErrAuthFailed), ctx.Err() != nil:
			return err
		}
		key := calendarErrDetail(err)
		if errors.Is(err, caldav.ErrForbidden) {
			key = "forbidden"
		} else {
			errs = append(errs, fmt.Errorf("calendar %d: %w", l.id, err))
		}
		_, _ = s.db.Execute(context.WithoutCancel(ctx), "UPDATE calendars SET error = ? WHERE id = ?", key, l.id)
	}
	return errors.Join(errs...)
}

func (s *Service) localCalendars(ctx context.Context, source int64) ([]localCalendar, error) {
	rows, err := s.db.Query(ctx, `SELECT id, href, ctag, sync_token, window_from, error, name, color, position, read_only, is_primary, mine
		FROM calendars WHERE source_id = ? ORDER BY position, id`, source)
	if err != nil {
		return nil, err
	}
	out := make([]localCalendar, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = localCalendar{
			id: store.Int(r[0]), href: store.Str(r[1]), ctag: store.Str(r[2]), token: store.Str(r[3]),
			windowFrom: store.Int(r[4]), errKey: store.Str(r[5]), name: store.Str(r[6]), color: store.Str(r[7]),
			position: int(store.Int(r[8])), readOnly: store.Int(r[9]) != 0, primary: store.Int(r[10]) != 0, mine: store.Int(r[11]) != 0,
		}
	}
	return out, nil
}

// calendarFetch fetches one source's changed calendars.
type calendarFetch struct {
	s      *Service
	client *caldav.Client
	home   *url.URL
	creds  caldav.Credentials
	self   map[string]bool
	window caldav.Window
	stmts  []sqlite.Statement
	gen    int64
}

// unchanged: the server's ctag and sync token (those it gives) are the ones
// the last fetch stored, for the same window, and that fetch did not fail.
func unchanged(l localCalendar, r caldav.Calendar, w caldav.Window) bool {
	if l.windowFrom != w.From.Unix() || l.errKey != "" || (r.CTag == "" && r.SyncToken == "") {
		return false
	}
	return (r.CTag == "" || r.CTag == l.ctag) && (r.SyncToken == "" || r.SyncToken == l.token)
}

// calendar brings calendar l up to date with the server's r: nothing when
// unchanged, what changed since its sync token, else every event in the window.
func (f *calendarFetch) calendar(ctx context.Context, l localCalendar, r caldav.Calendar) error {
	now := f.s.clk().Now().Unix()
	if unchanged(l, r, f.window) {
		_, err := f.s.db.Execute(ctx, "UPDATE calendars SET last_synced_at = ? WHERE id = ?", now, l.id)
		return err
	}
	f.gen = time.Now().UnixNano()
	token := r.SyncToken
	full := true
	if l.token != "" && r.SyncToken != "" && l.windowFrom == f.window.From.Unix() && l.errKey == "" {
		dl, err := f.client.SyncCollection(ctx, f.home, l.href, l.token, f.creds)
		switch {
		case err == nil:
			full, token = false, dl.Token
			if err := f.delta(ctx, l, dl); err != nil {
				return err
			}
		case errors.Is(err, caldav.ErrAuthFailed), ctx.Err() != nil:
			return err
		default: // an unknown token, or no sync-collection: the window in full
			slog.Debug("calendar sync-collection failed; fetching in full", "calendar", l.id, "err", f.s.Redact(err.Error()))
		}
	}
	if full {
		if _, err := f.client.QueryEvents(ctx, f.home, l.href, f.window.From, f.window.To, false, f.creds, func(res caldav.Resource) error {
			return f.object(ctx, l.id, res)
		}); err != nil {
			return err
		}
		f.add(sqlite.Statement{SQL: "DELETE FROM calendar_objects WHERE calendar_id = ? AND gen != ?", Args: []any{l.id, f.gen}})
	}
	f.add(sqlite.Statement{
		SQL:  "UPDATE calendars SET ctag = ?, sync_token = ?, window_from = ?, last_synced_at = ?, error = '' WHERE id = ?",
		Args: []any{r.CTag, token, f.window.From.Unix(), now, l.id},
	})
	return f.flush(ctx, l.id)
}

// delta applies what changed since the calendar's sync token.
func (f *calendarFetch) delta(ctx context.Context, l localCalendar, dl caldav.Delta) error {
	for _, h := range dl.Deleted {
		f.add(sqlite.Statement{SQL: "DELETE FROM calendar_objects WHERE calendar_id = ? AND href = ?", Args: []any{l.id, h}})
	}
	got := map[string]bool{}
	err := f.client.Multiget(ctx, f.home, l.href, dl.Changed, f.creds, func(res caldav.Resource) error {
		got[res.Href] = true
		return f.object(ctx, l.id, res)
	})
	if err != nil {
		return err
	}
	for _, h := range dl.Changed {
		if !got[h] { // gone again since
			f.add(sqlite.Statement{SQL: "DELETE FROM calendar_objects WHERE calendar_id = ? AND href = ?", Args: []any{l.id, h}})
		}
	}
	return nil
}

func (f *calendarFetch) add(st sqlite.Statement) { f.stmts = append(f.stmts, st) }

// object stores one calendar object resource and its occurrences in the
// window (none: it goes), keeping the ids of the occurrences it had.
func (f *calendarFetch) object(ctx context.Context, cal int64, res caldav.Resource) error {
	obj, err := caldav.ParseObject(res.Data, time.Local)
	var occ []caldav.Occurrence
	if err == nil {
		occ = obj.Expand(f.window, maxOccurrences)
	} else {
		slog.Debug("calendar object unreadable", "calendar", cal, "err", err)
	}
	if len(occ) == 0 {
		f.add(sqlite.Statement{SQL: "DELETE FROM calendar_objects WHERE calendar_id = ? AND href = ?", Args: []any{cal, res.Href}})
		return f.maybeFlush(ctx, cal)
	}
	f.add(sqlite.Statement{
		SQL: `INSERT INTO calendar_objects (calendar_id, href, etag, data, gen) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(calendar_id, href) DO UPDATE SET etag = excluded.etag, data = excluded.data, gen = excluded.gen`,
		Args: []any{cal, res.Href, res.ETag, res.Data, f.gen},
	})
	const objectID = "(SELECT id FROM calendar_objects WHERE calendar_id = ? AND href = ?)"
	read := map[*caldav.Component]caldav.Event{}
	for _, o := range occ {
		ev, ok := read[o.Event]
		if !ok {
			ev = caldav.ReadEvent(o.Event)
			read[o.Event] = ev
		}
		status := ev.Status
		if status != EventTentative && status != EventCancelled {
			status = EventConfirmed
		}
		f.add(sqlite.Statement{
			SQL: `INSERT INTO calendar_events (calendar_id, object_id, rkey, uid, start, end, all_day, tz, summary, location, color,
				status, self_status, busy, recurring, conference_kind, conference_url, gen)
				VALUES (?, ` + objectID + `, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(object_id, uid, rkey) DO UPDATE SET start = excluded.start, end = excluded.end, all_day = excluded.all_day,
				tz = excluded.tz, summary = excluded.summary, location = excluded.location, color = excluded.color, status = excluded.status,
				self_status = excluded.self_status, busy = excluded.busy, recurring = excluded.recurring,
				conference_kind = excluded.conference_kind, conference_url = excluded.conference_url, gen = excluded.gen`,
			Args: []any{cal, cal, res.Href, o.Key.Unix(), o.UID, o.Start.Unix(), o.End.Unix(), b2i(o.AllDay), o.TZ,
				ev.Summary, ev.Location, ev.Color, status, calendarSelfStatus(ev, f.self), b2i(!ev.Transparent), b2i(o.Recurring),
				ev.ConferenceKind, ev.ConferenceURL, f.gen},
		})
	}
	f.add(sqlite.Statement{SQL: "DELETE FROM calendar_events WHERE object_id = " + objectID + " AND gen != ?", Args: []any{cal, res.Href, f.gen}})
	return f.maybeFlush(ctx, cal)
}

func (f *calendarFetch) maybeFlush(ctx context.Context, cal int64) error {
	if len(f.stmts) < calendarBatch {
		return nil
	}
	return f.flush(ctx, cal)
}

// flush commits the statements gathered, unless the calendar went meanwhile.
func (f *calendarFetch) flush(ctx context.Context, cal int64) error {
	if len(f.stmts) == 0 {
		return nil
	}
	stmts := f.stmts
	f.stmts = nil
	f.s.cal.writeMu.Lock()
	defer f.s.cal.writeMu.Unlock()
	chk, err := f.s.db.Query(ctx, "SELECT 1 FROM calendars WHERE id = ?", cal)
	if err != nil {
		return err
	}
	if len(chk.Values) == 0 {
		return errCalendarSourceGone
	}
	_, err = f.s.db.Transaction(ctx, stmts)
	return err
}

func (s *Service) wakeCalendars() {
	select {
	case s.cal.wake <- struct{}{}:
	default:
	}
}

func (s *Service) armCalendarTimer(d time.Duration) {
	s.cal.timerMu.Lock()
	defer s.cal.timerMu.Unlock()
	if s.cal.timerStop != nil {
		s.cal.timerStop()
	}
	s.cal.timerActive = true
	s.cal.timerStop = s.clk().AfterFunc(d, s.wakeCalendars)
}

func (s *Service) stopCalendarTimer() {
	s.cal.timerMu.Lock()
	defer s.cal.timerMu.Unlock()
	s.cal.timerActive = false
	if s.cal.timerStop != nil {
		s.cal.timerStop()
		s.cal.timerStop = nil
	}
}

func (s *Service) rearmCalendarTimer() {
	s.cal.timerMu.Lock()
	defer s.cal.timerMu.Unlock()
	if s.cal.timerStop != nil {
		s.cal.timerStop()
		s.cal.timerStop = nil
	}
	if s.cal.timerActive {
		s.cal.timerStop = s.clk().AfterFunc(CalendarSyncInterval, s.wakeCalendars)
	}
}

func (s *Service) clearCalendarBackoff(id int64) {
	s.cal.tokMu.Lock()
	delete(s.cal.backoff, id)
	s.cal.tokMu.Unlock()
}

// backOff records a failed background sync of source id: the next waits one
// interval more each time, up to maxCalendarBackoff.
func (s *Service) backOff(id int64) {
	s.cal.tokMu.Lock()
	defer s.cal.tokMu.Unlock()
	if s.cal.backoff == nil {
		s.cal.backoff = map[int64]calendarBackoff{}
	}
	b := s.cal.backoff[id]
	b.fails++
	wait := min(CalendarSyncInterval<<min(b.fails-1, 5), maxCalendarBackoff)
	b.until = s.clk().Now().Add(wait - time.Minute) // the round that comes due
	s.cal.backoff[id] = b
}

func (s *Service) backingOff(id int64) bool {
	s.cal.tokMu.Lock()
	defer s.cal.tokMu.Unlock()
	b, ok := s.cal.backoff[id]
	return ok && s.clk().Now().Before(b.until)
}

// startCalendarSync primes the redaction of stored calendar secrets and, with
// AutoSync, starts the loop that checks every source each CalendarSyncInterval.
func (s *Service) startCalendarSync() {
	if rows, err := s.db.Query(context.Background(), "SELECT id FROM calendar_sources"); err == nil {
		for _, r := range rows.Values {
			id := store.Int(r[0])
			_, _ = keychainGet(s.calendarKeyringUser(id))
			_, _ = keychainGet(s.calendarOAuthClientUser(id))
		}
	}
	if !s.opts.AutoSync {
		return
	}
	ctx, end, err := s.begin(context.Background(), 0)
	if err != nil {
		return
	}
	s.armCalendarTimer(CalendarSyncInterval)
	go func() {
		defer end()
		defer s.stopCalendarTimer()
		for {
			s.syncDueCalendars(ctx)
			s.armCalendarTimer(CalendarSyncInterval)
			select {
			case <-ctx.Done():
				return
			case <-s.cal.wake:
			}
		}
	}()
}

// syncDueCalendars is one round of the background sync: every source not
// waiting for a sign-in nor backing off, each within calendarSourceTimeout.
func (s *Service) syncDueCalendars(ctx context.Context) {
	rows, err := s.db.Query(ctx, "SELECT cs.id FROM calendar_sources cs WHERE cs.status != '"+CalendarStatusReauth+"' ORDER BY "+csPriority)
	if err != nil || len(rows.Values) == 0 {
		return
	}
	for _, r := range rows.Values {
		id := store.Int(r[0])
		if ctx.Err() != nil {
			return
		}
		if s.backingOff(id) {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, calendarSourceTimeout)
		err := s.syncOneCalendarSource(sctx, id)
		cancel()
		switch {
		case err == nil:
			s.clearCalendarBackoff(id)
		case ctx.Err() == nil && !errors.Is(err, ErrCalendarSourceNotFound):
			s.backOff(id)
			slog.Warn("calendar background sync failed", "id", id, "err", s.Redact(err.Error()))
		}
	}
	if ctx.Err() == nil {
		s.notifyCalendarsChanged()
	}
}
