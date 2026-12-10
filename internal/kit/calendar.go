package kit

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/internal/icons"
	"github.com/godwit-email/godwit/internal/theme"
)

// EventLook is how a calendar event shows: in its calendar's color, filled
// once the user said yes (or as no one asked), edged in it while the answer
// is maybe or not given yet (Hollow), struck through and faded once they
// said no (Declined).
type EventLook struct {
	Color            s.Color
	Hollow, Declined bool
}

// filled reports whether the event's box is filled with its color.
func (l EventLook) filled() bool { return !l.Hollow && !l.Declined }

// Ink is the color of an event's text in its EventChip: by contrast on its
// fill, else the foreground (muted, declined).
func (l EventLook) Ink() s.Color {
	t := theme.Of()
	switch {
	case l.Declined:
		return t.Muted
	case l.Hollow:
		return t.Foreground
	}
	return t.EventInk(l.Color)
}

// EventChip is an event to click as a box of its color: a bar of a month's
// row or of a week's all-day row, a block of a day's grid. Its corners are
// EventRadius round, its text in Ink and struck through when declined; give
// it a Label and its Children.
func EventChip(l EventLook) ui.Element {
	t := theme.Of()
	b := ui.ButtonBase().Group().Style(s.Radius(theme.EventRadius), s.Justify(s.Start), s.Align(s.Start), s.Overflow(s.Clip), s.TextColor(l.Ink()), s.Strikethrough(l.Declined), colors(theme.MotionFast))
	if l.filled() {
		return b.Style(s.Background(l.Color), s.Hover(Shadow(theme.ShadowMd)))
	}
	b.Style(s.Background(t.Background), s.BorderWidth(theme.Stroke), s.BorderColor(l.Color), s.Hover(s.Background(tint(t, 1))))
	if l.Declined {
		b.Style(s.BorderColor(l.Color.Alpha(0.5)))
	}
	return b
}

// EventLine is an event to click as a line of text: a month's timed event
// after its EventDot, an agenda's row. It has no fill until hovered; give
// it a Label and its Children.
func EventLine(l EventLook) ui.Element {
	t := theme.Of()
	b := ui.ButtonBase().Group().Style(s.Radius(theme.EventRadius), s.Justify(s.Start), s.Align(s.Center), s.Overflow(s.Clip), s.Strikethrough(l.Declined), colors(theme.MotionFast),
		s.Hover(s.Background(tint(t, 1))))
	if l.Declined {
		b.Style(s.TextColor(t.Muted))
	}
	return b
}

// EventDot is an event's or a calendar's color as a dot size across:
// filled, or a ring of it while the answer is maybe or not given yet.
func EventDot(l EventLook, size float32) ui.Element {
	d := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true), s.Radius(theme.Of().Radius.Full))
	if l.filled() {
		return d.Style(s.Background(l.Color))
	}
	return d.Style(s.BorderWidth(max(size*theme.EventRing, theme.Stroke)), s.BorderColor(l.Color))
}

// DayButton is a day's number to click, size across: in the accent's
// circle for today, muted for a day of another month; hovered, tinted.
// Give it a Label.
func DayButton(text string, today, outside bool, size float32) ui.Element {
	t := theme.Of()
	b := ui.ButtonBase().Style(s.MinWidth(size), s.Height(size), s.Padding(0, size*theme.EventRing), s.NoShrink(true), s.Radius(t.Radius.Full), s.Align(s.Center), s.Justify(s.Center), colors(theme.MotionFast))
	switch {
	case today:
		b.Style(s.Background(t.Primary), s.TextColor(t.PrimaryText), s.FontWeight(500))
	case outside:
		b.Style(s.TextColor(t.Muted), s.Hover(s.Background(tint(t, 1))))
	default:
		b.Style(s.Hover(s.Background(tint(t, 1))))
	}
	return b.Children(func() { ui.Text(text).Style(s.SingleLine(true)).PassThrough(true) })
}

// GuestMark is a guest's answer, as their avatar's mark shows it.
type GuestMark uint8

const (
	GuestNone  GuestMark = iota // not answered: no mark
	GuestYes                    // a check on the success color
	GuestNo                     // a cross on the danger color
	GuestMaybe                  // a question mark on the muted gray
)

// GuestAvatar is a guest's avatar, size across, with their answer's mark
// at its bottom right.
func GuestAvatar(name string, image ui.ImageSource, size float32, mark GuestMark) ui.Element {
	t := theme.Of()
	return ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true)).Children(func() {
		AvatarImageSized(name, image, size).Style(s.Radius(t.Radius.Full))
		if mark == GuestNone {
			return
		}
		fill, glyph := t.Success, "check"
		switch mark {
		case GuestNo:
			fill, glyph = t.Danger, "x"
		case GuestMaybe:
			fill, glyph = t.Idle, ""
		}
		badge := theme.IconSm
		b := ui.Box().Style(s.Position(s.Absolute), s.Right(-2), s.Bottom(-2), s.Width(badge), s.Height(badge), s.Radius(t.Radius.Full), s.Background(fill),
			s.BorderWidth(theme.GuestMarkRing), s.BorderColor(t.Background), s.Align(s.Center), s.Justify(s.Center))
		b.Children(func() {
			if glyph == "" {
				ui.Text("?").Style(s.FontSize(theme.GuestMarkGlyph), s.FontWeight(700), s.TextColor(t.OnSolid)).PassThrough(true)
				return
			}
			ui.Icon(icons.Get(glyph)).Style(s.Width(theme.GuestMarkGlyph), s.Height(theme.GuestMarkGlyph), s.TextColor(t.OnSolid)).PassThrough(true)
		})
	})
}
