package caldav

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// Event is what Godwit shows of a VEVENT.
type Event struct {
	UID, Summary, Location, Description, URL string
	// Status is lower case: confirmed, tentative, cancelled ("" when absent).
	Status string
	// Transparent: TRANSP:TRANSPARENT, the event does not block time.
	Transparent bool
	// Color is RFC 7986 COLOR as #RRGGBB when it is one ("" otherwise).
	Color string
	// Organizer is the ORGANIZER, Attendees the ATTENDEEs.
	Organizer *Attendee
	Attendees []Attendee
	// ConferenceKind (meet, zoom, teams, other) and ConferenceURL are the
	// video call; Phone, PhonePIN and PhoneMoreURL its dial-in.
	ConferenceKind, ConferenceURL string
	Phone, PhonePIN, PhoneMoreURL string
}

// Attendee is an ATTENDEE or ORGANIZER.
type Attendee struct {
	Name, Email string
	// Status, Role and Kind are lower case: PARTSTAT (accepted, declined,
	// tentative, needs-action, delegated), ROLE (required, optional, chair,
	// non-participant) and CUTYPE (individual, group, resource, room).
	Status, Role, Kind string
}

// ReadEvent reads e's properties.
func ReadEvent(e *Component) Event {
	ev := Event{
		UID:         strings.TrimSpace(e.Text("UID")),
		Summary:     strings.TrimSpace(e.Text("SUMMARY")),
		Location:    strings.TrimSpace(e.Text("LOCATION")),
		URL:         strings.TrimSpace(e.Text("URL")),
		Status:      strings.ToLower(strings.TrimSpace(e.Text("STATUS"))),
		Transparent: strings.EqualFold(strings.TrimSpace(e.Text("TRANSP")), "TRANSPARENT"),
		Color:       hexColor(e.Text("COLOR")),
	}
	if p := e.Get("ORGANIZER"); p != nil {
		a := readAttendee(*p)
		a.Status, a.Role = "", "chair"
		if p.Param("ROLE") != "" {
			a.Role = role(p.Param("ROLE"))
		}
		ev.Organizer = &a
	}
	for _, p := range e.All("ATTENDEE") {
		ev.Attendees = append(ev.Attendees, readAttendee(p))
	}
	desc := e.Text("DESCRIPTION")
	if alt := e.Get("X-ALT-DESC"); strings.TrimSpace(desc) == "" && alt != nil && strings.EqualFold(alt.Param("FMTTYPE"), "text/html") {
		desc = alt.Text()
	}
	desc = htmlToText(desc)
	desc, block := cutGoogleBlock(desc)
	ev.Description = strings.TrimSpace(desc)

	// The call: Google's own property, RFC 7986 CONFERENCE, then links in
	// the location, Google's block and the description.
	if u := strings.TrimSpace(e.Text("X-GOOGLE-CONFERENCE")); isWebURL(u) {
		ev.ConferenceURL = u
	}
	for _, p := range e.All("CONFERENCE") {
		u := strings.TrimSpace(p.Value)
		features := strings.ToUpper(strings.Join(p.Params["FEATURE"], ","))
		switch {
		case strings.HasPrefix(strings.ToLower(u), "tel:"):
			if ev.Phone == "" {
				ev.Phone, ev.PhonePIN = telNumber(u)
			}
		case isWebURL(u) && ev.ConferenceURL == "" && (features == "" || strings.Contains(features, "VIDEO") || strings.Contains(features, "AUDIO")):
			ev.ConferenceURL = u
		}
	}
	for _, text := range []string{ev.Location, block, ev.Description} {
		if ev.ConferenceURL == "" {
			ev.ConferenceURL = findMeetingURL(text)
		}
	}
	if ev.ConferenceURL != "" {
		ev.ConferenceKind = ConferenceKind(ev.ConferenceURL)
	}
	if block != "" {
		phone, pin, more := googleDialIn(block)
		if ev.Phone == "" {
			ev.Phone, ev.PhonePIN = phone, pin
		}
		ev.PhoneMoreURL = more
	}
	return ev
}

func readAttendee(p Prop) Attendee {
	a := Attendee{
		Name:   strings.TrimSpace(p.Param("CN")),
		Email:  mailto(p.Value),
		Status: strings.ToLower(strings.TrimSpace(p.Param("PARTSTAT"))),
		Role:   role(p.Param("ROLE")),
		Kind:   strings.ToLower(strings.TrimSpace(p.Param("CUTYPE"))),
	}
	if e := strings.TrimSpace(p.Param("EMAIL")); e != "" {
		a.Email = e
	}
	if a.Status == "" {
		a.Status = "needs-action"
	}
	if a.Name == a.Email {
		a.Name = ""
	}
	return a
}

func role(r string) string {
	switch strings.ToUpper(strings.TrimSpace(r)) {
	case "CHAIR":
		return "chair"
	case "OPT-PARTICIPANT":
		return "optional"
	case "NON-PARTICIPANT":
		return "non-participant"
	}
	return "required"
}

