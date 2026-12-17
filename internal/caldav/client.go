// Package caldav reads calendars from CalDAV servers (RFC 4791) for
// Godwit's read-only calendars (ADR 0059): discovery, the calendars of a
// home set, and their events in a time range. It never writes: no PUT,
// DELETE, PROPPATCH or MKCALENDAR.
package caldav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

var (
	ErrInvalidURL      = errors.New("invalid CalDAV server URL")
	ErrScheme          = errors.New("CalDAV server URL must use https")
	ErrUntrustedOrigin = errors.New("CalDAV discovery target outside server domain")
	ErrAuthFailed      = errors.New("CalDAV authentication failed")
	ErrNoCalendars     = errors.New("no CalDAV calendars found")
	// ErrForbidden: the server refused one calendar (403) while the sign-in
	// itself is fine, e.g. a calendar shared with fewer rights.
	ErrForbidden = errors.New("CalDAV calendar access refused")
	// ErrSyncToken: the server no longer knows the sync token; sync the
	// calendar's time range in full.
	ErrSyncToken = errors.New("CalDAV sync token no longer valid")
	// ErrTruncated: the server cut the calendar list short (507); what it
	// listed is not all there is.
	ErrTruncated = errors.New("CalDAV listing truncated")
)

const (
	maxPropfindBytes = 8 << 20  // a home set's listing
	maxReportBytes   = 64 << 20 // one calendar's events in the window, streamed
	requestTimeout   = 60 * time.Second
	maxDelegations   = 20
)

// Credentials sign in with a password (Basic) or an OAuth access token (Bearer).
type Credentials struct {
	Username, Password string
	BearerToken        string
}

// Calendar is a calendar collection as the server lists it.
type Calendar struct {
	Href      string // the path, escaped, as the server names it
	Name      string
	Color     string // #RRGGBB, "" when the server has none
	Order     int    // Apple's calendar-order, 0 when absent
	CTag      string // calendarserver.org getctag
	SyncToken string
	// ReadOnly: the server lists the user's privileges and write is not among them.
	ReadOnly bool
	// Delegated: found in another user's home the user is a proxy for, not in their own.
	Delegated bool
	// Shared: shared with the user by its owner (calendarserver.org's
	// shared resource type, as iCloud marks one); a calendar the user shares
	// out is not.
	Shared bool
}

// Client is a CalDAV client over an http.RoundTripper.
type Client struct {
	hc *http.Client
}

