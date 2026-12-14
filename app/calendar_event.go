package app

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/calfmt"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/icons"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/live"
	"github.com/godwit-email/godwit/internal/theme"
)

// eventPopover opens ev's card by el, an event's element, on a click, on
// side of it (or the other, short of room); Escape or a press outside
// closes it. openEv (nil: none) opens it too while it names ev, and goes
// back to 0 once that card closes: the tray's event, shown on the calendar
// page. It stays set while the card shows because the chips are made again
// as the page's events land, and the new chip must open the card again.
func (a *App) eventPopover(el ui.Element, ev core.CalendarEvent, side ui.Side, openEv *ui.Signal[int64]) {
	open := ui.NewSignal(false)
	el.OnClick(func() { open.Set(true) })
	kit.PopoverAt(el, open, ui.Placement{Side: side, Align: s.Start, Offset: theme.PopupOffset}, func() {
		a.eventCard(ev, func() { open.Set(false) })
	})
	if openEv != nil {
		ui.Watch(openEv.Get, func(id, _ int64) {
			if id == ev.ID {
				open.Set(true)
			}
		})
		ui.Watch(open.Get, func(v, prev bool) {
			if prev && !v && openEv.Peek() == ev.ID {
				openEv.Set(0)
			}
		})
	}
}

// calDetail is an event's card's read: the event in full, its guests'
// avatars by address, or why it failed.
type calDetail struct {
	d    core.CalendarEventDetail
	imgs map[string]ui.ImageSource
	err  error
}

// eventCard is ev's card, read only, as Google Calendar's: its color and
// title, when, how it repeats, the call to join, where, the guests and
// their answers, the description, the calendar, and the user's answer.
// What only the full event has (GetCalendarEvent) comes as it is read.
func (a *App) eventCard(ev core.CalendarEvent, close func()) {
	c := ui.Current()
	st := a.cal
	t, th := theme.Of(), ui.Untrack(c.Theme)
	det := ui.NewSignal[*calDetail](nil)
	st.detail(ev.ID, func(d core.CalendarEventDetail, imgs map[string]ui.ImageSource, err error) {
		det.Set(&calDetail{d, imgs, err})
	})
	color := st.color(ev)
	cal, _ := st.calendar(ev.CalendarID)
	ui.ScrollView().Style(s.Width(theme.EventPopoverWidth), s.MaxHeight(theme.EventPopoverMax)).Label(eventTitle(ev)).Children(func() {
		ui.Column().Style(s.Gap(th.Space(3))).Children(func() {
			ui.Row().Style(s.Align(s.Start), s.Gap(th.Space(3))).Children(func() {
				ui.Row().Style(s.Width(theme.Icon), s.Height(t.Text.Xl*theme.LineUI), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
					kit.EventDot(kit.EventLook{Color: color}, theme.IconSm).Style(s.Radius(theme.EventRadius))
				})
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(th.Space(0.5))).Children(func() {
					kit.Text(eventTitle(ev), t.Text.Xl).Style(s.FontWeight(500), s.Strikethrough(ev.SelfStatus == core.AttendeeDeclined)).Selectable().Role(ui.RoleHeading)
					kit.Text(eventWhen(ev, a.clock.Now()), t.Text.Sm).Style(s.TextColor(t.Subdued)).Selectable()
					ui.DynamicOn(func() string {
						if d := det.Get(); d != nil && d.d.RRule != "" {
							return calfmt.Recurrence(d.d.RRule, d.d.Start.In(time.Local))
						}
						return ""
					}, func(rule string) {
						if rule != "" {
							kit.Text(rule, t.Text.Sm).Style(s.TextColor(t.Subdued))
						}
					})
				})
				kit.IconButton("x", i18n.T("common.close"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(close)
			})
			if ev.ConferenceURL != "" {
				a.joinRow(ev.ConferenceKind, ev.ConferenceURL)
			}
			ui.DynamicOn(det.Get, func(d *calDetail) {
				if d == nil {
					cardRow("map-pin", ev.Location != "", func() { a.locationText(ev.Location) })
					return
				}
				if d.err != nil {
					cardRow("map-pin", ev.Location != "", func() { a.locationText(ev.Location) })
					kit.Text(humanize(d.err), t.Text.Xs).Style(s.TextColor(t.Muted))
					return
				}
				cardRow("phone", d.d.Phone != "", func() {
					ui.Text(i18n.T("calendar.join_phone")).Style(s.FontWeight(500))
					line := d.d.Phone
					if d.d.PhonePIN != "" {
						line += " · " + i18n.Tf("calendar.pin", d.d.PhonePIN)
					}
					kit.Text(line, t.Text.Xs).Style(s.TextColor(t.Muted)).Selectable()
				})
				cardRow("map-pin", d.d.Location != "", func() { a.locationText(d.d.Location) })
				a.guests(d)
				cardRow("align-left", strings.TrimSpace(d.d.Description) != "", func() { a.description(d.d.Description) })
			})
			cardRow("calendar", cal.Name != "", func() {
				ui.Text(cal.Name).Style(s.SingleLine(true)).Selectable()
				if cal.Email != "" && cal.Email != cal.Name {
					kit.Text(cal.Email, t.Text.Xs).Style(s.TextColor(t.Muted), s.SingleLine(true))
				}
			})
			cardRow("user", ev.SelfStatus != "", func() {
				ui.Text(i18n.Tf("calendar.you", answerText(ev.SelfStatus)))
			})
		})
	})
}

