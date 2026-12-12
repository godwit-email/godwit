package theme

import (
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	p "github.com/godwit-email/godwit/internal/palette"
)

// CalendarColors are the colors a calendar without one of its own takes,
// by its ID: Google Calendar's eleven, by their names there.
var CalendarColors = [...]struct{ Name, Hex string }{
	{"tomato", "#d50000"}, {"flamingo", "#e67c73"}, {"tangerine", "#f4511e"}, {"banana", "#f6bf26"},
	{"sage", "#33b679"}, {"basil", "#0b8043"}, {"peacock", "#039be5"}, {"blueberry", "#3f51b5"},
	{"lavender", "#7986cb"}, {"grape", "#8e24aa"}, {"graphite", "#616161"},
}

// CalendarColor is an event's or a calendar's fill: hex (#RRGGBB, the
// server's), else CalendarColors' pick by id, the same for an id each time.
func CalendarColor(hex string, id int64) style.Color {
	if hex = strings.TrimSpace(hex); hex != "" {
		if c, err := style.ParseHex(hex); err == nil {
			return c
		}
	}
	n := int64(len(CalendarColors))
	return style.Hex(CalendarColors[((id%n)+n)%n].Hex)
}

// EventInk is the text on an event's fill: white on a dark one, near black
// on a light one (banana's yellow), whichever WCAG's contrast puts further
// from it, in either appearance.
func (t Tokens) EventInk(fill style.Color) style.Color {
	dark := p.Neutral950.Color()
	if contrast(fill, dark) > contrast(fill, style.RGB(255, 255, 255)) {
		return dark
	}
	return t.OnSolid
}

// contrast is WCAG's contrast ratio of a and b, as opaque sRGB.
func contrast(a, b style.Color) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func luminance(c style.Color) float64 {
	ch := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}
