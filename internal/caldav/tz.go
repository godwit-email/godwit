package caldav

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A date or date-time value is read as a wall clock (a time.Time in UTC that
// stands for the digits written) and the zone it is in; a zone turns a wall
// clock into an instant. Recurrence runs on wall clocks, so a 09:00 meeting
// stays at 09:00 across a daylight-saving change.

// Kind of a date or date-time value.
type Kind int

const (
	KindDate     Kind = iota // VALUE=DATE: a day, no time
	KindUTC                  // ends in Z
	KindZoned                // TZID
	KindFloating             // neither: the reader's local time
)

// Value is a parsed DATE or DATE-TIME.
type Value struct {
	Wall time.Time // the digits, in UTC
	Kind Kind
	TZID string // KindZoned's
}

// IsDate reports whether v is a day.
func (v Value) IsDate() bool { return v.Kind == KindDate }

// parseValue reads one DATE or DATE-TIME (TZID applies to all but UTC).
func parseValue(s, tzid string, date bool) (Value, error) {
	s = strings.TrimSpace(s)
	if len(s) == 8 || date {
		if len(s) < 8 {
			return Value{}, fmt.Errorf("caldav: bad date %q", s)
		}
		t, err := time.Parse("20060102", s[:8])
		if err != nil {
			return Value{}, err
		}
		return Value{Wall: t, Kind: KindDate}, nil
	}
	utc := strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "z")
	s = strings.TrimRight(s, "Zz")
	t, err := time.Parse("20060102T150405", s)
	if err != nil {
		if t, err = time.Parse("20060102T1504", s); err != nil {
			return Value{}, fmt.Errorf("caldav: bad date-time %q", s)
		}
	}
	switch {
	case utc:
		return Value{Wall: t, Kind: KindUTC}, nil
	case tzid != "":
		return Value{Wall: t, Kind: KindZoned, TZID: tzid}, nil
	}
	return Value{Wall: t, Kind: KindFloating}, nil
}

// propValues reads a DTSTART-like property's values (EXDATE and RDATE may list several).
func propValues(p *Prop) ([]Value, error) {
	if p == nil {
		return nil, nil
	}
	date := strings.EqualFold(p.Param("VALUE"), "DATE")
	period := strings.EqualFold(p.Param("VALUE"), "PERIOD")
	var out []Value
	for _, s := range splitValues(p.Value) {
		if period { // start/end or start/duration: the start
			s, _, _ = strings.Cut(s, "/")
		}
		v, err := parseValue(s, p.Param("TZID"), date)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// Zones turns wall clocks into instants for one document: IANA names by
// time.LoadLocation, Windows names by their IANA zone, other TZIDs by the
// document's VTIMEZONE, floating times in Local.
type Zones struct {
	Local *time.Location
	defs  map[string]*vtimezone
	locs  map[string]*time.Location
}

// NewZones reads the VTIMEZONEs of cal; local is the floating times' zone (nil: time.Local).
func NewZones(cal *Component, local *time.Location) *Zones {
	if local == nil {
		local = time.Local
	}
	z := &Zones{Local: local, defs: map[string]*vtimezone{}, locs: map[string]*time.Location{}}
	if cal != nil {
		for _, c := range cal.Children {
			if c.Name == "VTIMEZONE" {
				if id := strings.TrimSpace(c.Text("TZID")); id != "" {
					z.defs[id] = parseVTimezone(c)
				}
			}
		}
	}
	return z
}

// Location is the IANA zone tzid stands for, nil when it names none Go knows.
func (z *Zones) Location(tzid string) *time.Location {
	if l, ok := z.locs[tzid]; ok {
		return l
	}
	l := LoadZone(tzid)
	if l == nil {
		if def := z.defs[tzid]; def != nil && def.ianaHint != "" {
			l = LoadZone(def.ianaHint)
		}
	}
	z.locs[tzid] = l
	return l
}

// Instant is v as an instant. A date is 00:00 UTC of its day.
func (z *Zones) Instant(v Value) time.Time {
	switch v.Kind {
	case KindDate, KindUTC:
		return v.Wall
	case KindFloating:
		return wallIn(v.Wall, z.Local)
	}
	if l := z.Location(v.TZID); l != nil {
		return wallIn(v.Wall, l)
	}
	if def := z.defs[v.TZID]; def != nil {
		return v.Wall.Add(-time.Duration(def.offsetAt(v.Wall)) * time.Second)
	}
	return wallIn(v.Wall, z.Local) // an unknown zone: as floating
}

// ZoneName is the IANA name v was written in, "" for a date, UTC or floating.
func (z *Zones) ZoneName(v Value) string {
	if v.Kind != KindZoned {
		return ""
	}
	if l := z.Location(v.TZID); l != nil {
		return l.String()
	}
	return ""
}

// wallIn is wall clock w in zone l, as an instant in UTC.
func wallIn(w time.Time, l *time.Location) time.Time {
	return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), 0, l).UTC()
}