// cardRow is a line of an event's card, when show: its icon in the column
// the title's color stands in, then what body makes.
func cardRow(icon string, show bool, body func()) {
	if !show {
		return
	}
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	ui.Row().Style(s.Align(s.Start), s.Gap(th.Space(3))).Children(func() {
		ui.Row().Style(s.Width(theme.Icon), s.Height(t.Text.Sm*theme.LineUI), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			ui.Icon(icons.Get(icon)).Style(s.Width(theme.Icon), s.Height(theme.Icon), s.TextColor(t.Muted)).Role(ui.RoleNone)
		})
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(th.Space(0.5))).Children(body)
	})
}

// joinRow is the event's call: the button joining it, then its link to
// copy. A known service's link opens at once, as the button names it;
// another goes through the link's confirmation, as a link in mail does.
func (a *App) joinRow(kind, link string) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	cardRow("video", true, func() {
		kit.Button(joinLabel(kind), kit.ButtonOpts{}).OnClick(func() { a.openConference(kind, link) }).Style(s.Margin(0, 0, th.Space(1), 0))
		ui.Row().Style(s.Align(s.Center), s.Gap(th.Space(1)), s.MinWidth(0)).Children(func() {
			kit.Text(strings.TrimPrefix(strings.TrimPrefix(link, "https://"), "http://"), t.Text.Xs).Style(s.TextColor(t.Muted), s.SingleLine(true), s.Shrink(1), s.MinWidth(0)).Selectable()
			cp := kit.IconButton("copy", i18n.T("calendar.copy_link"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeXs}).OnClick(func() {
				defer live.Bump()
				c.WriteClipboard(link)
				a.toast(i18n.T("link.copied"))
			})
			kit.Tooltip(cp, i18n.T("calendar.copy_link"))
		})
	})
}

// joinLabel is the join button's name for a call of kind.
func joinLabel(kind string) string {
	switch kind {
	case core.ConferenceMeet:
		return i18n.Tf("calendar.join_with", "Google Meet")
	case core.ConferenceZoom:
		return i18n.Tf("calendar.join_with", "Zoom")
	case core.ConferenceTeams:
		return i18n.Tf("calendar.join_with", "Microsoft Teams")
	}
	return i18n.T("calendar.join")
}

// openConference opens an event's call: a known service's link in the
// browser at once, another as a link in mail opens, after its confirmation.
func (a *App) openConference(kind, link string) {
	if kind == core.ConferenceOther || !isWebLink(link) {
		a.openLink(link)
		return
	}
	a.do(func(context.Context) error { return a.plat.OpenURL(link) }, a.toastErr)
}

// isWebLink reports whether s is an http or https address and nothing else.
func isWebLink(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.ContainsAny(s, " \n")
}

// locationText is an event's location: a link when it is a web address.
func (a *App) locationText(loc string) {
	if isWebLink(loc) {
		ui.Link(loc, "").OnClick(func() { a.openLink(strings.TrimSpace(loc)) }).Style(s.SingleLine(true))
		return
	}
	ui.Text(loc).Selectable()
}

// webLink finds the web addresses in a description.
var webLink = regexp.MustCompile(`https?://[^\s<>"']+`)

// description is an event's description as plain text, its links to
// click, folded after a few lines until the user unfolds it.
func (a *App) description(text string) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	text = strings.TrimSpace(text)
	open := ui.NewSignal(false)
	long := strings.Count(text, "\n") >= theme.EventDescLines || len(text) > 60*theme.EventDescLines
	ui.RichText(func() {
		last := 0
		for _, m := range webLink.FindAllStringIndex(text, -1) {
			link := strings.TrimRight(text[m[0]:m[1]], ".,;:!?)]")
			end := m[0] + len(link)
			if m[0] > last {
				ui.Text(text[last:m[0]])
			}
			ui.Link(link, "").OnClick(func() { a.openLink(link) })
			last = end
		}
		if last < len(text) {
			ui.Text(text[last:])
		}
	}).Style(s.FontSize(t.Text.Sm), s.MaxLines(func() int {
		if open.Get() || !long {
			return 0
		}
		return theme.EventDescLines
	})).Selectable()
	if long {
		ui.Link(func() string {
			if open.Get() {
				return i18n.T("calendar.show_less")
			}
			return i18n.T("calendar.show_more")
		}, "").OnClick(func() { open.Set(!open.Peek()) }).Style(s.FontSize(t.Text.Xs), s.Margin(th.Space(0.5), 0, 0, 0))
	}
}