// NewClient makes a client; it follows redirects itself (credentials stay on
// the origin they were meant for), each request bounded by requestTimeout.
func NewClient(transport http.RoundTripper) *Client {
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Client{hc: &http.Client{
		Transport:     transport,
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// NormalizeURL parses and checks a user's or preset's CalDAV URL: a bare host
// is https://; http:// only on loopback.
func NormalizeURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, ErrInvalidURL
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrInvalidURL
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, ErrScheme
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

func defaultPortHost(u *url.URL) string {
	h, p, err := net.SplitHostPort(u.Host)
	if err != nil {
		h = u.Hostname()
		if u.Scheme == "https" {
			return net.JoinHostPort(strings.ToLower(h), "443")
		}
		return net.JoinHostPort(strings.ToLower(h), "80")
	}
	return net.JoinHostPort(strings.ToLower(h), p)
}

func canonicalHost(u *url.URL) string { return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) }

// IsGoogle reports whether u is Google's CalDAV.
func IsGoogle(u *url.URL) bool {
	h := canonicalHost(u)
	return h == "apidata.googleusercontent.com" || h == "www.google.com" || h == "calendar.google.com"
}

func isGoogleStart(h string) bool {
	return h == "google.com" || strings.HasSuffix(h, ".google.com") || h == "googleapis.com" ||
		strings.HasSuffix(h, ".googleapis.com") || h == "apidata.googleusercontent.com"
}

// trustedHost: discovery from start may go to target (same host, same
// registrable domain, loopback to loopback, Google's hosts among themselves).
func trustedHost(start, target *url.URL) bool {
	sh, th := canonicalHost(start), canonicalHost(target)
	switch {
	case sh == "" || th == "":
		return false
	case sh == th:
		return true
	case isLoopbackHost(sh) && isLoopbackHost(th):
		return true
	case net.ParseIP(sh) != nil || net.ParseIP(th) != nil:
		return false
	case isGoogleStart(sh) && isGoogleStart(th):
		return true
	}
	se, err1 := publicsuffix.EffectiveTLDPlusOne(sh)
	te, err2 := publicsuffix.EffectiveTLDPlusOne(th)
	return err1 == nil && err2 == nil && strings.EqualFold(se, te)
}

func fatal(err error) bool {
	return errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrScheme) || errors.Is(err, ErrUntrustedOrigin) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// resolve resolves ref against base, refusing a downgrade to http and a host
// discovery from trust may not reach (trust nil: base's origin only).
func resolve(base *url.URL, ref string, trust *url.URL) (*url.URL, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, ErrInvalidURL
	}
	r, err := url.Parse(ref)
	if err != nil || r.User != nil {
		return nil, ErrInvalidURL
	}
	next := base.ResolveReference(r)
	next.Scheme = strings.ToLower(next.Scheme)
	if next.Scheme != "https" && !(next.Scheme == "http" && isLoopbackHost(next.Hostname())) {
		return nil, ErrScheme
	}
	if trust != nil {
		if !trustedHost(trust, next) {
			return nil, fmt.Errorf("%w: %s", ErrUntrustedOrigin, next.Hostname())
		}
	} else if defaultPortHost(base) != defaultPortHost(next) {
		return nil, fmt.Errorf("caldav: cross-origin reference %q refused", ref)
	}
	return next, nil
}

// canonHref is href as a path on home's origin, "" when it is elsewhere.
func canonHref(home *url.URL, raw string) string {
	u, err := resolve(home, raw, nil)
	if err != nil {
		return ""
	}
	if p := u.EscapedPath(); p != "" {
		return p
	}
	return "/"
}

func samePath(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

// Methods Godwit sends: it only reads.
const (
	methodPropfind = "PROPFIND"
	methodReport   = "REPORT"
)

// do sends a read request, following up to 10 redirects; credentials go only
// to the origin target is on (or one trust allows, once it asks for them).
// handle reads the final response's body when its status is not 401.
func (c *Client) do(ctx context.Context, method string, target *url.URL, depth, body string, creds Credentials, trust *url.URL, handle func(status int, final *url.URL, body io.Reader) error) error {
	if method != methodPropfind && method != methodReport {
		return fmt.Errorf("caldav: %s is not a read", method)
	}
	if trust != nil && !trustedHost(trust, target) {
		return fmt.Errorf("%w: %s", ErrUntrustedOrigin, target.Hostname())
	}
	cur := *target
	origin := defaultPortHost(target)
	for hop := 0; ; hop++ {
		send := defaultPortHost(&cur) == origin
		resp, err := c.send(ctx, method, &cur, depth, body, creds, send)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized && !send && trust != nil && trustedHost(trust, &cur) {
			resp.Body.Close()
			origin = defaultPortHost(&cur)
			if resp, err = c.send(ctx, method, &cur, depth, body, creds, true); err != nil {
				return err
			}
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			if hop >= 10 {
				return errors.New("caldav: too many redirects")
			}
			next, err := resolve(&cur, loc, trust)
			if err != nil {
				return err
			}
			cur = *next
			continue
		case http.StatusUnauthorized:
			resp.Body.Close()
			return ErrAuthFailed
		}
		defer resp.Body.Close()
		final := cur
		return handle(resp.StatusCode, &final, resp.Body)
	}
}

func (c *Client) send(ctx context.Context, method string, cur *url.URL, depth, body string, creds Credentials, withCreds bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, cur.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	if depth != "" {
		req.Header.Set("Depth", depth)
	}
	if withCreds {
		if creds.BearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+creds.BearerToken)
		} else if creds.Username != "" || creds.Password != "" {
			req.SetBasicAuth(creds.Username, creds.Password)
		}
	}
	return c.hc.Do(req)
}

// xmlResponse is one <response> of a multistatus.
type xmlResponse struct {
	Href      string        `xml:"href"`
	Status    string        `xml:"status"`
	PropStats []xmlPropStat `xml:"propstat"`
}

type xmlPropStat struct {
	Prop   xmlProp `xml:"prop"`
	Status string  `xml:"status"`
}

type xmlHref struct {
	Hrefs []string `xml:"href"`
}