var zoneCache sync.Map // string -> *time.Location (nil stored as missing)

// LoadZone resolves a TZID: an IANA name, one with a vendor prefix
// ("/mozilla.org/20050126_1/Europe/Berlin", "/freeassociation.sourceforge.net/…"),
// or a Windows zone name ("Turkey Standard Time"). nil when none fits.
func LoadZone(tzid string) *time.Location {
	tzid = strings.Trim(strings.TrimSpace(tzid), "\"")
	if tzid == "" {
		return nil
	}
	if v, ok := zoneCache.Load(tzid); ok {
		l, _ := v.(*time.Location)
		return l
	}
	l := loadZone(tzid)
	zoneCache.Store(tzid, l)
	return l
}

func loadZone(tzid string) *time.Location {
	if strings.EqualFold(tzid, "UTC") || strings.EqualFold(tzid, "GMT") || strings.EqualFold(tzid, "Z") {
		return time.UTC
	}
	if iana, ok := windowsZones[tzid]; ok {
		tzid = iana
	}
	if l, err := time.LoadLocation(tzid); err == nil && tzid != "Local" {
		return l
	}
	// A vendor prefix: the last two or three segments are often the IANA name.
	parts := strings.Split(strings.Trim(tzid, "/"), "/")
	for n := min(3, len(parts)); n >= 2; n-- {
		if l, err := time.LoadLocation(strings.Join(parts[len(parts)-n:], "/")); err == nil {
			return l
		}
	}
	// "(UTC+03:00) Istanbul" style names from Outlook.
	if i := strings.Index(tzid, ") "); i > 0 && strings.HasPrefix(tzid, "(") {
		if l := loadZone(strings.TrimSpace(tzid[i+2:])); l != nil {
			return l
		}
	}
	return nil
}

// vtimezone is a VTIMEZONE whose TZID Go does not know: its observances, by
// the wall clock each begins at.
type vtimezone struct {
	ianaHint string // X-LIC-LOCATION, when it names an IANA zone
	obs      []observance
}

type observance struct {
	start      time.Time // wall clock (in the offset before it)
	rule       *Rule
	rdates     []time.Time
	offsetFrom int // seconds
	offsetTo   int
}

func parseVTimezone(c *Component) *vtimezone {
	v := &vtimezone{ianaHint: strings.TrimSpace(c.Text("X-LIC-LOCATION"))}
	for _, o := range c.Children {
		if o.Name != "STANDARD" && o.Name != "DAYLIGHT" {
			continue
		}
		var ob observance
		if p := o.Get("DTSTART"); p != nil {
			if val, err := parseValue(p.Value, "", false); err == nil {
				ob.start = val.Wall
			}
		}
		ob.offsetFrom, _ = parseOffset(o.Text("TZOFFSETFROM"))
		ob.offsetTo, _ = parseOffset(o.Text("TZOFFSETTO"))
		if p := o.Get("RRULE"); p != nil {
			if r, err := ParseRule(p.Value); err == nil {
				ob.rule = r
			}
		}
		for _, p := range o.All("RDATE") {
			vals, _ := propValues(&p)
			for _, val := range vals {
				ob.rdates = append(ob.rdates, val.Wall)
			}
		}
		v.obs = append(v.obs, ob)
	}
	return v
}