// guests are the event's guests: how many, what they answered, then each
// with their avatar, their answer's mark on it, and the organizer named.
func (a *App) guests(d *calDetail) {
	c := ui.Current()
	t, th := theme.Of(), ui.Untrack(c.Theme)
	list := guestList(d.d)
	cardRow("team", len(list) > 0, func() {
		ui.Text(i18n.Plural("calendar.guests", len(list))).Style(s.FontWeight(500))
		kit.Text(guestSummary(list), t.Text.Xs).Style(s.TextColor(t.Muted))
		ui.Column().Style(s.Gap(th.Space(2)), s.Padding(th.Space(2), 0, 0, 0)).Children(func() {
			for _, g := range list {
				name := g.Name
				if name == "" {
					name = g.Email
				}
				ui.Row().Style(s.Align(s.Center), s.Gap(th.Space(2.5))).Label(name).Children(func() {
					kit.GuestAvatar(name, d.imgs[strings.ToLower(g.Email)], th.Space(8), guestMark(g.Status))
					ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
						ui.Text(name).Style(s.SingleLine(true)).Selectable()
						var sub []string
						if g.Organizer {
							sub = append(sub, i18n.T("calendar.organizer"))
						}
						if g.Role == "optional" {
							sub = append(sub, i18n.T("calendar.optional"))
						}
						if len(sub) > 0 {
							kit.Text(strings.Join(sub, " · "), t.Text.Xs).Style(s.TextColor(t.Muted), s.SingleLine(true))
						}
					})
				})
			}
		})
	})
}

// guestList is an event's guests, the organizer first: the attendees, and
// the organizer when the server did not list them among them.
func guestList(d core.CalendarEventDetail) []core.CalendarAttendee {
	var out []core.CalendarAttendee
	org := -1
	for i, g := range d.Attendees {
		if g.Organizer || d.Organizer.Email != "" && strings.EqualFold(g.Email, d.Organizer.Email) {
			org = i
		}
	}
	switch {
	case org >= 0:
		g := d.Attendees[org]
		g.Organizer = true
		out = append(out, g)
	case d.Organizer.Email != "" || d.Organizer.Name != "":
		g := d.Organizer
		g.Organizer = true
		out = append(out, g)
	}
	for i, g := range d.Attendees {
		if i != org {
			out = append(out, g)
		}
	}
	return out
}

// guestSummary is how the guests answered: "5 yes, 1 no, 1 maybe, 1
// awaiting", the answers no one gave left out.
func guestSummary(list []core.CalendarAttendee) string {
	var yes, no, maybe, waiting int
	for _, g := range list {
		switch g.Status {
		case core.AttendeeAccepted:
			yes++
		case core.AttendeeDeclined:
			no++
		case core.AttendeeTentative:
			maybe++
		default:
			if !g.Organizer || g.Status != "" {
				waiting++
			}
		}
	}
	var parts []string
	for _, p := range []struct {
		n   int
		key string
	}{{yes, "calendar.guests.yes"}, {no, "calendar.guests.no"}, {maybe, "calendar.guests.maybe"}, {waiting, "calendar.guests.awaiting"}} {
		if p.n > 0 {
			parts = append(parts, i18n.Plural(p.key, p.n))
		}
	}
	return strings.Join(parts, i18n.T("calendar.list_sep"))
}

// guestMark is the mark of an answer on a guest's avatar.
func guestMark(status string) kit.GuestMark {
	switch status {
	case core.AttendeeAccepted:
		return kit.GuestYes
	case core.AttendeeDeclined:
		return kit.GuestNo
	case core.AttendeeTentative:
		return kit.GuestMaybe
	}
	return kit.GuestNone
}

// answerText is the user's answer in words: Yes, No, Maybe, Not responded.
func answerText(status string) string {
	switch status {
	case core.AttendeeAccepted:
		return i18n.T("calendar.answer.yes")
	case core.AttendeeDeclined:
		return i18n.T("calendar.answer.no")
	case core.AttendeeTentative:
		return i18n.T("calendar.answer.maybe")
	}
	return i18n.T("calendar.answer.none")
}

// eventWhen is when ev takes place, as its card says: "Thursday, 10
// December · 15:30 – 15:45", "Monday, 7 December – Friday, 11 December",
// the year too when it is not now's.
func eventWhen(ev core.CalendarEvent, now time.Time) string {
	day := func(d time.Time) string {
		if d.Year() != now.Year() {
			return i18n.FormatSkeleton(d, "yMMMMEEEEd")
		}
		return i18n.FormatSkeleton(d, "MMMMEEEEd")
	}
	first, last := evDays(ev, time.Local)
	if ev.AllDay {
		if first.Equal(last) {
			return day(first)
		}
		return day(first) + " – " + day(last)
	}
	start, end := ev.Start.In(time.Local), ev.End.In(time.Local)
	if first.Equal(last) {
		return day(first) + " · " + i18n.FormatTimeRange(start, end)
	}
	return day(first) + ", " + i18n.FormatTime(start) + " – " + day(last) + ", " + i18n.FormatTime(end)
}