type xmlProp struct {
	ResourceType  names   `xml:"resourcetype"`
	DisplayName   string  `xml:"displayname"`
	Color         string  `xml:"calendar-color"`
	Order         string  `xml:"calendar-order"`
	CTag          string  `xml:"getctag"`
	SyncToken     string  `xml:"sync-token"`
	ETag          string  `xml:"getetag"`
	CalendarData  string  `xml:"calendar-data"`
	Privileges    names   `xml:"current-user-privilege-set"`
	Components    comps   `xml:"supported-calendar-component-set"`
	Principal     xmlHref `xml:"current-user-principal"`
	HomeSet       xmlHref `xml:"calendar-home-set"`
	ProxyReadFor  xmlHref `xml:"calendar-proxy-read-for"`
	ProxyWriteFor xmlHref `xml:"calendar-proxy-write-for"`
}

// names is the set of local names of the elements inside one.
type names struct {
	Present bool
	Names   map[string]bool
}

func (n *names) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	n.Present, n.Names = true, map[string]bool{}
	for depth := 1; depth > 0; {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			n.Names[strings.ToLower(t.Name.Local)] = true
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

// comps is a supported-calendar-component-set's component names.
type comps struct {
	Present bool
	Names   []string
}

func (c *comps) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	c.Present = true
	for depth := 1; depth > 0; {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if strings.EqualFold(t.Name.Local, "comp") {
				for _, a := range t.Attr {
					if a.Name.Local == "name" {
						c.Names = append(c.Names, strings.ToUpper(a.Value))
					}
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

func statusCode(line string) int {
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

func ok(code int) bool { return code == 0 || code >= 200 && code < 300 }

// props merges a response's successful propstats.
func props(r xmlResponse) (xmlProp, bool) {
	if len(r.PropStats) == 0 {
		return xmlProp{}, ok(statusCode(r.Status))
	}
	var m xmlProp
	found := false
	for _, ps := range r.PropStats {
		if !ok(statusCode(ps.Status)) {
			continue
		}
		found = true
		p := ps.Prop
		if p.ResourceType.Present {
			m.ResourceType = p.ResourceType
		}
		if p.Privileges.Present {
			m.Privileges = p.Privileges
		}
		if p.Components.Present {
			m.Components = p.Components
		}
		m.DisplayName = cmpOr(m.DisplayName, p.DisplayName)
		m.Color = cmpOr(m.Color, p.Color)
		m.Order = cmpOr(m.Order, p.Order)
		m.CTag = cmpOr(m.CTag, p.CTag)
		m.SyncToken = cmpOr(m.SyncToken, p.SyncToken)
		m.ETag = cmpOr(m.ETag, p.ETag)
		m.CalendarData = cmpOr(m.CalendarData, p.CalendarData)
		m.Principal.Hrefs = append(m.Principal.Hrefs, p.Principal.Hrefs...)
		m.HomeSet.Hrefs = append(m.HomeSet.Hrefs, p.HomeSet.Hrefs...)
		m.ProxyReadFor.Hrefs = append(m.ProxyReadFor.Hrefs, p.ProxyReadFor.Hrefs...)
		m.ProxyWriteFor.Hrefs = append(m.ProxyWriteFor.Hrefs, p.ProxyWriteFor.Hrefs...)
	}
	return m, found
}

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// multistatus streams a 207 body's responses to fn, one at a time.
func multistatus(body io.Reader, limit int64, fn func(xmlResponse) error) error {
	lr := &io.LimitedReader{R: body, N: limit + 1}
	d := xml.NewDecoder(lr)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if lr.N <= 0 {
				return errors.New("caldav: response exceeded size limit")
			}
			return err
		}
		se, isStart := tok.(xml.StartElement)
		if !isStart || !strings.EqualFold(se.Name.Local, "response") {
			continue
		}
		var r xmlResponse
		if err := d.DecodeElement(&r, &se); err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
}

// propfind sends a PROPFIND and streams its responses; a status other than
// 207 is an error (403: ErrAuthFailed when auth, else ErrForbidden).
func (c *Client) propfind(ctx context.Context, target *url.URL, depth, body string, creds Credentials, trust *url.URL, forbiddenIsAuth bool, fn func(final *url.URL, r xmlResponse) error) error {
	return c.do(ctx, methodPropfind, target, depth, body, creds, trust, func(status int, final *url.URL, b io.Reader) error {
		switch {
		case status == http.StatusForbidden && forbiddenIsAuth:
			return ErrAuthFailed
		case status == http.StatusForbidden:
			return ErrForbidden
		case status != http.StatusMultiStatus:
			return fmt.Errorf("caldav: PROPFIND %s: HTTP %d", final.Path, status)
		}
		return multistatus(b, maxPropfindBytes, func(r xmlResponse) error { return fn(final, r) })
	})
}

const discoverBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
  <d:prop><d:resourcetype/><d:current-user-principal/><c:calendar-home-set/></d:prop>
</d:propfind>`

const principalBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:cs="http://calendarserver.org/ns/">
  <d:prop><c:calendar-home-set/><cs:calendar-proxy-read-for/><cs:calendar-proxy-write-for/></d:prop>
</d:propfind>`

const homeSetBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
  <d:prop><c:calendar-home-set/></d:prop>
</d:propfind>`

const calendarsBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:cs="http://calendarserver.org/ns/" xmlns:a="http://apple.com/ns/ical/">
  <d:prop>
    <d:resourcetype/><d:displayname/><d:current-user-principal/><d:current-user-privilege-set/><d:sync-token/>
    <cs:getctag/><a:calendar-color/><a:calendar-order/><c:supported-calendar-component-set/>
  </d:prop>
</d:propfind>`

func withPath(u *url.URL, p string) *url.URL {
	cp := *u
	cp.Path, cp.RawPath = p, ""
	return &cp
}

// Discover finds the calendar home from start (RFC 6764's
// /.well-known/caldav, the current-user-principal, its calendar-home-set;
// start may also be the home or a calendar) and lists its calendars.
// googleUser is the address a Google sign-in is for: Google's principal is
// /caldav/v2/<address>/user, tried when the server names none.
func (c *Client) Discover(ctx context.Context, start *url.URL, creds Credentials, googleUser string) (home string, cals []Calendar, err error) {
	var cands []*url.URL
	switch start.Path {
	case "", "/":
		cands = []*url.URL{withPath(start, "/.well-known/caldav"), start}
	case "/.well-known/caldav":
		cands = []*url.URL{start}
	default:
		cands = []*url.URL{start, withPath(start, "/.well-known/caldav")}
	}
	if IsGoogle(start) && googleUser != "" {
		cands = append([]*url.URL{withPath(start, "/caldav/v2/"+url.PathEscape(googleUser)+"/user")}, cands...)
	}
	var lastErr error
	emptyHome := false
	for _, cand := range cands {
		h, err := c.findHome(ctx, cand, creds, start)
		if fatal(err) {
			return "", nil, err
		}
		if err != nil {
			lastErr = err
			continue
		}
		cs, err := c.ListCalendars(ctx, h, creds)
		if fatal(err) {
			return "", nil, err
		}
		if err != nil {
			lastErr = err
			continue
		}
		if len(cs) == 0 {
			emptyHome = true
			continue
		}
		return h.String(), cs, nil
	}
	// Google with no home listing: the primary calendar, named by the address.
	if IsGoogle(start) && googleUser != "" {
		cal := withPath(start, "/caldav/v2/"+url.PathEscape(googleUser)+"/events/")
		cs, err := c.ListCalendars(ctx, cal, creds)
		if fatal(err) {
			return "", nil, err
		}
		if err == nil && len(cs) > 0 {
			return cal.String(), cs, nil
		}
	}
	if emptyHome || lastErr == nil {
		return "", nil, ErrNoCalendars
	}
	return "", nil, lastErr
}

// findHome resolves a candidate to the calendar home: its calendar-home-set,
// its principal's, or itself when it is a calendar or holds calendars.
func (c *Client) findHome(ctx context.Context, cand *url.URL, creds Credentials, trust *url.URL) (*url.URL, error) {
	var principal, homeRef string
	var final *url.URL
	isCal := false
	err := c.propfind(ctx, cand, "0", discoverBody, creds, trust, true, func(f *url.URL, r xmlResponse) error {
		final = f
		p, good := props(r)
		if !good {
			return nil
		}
		if len(p.HomeSet.Hrefs) > 0 && homeRef == "" {
			homeRef = p.HomeSet.Hrefs[0]
		}
		if len(p.Principal.Hrefs) > 0 && principal == "" {
			principal = p.Principal.Hrefs[0]
		}
		if p.ResourceType.Names["calendar"] {
			isCal = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if final == nil {
		final = cand
	}
	switch {
	case homeRef != "":
		return resolve(final, homeRef, trust)
	case isCal:
		return final, nil
	case principal != "":
		pu, err := resolve(final, principal, trust)
		if err != nil {
			return nil, err
		}
		var pfinal *url.URL
		err = c.propfind(ctx, pu, "0", homeSetBody, creds, trust, true, func(f *url.URL, r xmlResponse) error {
			pfinal = f
			if p, good := props(r); good && len(p.HomeSet.Hrefs) > 0 && homeRef == "" {
				homeRef = p.HomeSet.Hrefs[0]
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if homeRef == "" {
			return nil, errors.New("caldav: the principal names no calendar-home-set")
		}
		return resolve(pfinal, homeRef, trust)
	}
	return final, nil
}

// ListCalendars lists the event calendars in home (home itself when it is
// one), then those of the users the signed-in one is a calendar proxy for.
// Task lists, inboxes and subscriptions are left out.
func (c *Client) ListCalendars(ctx context.Context, home *url.URL, creds Credentials) ([]Calendar, error) {
	// Depth 0 first: a home that is itself a calendar (Google's primary, when
	// its home cannot be listed) would list every event at Depth 1.
	self, principal, err := c.listIn(ctx, home, home, creds, false, "0")
	if err != nil {
		return nil, err
	}
	if len(self) == 1 && samePath(self[0].Href, home.EscapedPath()) {
		return self, nil
	}
	cals, p, err := c.listIn(ctx, home, home, creds, false, "1")
	if err != nil && !(errors.Is(err, ErrTruncated) && len(cals) > 0) {
		return nil, err
	}
	truncated := err
	principal = cmpOr(principal, p)
	if principal == "" {
		return cals, truncated
	}
	// Delegations: best effort, one PROPFIND on the principal, then each home.
	pu, err := resolve(home, principal, home)
	if err != nil {
		return cals, truncated
	}
	var others []string
	_ = c.propfind(ctx, pu, "0", principalBody, creds, home, false, func(_ *url.URL, r xmlResponse) error {
		if p, good := props(r); good {
			others = append(others, p.ProxyWriteFor.Hrefs...)
			others = append(others, p.ProxyReadFor.Hrefs...)
		}
		return nil
	})
	seen := map[string]bool{}
	for _, c := range cals {
		seen[c.Href] = true
	}
	for i, o := range others {
		if i >= maxDelegations || ctx.Err() != nil {
			break
		}
		ou, err := resolve(pu, o, home)
		if err != nil || samePath(ou.Path, pu.Path) {
			continue
		}
		oh, err := c.findHome(ctx, ou, creds, home)
		if err != nil || defaultPortHost(oh) != defaultPortHost(home) {
			continue
		}
		more, _, err := c.listIn(ctx, home, oh, creds, true, "1")
		if err != nil && !errors.Is(err, ErrTruncated) {
			continue
		}
		for _, m := range more {
			if !seen[m.Href] {
				seen[m.Href] = true
				cals = append(cals, m)
			}
		}
	}
	return cals, truncated
}

// listIn lists the calendars dir holds (depth "1") or dir itself when it is
// one (depth "0"). A response the server cut short (507) makes it
// ErrTruncated, with what it did list.
func (c *Client) listIn(ctx context.Context, home, dir *url.URL, creds Credentials, delegated bool, depth string) (cals []Calendar, principal string, err error) {
	seen := map[string]bool{}
	truncated := false
	err = c.propfind(ctx, dir, depth, calendarsBody, creds, nil, !delegated, func(_ *url.URL, r xmlResponse) error {
		if statusCode(r.Status) == http.StatusInsufficientStorage {
			truncated = true
			return nil
		}
		h := canonHref(home, r.Href)
		if h == "" || seen[h] {
			return nil
		}
		p, good := props(r)
		if !good {
			return nil
		}
		if principal == "" && len(p.Principal.Hrefs) > 0 {
			principal = p.Principal.Hrefs[0]
		}
		rt := p.ResourceType.Names
		if !rt["calendar"] || rt["schedule-inbox"] || rt["schedule-outbox"] || rt["subscribed"] {
			return nil
		}
		if p.Components.Present && len(p.Components.Names) > 0 && !slices.Contains(p.Components.Names, "VEVENT") {
			return nil // a task list
		}
		seen[h] = true
		cal := Calendar{
			Href:      h,
			Name:      strings.TrimSpace(p.DisplayName),
			Color:     hexColor(p.Color),
			CTag:      strings.TrimSpace(p.CTag),
			SyncToken: strings.TrimSpace(p.SyncToken),
			Delegated: delegated,
			Shared:    rt["shared"],
		}
		cal.Order, _ = strconv.Atoi(strings.TrimSpace(p.Order))
		if p.Privileges.Present {
			pr := p.Privileges.Names
			cal.ReadOnly = !(pr["write"] || pr["write-content"] || pr["all"] || pr["bind"])
		}
		if cal.Name == "" {
			cal.Name = defaultName(h)
		}
		cals = append(cals, cal)
		return nil
	})
	if err == nil && truncated {
		err = ErrTruncated
	}
	return cals, principal, err
}

// defaultName names a calendar without a displayname by its path: Google's
// /caldav/v2/<id>/events/ by its id.
func defaultName(href string) string {
	parts := strings.Split(strings.Trim(href, "/"), "/")
	if len(parts) >= 2 && parts[len(parts)-1] == "events" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return "Calendar"
	}
	b := parts[len(parts)-1]
	if d, err := url.PathUnescape(b); err == nil && d != "" {
		return d
	}
	return b
}

// GoogleCalendarID is the Google calendar ID of a /caldav/v2/<id>/events/
// href, "" for another path.
func GoogleCalendarID(href string) string {
	parts := strings.Split(strings.Trim(href, "/"), "/")
	if len(parts) == 4 && parts[0] == "caldav" && parts[1] == "v2" && parts[3] == "events" {
		if id, err := url.PathUnescape(parts[2]); err == nil {
			return id
		}
	}
	return ""
}

// Resource is one calendar object resource in a REPORT's answer.
type Resource struct {
	Href, ETag, Data string
}

func timeRange(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// QueryEvents streams the VEVENT objects of calendar href meeting [from,
// to) to fn, asking the server to expand recurring ones into the window's
// instances when expand is set. A server that refuses expand (400, 403,
// 501 on the REPORT) is asked again without it; one that ignores it sends
// masters, which ParseObject and Expand handle the same.
func (c *Client) QueryEvents(ctx context.Context, home *url.URL, href string, from, to time.Time, expand bool, creds Credentials, fn func(Resource) error) (expanded bool, err error) {
	cu, err := resolve(home, href, nil)
	if err != nil {
		return false, err
	}
	build := func(expand bool) string {
		var b bytes.Buffer
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data>`)
		if expand {
			fmt.Fprintf(&b, `<c:expand start="%s" end="%s"/>`, timeRange(from), timeRange(to))
		}
		fmt.Fprintf(&b, `</c:calendar-data></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="%s" end="%s"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`, timeRange(from), timeRange(to))
		return b.String()
	}
	sent := 0
	try := func(expand bool) (int, error) {
		status := 0
		err := c.do(ctx, methodReport, cu, "1", build(expand), creds, nil, func(st int, final *url.URL, b io.Reader) error {
			status = st
			switch {
			case st == http.StatusMultiStatus:
			case st == http.StatusForbidden:
				return ErrForbidden
			default:
				return fmt.Errorf("caldav: calendar-query %s: HTTP %d", final.Path, st)
			}
			return multistatus(b, maxReportBytes, func(r xmlResponse) error {
				h := canonHref(home, r.Href)
				if h == "" || samePath(h, cu.EscapedPath()) {
					return nil
				}
				p, good := props(r)
				if !good || strings.TrimSpace(p.CalendarData) == "" {
					return nil
				}
				sent++
				return fn(Resource{Href: h, ETag: strings.TrimSpace(p.ETag), Data: p.CalendarData})
			})
		})
		return status, err
	}
	if expand {
		st, err := try(true)
		if err == nil || sent > 0 || !(st == http.StatusBadRequest || st == http.StatusForbidden || st == http.StatusNotImplemented || st == http.StatusUnprocessableEntity) {
			return err == nil, err
		}
	}
	_, err = try(false)
	return false, err
}

// Multiget streams hrefs' objects of calendar href, unexpanded: a recurring
// event's master and overrides, for its rule.
func (c *Client) Multiget(ctx context.Context, home *url.URL, href string, hrefs []string, creds Credentials, fn func(Resource) error) error {
	if len(hrefs) == 0 {
		return nil
	}
	cu, err := resolve(home, href, nil)
	if err != nil {
		return err
	}
	for start := 0; start < len(hrefs); start += 100 {
		batch := hrefs[start:min(start+100, len(hrefs))]
		var b bytes.Buffer
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><c:calendar-multiget xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data/></d:prop>`)
		for _, h := range batch {
			b.WriteString("<d:href>")
			_ = xml.EscapeText(&b, []byte(h))
			b.WriteString("</d:href>")
		}
		b.WriteString("</c:calendar-multiget>")
		err := c.do(ctx, methodReport, cu, "1", b.String(), creds, nil, func(st int, final *url.URL, body io.Reader) error {
			if st != http.StatusMultiStatus {
				return fmt.Errorf("caldav: calendar-multiget %s: HTTP %d", final.Path, st)
			}
			return multistatus(body, maxReportBytes, func(r xmlResponse) error {
				p, good := props(r)
				h := canonHref(home, r.Href)
				if !good || h == "" || strings.TrimSpace(p.CalendarData) == "" {
					return nil
				}
				return fn(Resource{Href: h, ETag: strings.TrimSpace(p.ETag), Data: p.CalendarData})
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Delta is what changed in a calendar since a sync token.
type Delta struct {
	Changed []string // hrefs of resources added or changed
	Deleted []string // hrefs of resources removed
	Token   string   // the token to ask with next
}

const maxSyncRounds = 50

// SyncCollection asks calendar href what changed since token (RFC 6578). A
// server that cuts its answer short (507 on the calendar itself, as Google
// does) is asked again from the token it gave, until it is done.
// ErrSyncToken: the token is no longer known.
func (c *Client) SyncCollection(ctx context.Context, home *url.URL, href, token string, creds Credentials) (Delta, error) {
	cu, err := resolve(home, href, nil)
	if err != nil {
		return Delta{}, err
	}
	changed, deleted := map[string]bool{}, map[string]bool{}
	for round := 0; ; round++ {
		if round >= maxSyncRounds {
			return Delta{}, errors.New("caldav: sync-collection did not finish")
		}
		var b bytes.Buffer
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>`)
		_ = xml.EscapeText(&b, []byte(token))
		b.WriteString(`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`)
		next, truncated := "", false
		err := c.do(ctx, methodReport, cu, "", b.String(), creds, nil, func(st int, final *url.URL, body io.Reader) error {
			switch st {
			case http.StatusMultiStatus:
			case http.StatusForbidden, http.StatusConflict, http.StatusGone, http.StatusPreconditionFailed:
				return ErrSyncToken
			default:
				return fmt.Errorf("caldav: sync-collection %s: HTTP %d", final.Path, st)
			}
			lr := &io.LimitedReader{R: body, N: maxPropfindBytes + 1}
			d := xml.NewDecoder(lr)
			for {
				tok, err := d.Token()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					if lr.N <= 0 {
						return errors.New("caldav: response exceeded size limit")
					}
					return err
				}
				se, ok := tok.(xml.StartElement)
				if !ok {
					continue
				}
				switch strings.ToLower(se.Name.Local) {
				case "sync-token":
					var s string
					if err := d.DecodeElement(&s, &se); err != nil {
						return err
					}
					next = strings.TrimSpace(s)
				case "response":
					var r xmlResponse
					if err := d.DecodeElement(&r, &se); err != nil {
						return err
					}
					h := canonHref(home, r.Href)
					if h == "" {
						continue
					}
					code := statusCode(r.Status)
					if samePath(h, cu.EscapedPath()) {
						if code == http.StatusInsufficientStorage {
							truncated = true
						}
						continue
					}
					if code == http.StatusNotFound {
						deleted[h], changed[h] = true, false
						continue
					}
					if _, good := props(r); good || ok2xx(code) {
						changed[h], deleted[h] = true, false
					}
				}
			}
		})
		if err != nil {
			return Delta{}, err
		}
		if next == "" {
			return Delta{}, errors.New("caldav: sync-collection gave no token")
		}
		if !truncated || next == token {
			token = next
			break
		}
		token = next
	}
	var dl Delta
	for h, yes := range changed {
		if yes {
			dl.Changed = append(dl.Changed, h)
		}
	}
	for h, yes := range deleted {
		if yes {
			dl.Deleted = append(dl.Deleted, h)
		}
	}
	slices.Sort(dl.Changed)
	slices.Sort(dl.Deleted)
	dl.Token = token
	return dl, nil
}

func ok2xx(code int) bool { return code >= 200 && code < 300 }