// offsetAt is the UTC offset in force at wall clock w: the observance whose
// latest onset at or before w is the latest.
func (v *vtimezone) offsetAt(w time.Time) int {
	var (
		best   time.Time
		offset int
		found  bool
	)
	for _, ob := range v.obs {
		onsets := slices.Clone(ob.rdates)
		if !ob.start.IsZero() {
			onsets = append(onsets, ob.start)
		}
		if ob.rule != nil && !ob.start.IsZero() && !ob.start.After(w) {
			// The rule's onsets up to w; yearly rules make this a few dozen.
			var last time.Time
			ob.rule.each(ob.start, w.AddDate(-1, 0, 0), w, func(t time.Time) bool {
				if t.After(w) {
					return false
				}
				last = t
				return true
			})
			if !last.IsZero() {
				onsets = append(onsets, last)
			}
		}
		for _, on := range onsets {
			if !on.After(w) && (!found || on.After(best)) {
				best, offset, found = on, ob.offsetTo, true
			}
		}
	}
	if !found && len(v.obs) > 0 { // before every onset: the first one's offset before it
		offset = v.obs[0].offsetFrom
	}
	return offset
}

// parseOffset reads ±HHMM[SS].
func parseOffset(s string) (int, error) {
	s = strings.TrimSpace(s)
	if len(s) < 5 {
		return 0, fmt.Errorf("caldav: bad offset %q", s)
	}
	sign := 1
	switch s[0] {
	case '-':
		sign = -1
	case '+':
	default:
		return 0, fmt.Errorf("caldav: bad offset %q", s)
	}
	h, err1 := strconv.Atoi(s[1:3])
	m, err2 := strconv.Atoi(s[3:5])
	sec := 0
	if len(s) >= 7 {
		sec, _ = strconv.Atoi(s[5:7])
	}
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("caldav: bad offset %q", s)
	}
	return sign * (h*3600 + m*60 + sec), nil
}