// mailto is the address of a mailto: URI ("" for another scheme).
func mailto(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 7 && strings.EqualFold(v[:7], "mailto:") {
		addr := v[7:]
		if u, err := url.PathUnescape(addr); err == nil {
			addr = u
		}
		return strings.TrimSpace(addr)
	}
	if strings.Contains(v, "@") && !strings.Contains(v, ":") {
		return v
	}
	return ""
}

// hexColor is a CSS hex color as #RRGGBB ("#RRGGBBAA" loses its alpha), "" otherwise.
func hexColor(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "#") {
		return ""
	}
	h := s[1:]
	for _, r := range h {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return ""
		}
	}
	switch len(h) {
	case 3:
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	case 6:
	case 8:
		h = h[:6]
	default:
		return ""
	}
	return "#" + strings.ToUpper(h)
}

// HexColor is a server's calendar-color as #RRGGBB, "" when it is none.
func HexColor(s string) string { return hexColor(s) }

func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// ConferenceKind classifies a call link by its host: meet, zoom, teams, other.
func ConferenceKind(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return "other"
	}
	h := strings.ToLower(u.Hostname())
	switch {
	case h == "meet.google.com":
		return "meet"
	case h == "zoom.us" || strings.HasSuffix(h, ".zoom.us") || h == "zoom.com" || strings.HasSuffix(h, ".zoom.com") || strings.HasSuffix(h, ".zoomgov.com"):
		return "zoom"
	case h == "teams.microsoft.com" || h == "teams.live.com" || strings.HasSuffix(h, ".teams.microsoft.com"):
		return "teams"
	}
	return "other"
}

var meetingURL = regexp.MustCompile(`https://(?:meet\.google\.com/[a-z]{3,4}-[a-z]{4}-[a-z]{3,4}|(?:[\w-]+\.)?zoom(?:gov)?\.(?:us|com)/(?:j|my|w|s)/[^\s<>"')\]]+|teams\.microsoft\.com/l/meetup-join/[^\s<>"')\]]+|teams\.live\.com/meet/[^\s<>"')\]]+)`)

// findMeetingURL is the first Meet, Zoom or Teams link in text.
func findMeetingURL(text string) string {
	return strings.TrimRight(meetingURL.FindString(text), ".,;")
}

// googleBlock is the section Google appends to an event's description with
// its call: between lines of "-::~:~::~" and "::-".
var googleBlock = regexp.MustCompile(`(?s)-::~[:~]*::-\s*\n(.*?)\n\s*-::~[:~]*::-`)

// cutGoogleBlock removes Google's call section from the description and returns it.
func cutGoogleBlock(desc string) (rest, block string) {
	m := googleBlock.FindStringSubmatchIndex(desc)
	if m == nil {
		return desc, ""
	}
	return desc[:m[0]] + desc[m[1]:], desc[m[2]:m[3]]
}

var (
	phoneNumber = regexp.MustCompile(`\+\d[\d ()\-.]{5,}\d`)
	phonePIN    = regexp.MustCompile(`(?i)PIN\W{0,3}([\d ]{3,}#?)`)
	moreNumbers = regexp.MustCompile(`https://(?:tel\.meet|meet\.google\.com/tel)/[^\s<>"]+`)
)

// googleDialIn reads the number, PIN and more-numbers page of Google's call
// section, whatever its language.
func googleDialIn(block string) (phone, pin, more string) {
	more = moreNumbers.FindString(block)
	for _, line := range strings.Split(block, "\n") {
		if strings.Contains(line, "https://") {
			continue
		}
		if n := phoneNumber.FindString(line); n != "" && phone == "" {
			phone = strings.TrimSpace(n)
			if m := phonePIN.FindStringSubmatch(line); m != nil {
				pin = strings.ReplaceAll(strings.TrimSpace(m[1]), " ", "")
			}
		}
	}
	return phone, pin, more
}

// telNumber reads tel:+1-234-567-8900,,123456789# as the number and its PIN.
func telNumber(u string) (number, pin string) {
	v := u[4:]
	if i := strings.IndexByte(v, ';'); i >= 0 {
		v = v[:i]
	}
	number, pin, _ = strings.Cut(v, ",")
	pin = strings.Trim(pin, ",")
	return strings.TrimSpace(number), strings.TrimSpace(pin)
}

// htmlToText turns a description written as HTML (Google's editor writes
// <br>, <b>, <a>) into plain text; plain text comes back as it is.
func htmlToText(s string) string {
	if !strings.Contains(s, "<") || !regexp.MustCompile(`(?i)<(br|p|div|a|b|i|u|ul|ol|li|span|strong|em)[\s/>]`).MatchString(s) {
		return s
	}
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	href := ""
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(b.String())
		case html.TextToken:
			b.Write(z.Text())
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			switch string(name) {
			case "br":
				b.WriteByte('\n')
			case "li":
				b.WriteString("\n• ")
			case "a":
				href = ""
				for hasAttr {
					var k, v []byte
					k, v, hasAttr = z.TagAttr()
					if string(k) == "href" {
						href = string(v)
					}
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "p", "div", "ul", "ol":
				b.WriteByte('\n')
			case "a":
				if href != "" && !strings.Contains(b.String()[max(0, b.Len()-len(href)-1):], href) {
					b.WriteString(" (" + href + ")")
				}
				href = ""
			}
		}
	}
}