// windowsZones maps the Windows zone names Exchange and Outlook write as
// TZID to IANA zones (CLDR's windowsZones.xml, territory 001).
var windowsZones = map[string]string{
	"Dateline Standard Time":          "Etc/GMT+12",
	"UTC-11":                          "Etc/GMT+11",
	"Hawaiian Standard Time":          "Pacific/Honolulu",
	"Alaskan Standard Time":           "America/Anchorage",
	"Pacific Standard Time (Mexico)":  "America/Tijuana",
	"Pacific Standard Time":           "America/Los_Angeles",
	"US Mountain Standard Time":       "America/Phoenix",
	"Mountain Standard Time (Mexico)": "America/Mazatlan",
	"Mountain Standard Time":          "America/Denver",
	"Central America Standard Time":   "America/Guatemala",
	"Central Standard Time":           "America/Chicago",
	"Central Standard Time (Mexico)":  "America/Mexico_City",
	"Canada Central Standard Time":    "America/Regina",
	"SA Pacific Standard Time":        "America/Bogota",
	"Eastern Standard Time (Mexico)":  "America/Cancun",
	"Eastern Standard Time":           "America/New_York",
	"US Eastern Standard Time":        "America/Indianapolis",
	"Venezuela Standard Time":         "America/Caracas",
	"Atlantic Standard Time":          "America/Halifax",
	"SA Western Standard Time":        "America/La_Paz",
	"Pacific SA Standard Time":        "America/Santiago",
	"Newfoundland Standard Time":      "America/St_Johns",
	"E. South America Standard Time":  "America/Sao_Paulo",
	"SA Eastern Standard Time":        "America/Cayenne",
	"Argentina Standard Time":         "America/Buenos_Aires",
	"Greenland Standard Time":         "America/Godthab",
	"Montevideo Standard Time":        "America/Montevideo",
	"UTC-02":                          "Etc/GMT+2",
	"Azores Standard Time":            "Atlantic/Azores",
	"Cape Verde Standard Time":        "Atlantic/Cape_Verde",
	"UTC":                             "Etc/UTC",
	"GMT Standard Time":               "Europe/London",
	"Greenwich Standard Time":         "Atlantic/Reykjavik",
	"Morocco Standard Time":           "Africa/Casablanca",
	"W. Europe Standard Time":         "Europe/Berlin",
	"Central Europe Standard Time":    "Europe/Budapest",
	"Romance Standard Time":           "Europe/Paris",
	"Central European Standard Time":  "Europe/Warsaw",
	"W. Central Africa Standard Time": "Africa/Lagos",
	"Jordan Standard Time":            "Asia/Amman",
	"GTB Standard Time":               "Europe/Bucharest",
	"Middle East Standard Time":       "Asia/Beirut",
	"Egypt Standard Time":             "Africa/Cairo",
	"E. Europe Standard Time":         "Europe/Chisinau",
	"Syria Standard Time":             "Asia/Damascus",
	"South Africa Standard Time":      "Africa/Johannesburg",
	"FLE Standard Time":               "Europe/Kiev",
	"Israel Standard Time":            "Asia/Jerusalem",
	"Kaliningrad Standard Time":       "Europe/Kaliningrad",
	"Turkey Standard Time":            "Europe/Istanbul",
	"Arabic Standard Time":            "Asia/Baghdad",
	"Arab Standard Time":              "Asia/Riyadh",
	"Belarus Standard Time":           "Europe/Minsk",
	"Russian Standard Time":           "Europe/Moscow",
	"E. Africa Standard Time":         "Africa/Nairobi",
	"Iran Standard Time":              "Asia/Tehran",
	"Arabian Standard Time":           "Asia/Dubai",
	"Azerbaijan Standard Time":        "Asia/Baku",
	"Georgian Standard Time":          "Asia/Tbilisi",
	"Caucasus Standard Time":          "Asia/Yerevan",
	"Afghanistan Standard Time":       "Asia/Kabul",
	"West Asia Standard Time":         "Asia/Tashkent",
	"Ekaterinburg Standard Time":      "Asia/Yekaterinburg",
	"Pakistan Standard Time":          "Asia/Karachi",
	"India Standard Time":             "Asia/Calcutta",
	"Sri Lanka Standard Time":         "Asia/Colombo",
	"Nepal Standard Time":             "Asia/Katmandu",
	"Central Asia Standard Time":      "Asia/Almaty",
	"Bangladesh Standard Time":        "Asia/Dhaka",
	"Myanmar Standard Time":           "Asia/Rangoon",
	"SE Asia Standard Time":           "Asia/Bangkok",
	"N. Central Asia Standard Time":   "Asia/Novosibirsk",
	"China Standard Time":             "Asia/Shanghai",
	"North Asia Standard Time":        "Asia/Krasnoyarsk",
	"Singapore Standard Time":         "Asia/Singapore",
	"W. Australia Standard Time":      "Australia/Perth",
	"Taipei Standard Time":            "Asia/Taipei",
	"Ulaanbaatar Standard Time":       "Asia/Ulaanbaatar",
	"North Asia East Standard Time":   "Asia/Irkutsk",
	"Tokyo Standard Time":             "Asia/Tokyo",
	"Korea Standard Time":             "Asia/Seoul",
	"Yakutsk Standard Time":           "Asia/Yakutsk",
	"Cen. Australia Standard Time":    "Australia/Adelaide",
	"AUS Central Standard Time":       "Australia/Darwin",
	"E. Australia Standard Time":      "Australia/Brisbane",
	"AUS Eastern Standard Time":       "Australia/Sydney",
	"West Pacific Standard Time":      "Pacific/Port_Moresby",
	"Tasmania Standard Time":          "Australia/Hobart",
	"Vladivostok Standard Time":       "Asia/Vladivostok",
	"Central Pacific Standard Time":   "Pacific/Guadalcanal",
	"Magadan Standard Time":           "Asia/Magadan",
	"New Zealand Standard Time":       "Pacific/Auckland",
	"UTC+12":                          "Etc/GMT-12",
	"Fiji Standard Time":              "Pacific/Fiji",
	"Tonga Standard Time":             "Pacific/Tongatapu",
	"Samoa Standard Time":             "Pacific/Apia",
}
