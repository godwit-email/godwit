package app

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/live"
	"github.com/godwit-email/godwit/internal/theme"
)

// googleSyncSelect is where Google lists the calendars its CalDAV serves: a
// calendar shared with the user shows up only once it is ticked there.
const googleSyncSelect = "https://calendar.google.com/calendar/syncselect"

// calendarsView is the read-only CalDAV calendars in Settings' accounts
// (ADR 0059): a mail account page's 日历 section, and the page of a calendar
// account with no mail account (calendar:<id>).
type calendarsView struct {
	a *App

	syncing map[int64]bool // by source
	reauth  map[int64]bool
	linking map[int64]bool // by mail account: its calendars are being turned on

	renameID int64
	rename   string

	dialog     string // "add", "password", "remove"; "" none
	open       bool
	busy       bool
	dlgErr     error
	dlgID      int64
	dlgGen     uint64
	preset     string
	name       string
	serverURL  string
	username   string
	password   string
	showSecret bool
	client     clientForm
	signIn     browserLogin
}

func newCalendarsView(a *App) *calendarsView {
	return &calendarsView{a: a, syncing: map[int64]bool{}, reauth: map[int64]bool{}, linking: map[int64]bool{}}
}

func calendarSourceRoute(id int64) string { return "calendar:" + strconv.FormatInt(id, 10) }

// linkedCalendars is mail account id's calendar source, if its calendars are on.
func (a *App) linkedCalendars(id int64) (core.CalendarSource, bool) {
	i := slices.IndexFunc(a.calendarSources, func(cs core.CalendarSource) bool { return cs.Account == id })
	if i < 0 {
		return core.CalendarSource{}, false
	}
	return a.calendarSources[i], true
}

// standaloneCalendars is calendar source id with no mail account, if there is one.
func (a *App) standaloneCalendars(id int64) (core.CalendarSource, bool) {
	i := slices.IndexFunc(a.calendarSources, func(cs core.CalendarSource) bool { return cs.ID == id && cs.Account == 0 })
	if i < 0 {
		return core.CalendarSource{}, false
	}
	return a.calendarSources[i], true
}

// calTrouble says whether a source needs the user (action) or failed its
// last sync and tries again (retrying), for its row's badge.
func calTrouble(cs core.CalendarSource) (action, retrying bool) {
	return cs.Status == core.CalendarStatusReauth, cs.Status == core.CalendarStatusError
}

// calendarPalette colours a calendar the server gives no colour, by its ID.
var calendarPalette = []string{"#039BE5", "#7986CB", "#33B679", "#8E24AA", "#E67C73", "#F6BF26", "#F4511E", "#0B8043", "#3F51B5", "#D50000"}

// calendarDotColor is the colour of calendar c's dot.
func calendarDotColor(c core.Calendar) style.Color {
	if col, err := style.ParseHex(c.Color); err == nil && c.Color != "" {
		return col
	}
	return style.Hex(calendarPalette[int(c.ID%int64(len(calendarPalette)))])
}

func (v *calendarsView) close() {
	v.dlgGen++
	v.signIn.Stop()
	v.dialog, v.open, v.busy, v.dlgErr = "", false, false, nil
	v.password, v.showSecret = "", false
}

// openAdd opens the dialog that adds a calendar account with no mail account.
func (v *calendarsView) openAdd(preset string) {
	v.close()
	v.dialog, v.open = "add", true
	v.preset = preset
	v.name, v.serverURL, v.username, v.password = "", "", "", ""
	v.client = clientForm{manual: true, public: auth.GoogleCalDAVOAuth().Public != nil}
}

func (v *calendarsView) openPassword(cs core.CalendarSource) {
	v.close()
	v.dialog, v.open, v.dlgID = "password", true, cs.ID
}

func (v *calendarsView) openRemove(cs core.CalendarSource) {
	v.close()
	v.dialog, v.open, v.dlgID = "remove", true, cs.ID
}

// accountSection is a mail account page's 日历: a switch that turns on the
// calendars its credentials reach, then those calendars and their sync.
func (v *calendarsView) accountSection(acc core.Account) {
	preset := core.LinkedCalendarPreset(acc)
	if preset == "" || isArchive(acc) {
		return
	}
	a := v.a
	cs, linked := a.linkedCalendars(acc.ID)
	brand := presetPlaceholderName(preset)
	desc := i18n.Tf("settings.calendars.link.help", brand)
	if linked {
		desc = i18n.Plural("settings.calendars.count", len(cs.Calendars)) + " · " + desc
	}
	rows := []func(){func() {
		on := linked || v.linking[acc.ID]
		kit.FieldWith(kit.FieldOpts{Horizontal: true, Switch: live.Sig(&on), Disabled: v.linking[acc.ID]}, i18n.Tf("settings.calendars.link", brand), desc, "", nil).OnChange(func() {
			live.Sync()
			defer live.Bump()
			if on {
				v.link(acc)
			} else {
				v.unlink(cs)
			}
		})
	}}
	if linked {
		rows = append(rows, v.sourceRows(cs)...)
	}
	settingsSection(i18n.T("settings.calendars"), i18n.T("settings.calendars.foot"), rows...)
}

// sourceRows are a source's rows: its reauth, its calendars with their dots
// and show switches, Google's sync settings, and its sync.
func (v *calendarsView) sourceRows(cs core.CalendarSource) []func() {
	var rows []func()
	if cs.Status == core.CalendarStatusReauth {
		rows = append(rows, func() {
			settingRow(i18n.T("settings.addressbooks.status.reauth"), calDetailText(cs.StatusDetail, cs.Status), func() ui.Element { v.authAction(cs); return ui.Element{} })
		})
	}
	for _, cal := range cs.Calendars {
		rows = append(rows, func() { v.calendarRow(cal) })
	}
	if cs.Preset == core.PresetGoogle {
		rows = append(rows, func() {
			settingRow(i18n.T("settings.calendars.google.shared"), i18n.T("settings.calendars.google.shared.desc"), func() ui.Element {
				a := v.a
				kit.Button(i18n.T("settings.calendars.google.shared.open"), kit.ButtonOpts{Variant: kit.Link, Size: kit.SizeSm}).
					OnClick(func() {
						defer live.Bump()
						a.do(func(context.Context) error { return a.plat.OpenURL(googleSyncSelect) }, a.toastErr)
					})
				return ui.Element{}
			})
		})
	}
	return append(rows, func() {
		settingRow(i18n.T("settings.calendars.sync"), v.syncText(cs), func() ui.Element {
			rowButton(i18n.T("settings.account.sync_now"), kit.Outline, v.syncing[cs.ID]).
				Label(i18n.Tf("settings.calendars.sync.aria", cs.Name)).OnClick(func() { defer live.Bump(); v.syncNow(cs.ID) })
			return ui.Element{}
		})
	})
}

// calendarRow is one calendar: its colour, its name, why its sync failed,
// and its show switch.
func (v *calendarsView) calendarRow(cal core.Calendar) {
	c := ui.Current()
	th := ui.Untrack(c.Theme)
	desc := ""
	if cal.Error != "" {
		desc = calDetailText(cal.Error, core.CalendarStatusError)
	}
	// The dot goes inside the row's inset, where the other rows' labels
	// start; the field after it keeps only its right and vertical padding.
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(th.Space(3)), style.Padding(0, 0, 0, th.Space(4))).Children(func() {
		ui.Box().Style(style.Width(th.Space(2.5)), style.Height(th.Space(2.5)), style.Radius(th.Space(1.25)), style.NoShrink(true), style.Background(calendarDotColor(cal)))
		on := cal.Shown
		kit.FieldWith(kit.FieldOpts{Horizontal: true, Switch: live.Sig(&on)}, cal.Name, desc, "", nil).
			Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Padding(th.Space(2), th.Space(4), th.Space(2), 0)).
			Label(i18n.Tf("settings.calendars.toggle", cal.Name)).OnChange(func() {
			live.Sync()
			defer live.Bump()
			v.setShown(cal.Source, cal.ID, on)
		})
	})
}

// syncText is the sync row's description: the last sync, or what went wrong.
func (v *calendarsView) syncText(cs core.CalendarSource) string {
	switch {
	case v.syncing[cs.ID]:
		return i18n.T("shell.sync.syncing")
	case cs.Status == core.CalendarStatusError:
		return calDetailText(cs.StatusDetail, cs.Status)
	case !cs.LastSyncedAt.IsZero():
		return i18n.Tf("settings.calendars.sync.last", v.a.ago(cs.LastSyncedAt))
	}
	return i18n.T("settings.calendars.sync.every")
}

// calDetailText says why a source or calendar failed: a status detail key.
func calDetailText(detail, status string) string {
	switch detail {
	case "":
	case "forbidden", "invalid_url", "credentials_missing":
		return i18n.T("settings.calendars.detail." + detail)
	default:
		if s := tr("settings.addressbooks.detail." + detail); s != "" {
			return s
		}
	}
	if status == core.CalendarStatusReauth {
		return i18n.T("settings.addressbooks.detail.auth_rejected")
	}
	return i18n.T("settings.addressbooks.detail.sync_failed")
}

// calHost is the host of the source's server.
func calHost(cs core.CalendarSource) string {
	if u, err := url.Parse(cs.URL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return cs.URL
}

// calKind is a calendar account's second line in the sidebar and under its page's title.
func calKind(cs core.CalendarSource) string {
	return strings.Join(slices.DeleteFunc([]string{i18n.T("settings.calendars"), calHost(cs)}, func(s string) bool { return s == "" }), " · ")
}

// calendarMark is a calendar account's mark: its service's logo, else a calendar.
func calendarMark(preset string, size float32) {
	if preset == core.PresetCustom || preset == "" {
		iconMark("calendar", size)
		return
	}
	presetMark(preset, size)
}

// page is a calendar account with no mail account: its name, calendars,
// sign-in and removal, as an account's page.
func (v *calendarsView) page(cs core.CalendarSource) {
	a := v.a
	t := theme.Of()
	if v.renameID != cs.ID {
		v.renameID, v.rename = cs.ID, cs.Name
	}
	ui.Column().Style(style.Gap(theme.HeadingGap)).Children(func() {
		pageHeading(cs.Name, "")
		ui.Text(calKind(cs)).Style(style.TextColor(t.Muted))
	})
	settingsSection(i18n.T("settings.account.basic"), "", func() {
		settingRow(i18n.T("settings.account.alias"), "", func() ui.Element {
			field := kit.Input(live.Sig(&v.rename), kit.InputOpts{}).Style(style.Width(theme.SettingsControlWidth)).Label(i18n.T("settings.account.alias"))
			field.OnChange(func() {
				live.Sync()
				defer live.Typed() // typing: the page stays, and the field its focus
				if name, id := strings.TrimSpace(v.rename), cs.ID; name != "" {
					a.writes.Chain("calendars", func(ctx context.Context) error { return a.svc.RenameCalendarSource(ctx, id, name) }, func(err error) {
						if err != nil {
							a.toastErr(err)
						}
						a.load()
					})
				}
			})
			return field
		})
	})
	settingsSection(i18n.T("settings.calendars"), i18n.T("settings.calendars.foot"), v.sourceRows(cs)...)
	settingsSection(i18n.T("settings.account.login"), "",
		func() {
			settingRow(i18n.T("settings.account.login.method"), calAuthText(cs), func() ui.Element { v.authAction(cs); return ui.Element{} })
		},
		func() {
			settingRow("CalDAV", "", func() ui.Element {
				kit.Text(cs.URL, t.Text.Xs).Style(style.Font(theme.Mono)).Style(style.TextColor(t.Muted)).Style(style.Shrink(1))
				return ui.Element{}
			})
		})
	settingsSection(i18n.T("settings.account.remove"), "", func() {
		settingRow(i18n.T("settings.calendars.remove.row"), strings.TrimRight(i18n.T("settings.calendars.remove.desc"), "。."), func() ui.Element {
			kit.Button(i18n.T("settings.account.remove.button"), kit.ButtonOpts{Size: kit.SizeSm, Variant: kit.Outline, Tone: kit.ToneDanger}).
				Label(i18n.Tf("settings.calendars.remove.aria", cs.Name)).OnClick(func() { defer live.Bump(); v.openRemove(cs) })
			return ui.Element{}
		})
	})
}

// calAuthText says how the source signs in.
func calAuthText(cs core.CalendarSource) string {
	if cs.AuthType == "oauth" {
		return i18n.T("settings.account.login.oauth")
	}
	return i18n.Tf("settings.account.login.secret", presetSecretName(cs.Preset))
}

func (v *calendarsView) authAction(cs core.CalendarSource) {
	aria := i18n.Tf("settings.calendars.auth.aria", cs.Name)
	variant := kit.Outline
	if cs.Status == core.CalendarStatusReauth {
		variant = kit.Default
	}
	if cs.AuthType == "oauth" {
		label, disabled := i18n.T("onboarding.relogin"), false
		if v.reauth[cs.ID] {
			label, disabled = i18n.T("settings.account.reauth.waiting"), true
		}
		kit.Button(label, kit.ButtonOpts{Variant: variant, Size: kit.SizeSm, Disabled: disabled}).
			Label(aria).OnClick(func() { defer live.Bump(); v.reauthorize(cs) })
		return
	}
	kit.Button(i18n.Tf("settings.account.login.update", presetSecretName(cs.Preset)), kit.ButtonOpts{Variant: variant, Size: kit.SizeSm}).
		Label(aria).OnClick(func() { defer live.Bump(); v.openPassword(cs) })
}

// link turns on the calendars acc's credentials reach (the switch turned on).
func (v *calendarsView) link(acc core.Account) {
	a := v.a
	id, preset, email := acc.ID, core.LinkedCalendarPreset(acc), acc.Email
	v.linking[id] = true
	a.do(func(ctx context.Context) error { return a.linkCalendars(ctx, id, preset, email) }, func(err error) {
		delete(v.linking, id)
		if preset == core.PresetGoogle && !errors.Is(err, context.Canceled) {
			a.plat.ShowWindow()
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			a.toastErr(err)
		}
		a.load()
	})
}

// linkCalendars turns on mail account id's calendars: Google's after a
// sign-in in the browser for its calendars, the others with the account's password.
func (a *App) linkCalendars(ctx context.Context, id int64, preset, email string) error {
	in := core.CalendarSourceInput{Account: id, Preset: preset, SyncLater: true}
	if preset == core.PresetGoogle {
		// The mail account's own OAuth client first (a Workspace admin may allow only it); none falls back to the public one.
		s, err := signInBrowser(ctx, a.oauth, a.plat.OpenURL, signInRequest{Provider: core.ProviderGoogleCalDAV, Hint: email,
			Client: core.OAuthClient{Account: id}, Public: auth.GoogleCalDAVOAuth().Public}, nil)
		if err != nil {
			return err
		}
		in.OAuthFlowID = s.Flow
		if s.Client.Account == 0 { // the public one
			in.Client = s.Client
		}
	}
	_, err := a.svc.AddCalendarSource(ctx, in)
	return err
}

// unlink turns a mail account's calendars off: their cache goes; turning
// them on again syncs them anew.
func (v *calendarsView) unlink(cs core.CalendarSource) {
	a := v.a
	a.writes.Chain("calendars", func(ctx context.Context) error { return a.svc.RemoveCalendarSource(ctx, cs.ID) }, func(err error) {
		if err != nil {
			a.toastErr(err)
		}
		a.load()
	})
}

func (v *calendarsView) syncNow(id int64) {
	if v.syncing[id] {
		return
	}
	a := v.a
	v.syncing[id] = true
	a.do(func(ctx context.Context) error { return a.svc.SyncCalendars(ctx, id) }, func(err error) {
		delete(v.syncing, id)
		if err != nil {
			a.toastErr(err)
		}
		a.load()
	})
}

// setShown shows or hides a calendar, here at once, then saved.
func (v *calendarsView) setShown(source, id int64, on bool) {
	a := v.a
	srcs := slices.Clone(a.calendarSources)
	for i := range srcs {
		if srcs[i].ID != source {
			continue
		}
		cals := slices.Clone(srcs[i].Calendars)
		for j := range cals {
			if cals[j].ID == id {
				cals[j].Shown = on
			}
		}
		srcs[i].Calendars = cals
	}
	a.calendarSources = srcs
	a.writes.Chain("calendars", func(ctx context.Context) error { return a.svc.SetCalendarShown(ctx, id, on) }, func(err error) {
		if err != nil {
			a.toastErr(err)
		}
		a.load()
	})
}

func (v *calendarsView) reauthorize(cs core.CalendarSource) {
	if v.reauth[cs.ID] {
		return
	}
	a, id := v.a, cs.ID
	v.reauth[id] = true // its button is disabled meanwhile: nothing supersedes this sign-in, which lands off the page too
	req := signInRequest{Provider: core.ProviderGoogleCalDAV, Hint: cs.Username, Client: core.OAuthClient{CalendarSource: id}, Public: auth.GoogleCalDAVOAuth().Public}
	new(browserLogin).Start(a, req, func(s signIn, err error) {
		if err != nil {
			delete(v.reauth, id)
			a.toastErr(err)
			return
		}
		var passClient core.OAuthClient
		if s.Client.CalendarSource == 0 { // the public one
			passClient = s.Client
		}
		a.writes.Chain("calendars", func(ctx context.Context) error {
			_, err := a.svc.UpdateCalendarSourceAuth(ctx, id, "", s.Flow, passClient)
			return err
		}, func(err error) {
			delete(v.reauth, id)
			if err != nil {
				a.toastErr(err)
			} else {
				a.toastAs(kit.ToastSuccess, i18n.T("settings.account.reauth.done"))
			}
			a.load()
		})
	})
}

func (v *calendarsView) byID(id int64) (core.CalendarSource, bool) {
	i := slices.IndexFunc(v.a.calendarSources, func(cs core.CalendarSource) bool { return cs.ID == id })
	if i < 0 {
		return core.CalendarSource{}, false
	}
	return v.a.calendarSources[i], true
}

func (v *calendarsView) dialogView() {
	if v.dialog == "" {
		return
	}
	if !v.open {
		v.close()
		return
	}
	a := v.a
	switch v.dialog {
	case "add":
		kit.Dialog(live.Sig(&v.open), i18n.T("settings.calendars.add"),
			kit.DialogOpts{Size: kit.DialogMd, Top: true, Desc: i18n.T("settings.calendars.dialog.sub"), Close: i18n.T("common.close")},
			func() { live.Page(func() { body, _ := v.addDialogParts(); body() }) },
			func() { live.Page(func() { _, footer := v.addDialogParts(); footer() }) })
	case "password":
		cs, ok := v.byID(v.dlgID)
		if !ok {
			v.close()
			return
		}
		secretLabel := presetSecretName(cs.Preset)
		body := func() {
			ui.Field(secretLabel, func() { secretInput(&v.password, &v.showSecret) }).Description(i18n.T("onboarding.secret.help"))
			secretWhitespaceHint(&v.password)
			if v.dlgErr != nil {
				kit.Alert(kit.ToneDanger, humanize(v.dlgErr), nil)
			}
		}
		id, gen := cs.ID, v.dlgGen
		kit.Dialog(live.Sig(&v.open), i18n.Tf("settings.account.login.update", secretLabel), kit.DialogOpts{Size: kit.DialogSm, Close: i18n.T("common.close")}, body, func() {
			kit.Button(i18n.T("common.cancel"), kit.ButtonOpts{Variant: kit.Outline}).OnClick(live.H(v.close))
			kit.Button(i18n.T("common.save"), kit.ButtonOpts{}).Disabled(live.F(func() bool { return v.busy || v.password == "" })).OnClick(func() {
				live.Sync()
				defer live.Bump()
				pw := v.password
				v.busy, v.dlgErr = true, nil
				a.writes.Chain("calendars", func(ctx context.Context) error {
					_, err := a.svc.UpdateCalendarSourceAuth(ctx, id, pw, "", core.OAuthClient{})
					return err
				}, func(err error) {
					if gen == v.dlgGen && v.dialog == "password" {
						v.busy, v.dlgErr = false, err
						if err == nil {
							v.close()
							a.toastAs(kit.ToastSuccess, i18n.Tf("settings.account.password.updated", secretLabel))
						}
					}
					a.load()
				})
			})
		})
	case "remove":
		cs, ok := v.byID(v.dlgID)
		if !ok {
			v.close()
			return
		}
		id, gen := cs.ID, v.dlgGen
		kit.Dialog(live.Sig(&v.open), i18n.Tf("settings.calendars.remove.title", cs.Name),
			kit.DialogOpts{Size: kit.DialogSm, Alert: true, Desc: i18n.T("settings.calendars.remove.desc"), Close: i18n.T("common.close")},
			func() {
				if v.dlgErr != nil {
					kit.Alert(kit.ToneDanger, humanize(v.dlgErr), nil)
				}
			}, func() {
				kit.Button(i18n.T("common.cancel"), kit.ButtonOpts{Variant: kit.Outline}).OnClick(live.H(v.close))
				kit.Button(i18n.T("common.delete"), kit.ButtonOpts{Variant: kit.Ghost, Tone: kit.ToneDanger, Disabled: v.busy}).OnClick(func() {
					defer live.Bump()
					v.busy, v.dlgErr = true, nil
					a.writes.Chain("calendars", func(ctx context.Context) error { return a.svc.RemoveCalendarSource(ctx, id) }, func(err error) {
						if gen == v.dlgGen && v.dialog == "remove" {
							v.busy, v.dlgErr = false, err
							if err == nil {
								v.close()
								if a.route.Page == PageSettings && a.route.Settings == calendarSourceRoute(id) {
									a.navigate(Route{Page: PageSettings}) // the first account's page
								}
							}
						}
						a.load()
					})
				})
			})
	}
}

// addDialogParts are the add dialog's body and buttons: the service, then
// its sign-in (Google's in the browser, the others' with a password).
func (v *calendarsView) addDialogParts() (body, footer func()) {
	c := ui.Current()
	a := v.a
	t, th := theme.Of(), ui.Untrack(c.Theme)
	pub := auth.GoogleCalDAVOAuth().Public
	presets := []kit.Option[string]{
		{Value: core.PresetICloud, Label: "iCloud"},
		{Value: core.PresetFastmail, Label: "Fastmail"},
		{Value: core.PresetGoogle, Label: "Google"},
		{Value: core.PresetCustom, Label: i18n.T("settings.calendars.preset.custom")},
	}
	body = func() {
		ui.Field(i18n.T("settings.calendars.service"), func() {
			kit.Select(live.SigChoice(&v.preset), presets).Label(i18n.T("settings.calendars.service"))
		})
		if v.preset == core.PresetGoogle {
			ui.Field(i18n.T("settings.addressbooks.name.optional"), func() {
				kit.Input(live.Sig(&v.name), kit.InputOpts{Placeholder: "Google"})
			})
			v.client.choice(pub)
			v.client.view(a, i18n.T("settings.account.client.secret_help"), pub)
			kit.Text(i18n.T("settings.calendars.google.shared.desc"), t.Text.Xs).Style(style.TextColor(t.Muted))
			if v.signIn.waiting() {
				ui.Row().Style(style.Gap(th.Space(2)), style.Align(style.Center)).Children(func() {
					kit.Spinner()
					kit.Text(i18n.T("onboarding.oauth.opened"), t.Text.Xs).Style(style.TextColor(t.Muted)).Style(style.Grow(1)).Style(style.Shrink(1))
					if v.signIn.url != "" {
						u := v.signIn.url
						kit.Button(i18n.T("onboarding.oauth.reopen"), kit.ButtonOpts{Variant: kit.Link, Size: kit.SizeSm}).
							OnClick(func() { defer live.Bump(); a.do(func(context.Context) error { return a.plat.OpenURL(u) }, a.toastErr) })
					}
				})
			}
		} else {
			hint := ""
			switch v.preset {
			case core.PresetICloud:
				hint = i18n.T("settings.addressbooks.icloud.hint")
			case core.PresetFastmail:
				hint = i18n.T("settings.calendars.fastmail.hint")
			}
			if hint != "" {
				kit.Block(ui.Column(), kit.ToneCard).Style(style.Gap(th.Space(1))).Style(style.Padding(th.Space(3))).Children(func() {
					kit.Text(hint, t.Text.Xs).Style(style.TextColor(t.Muted))
				})
			}
			if v.preset == core.PresetCustom {
				ui.Field(i18n.T("settings.calendars.server"), func() {
					kit.Input(live.Sig(&v.serverURL), kit.InputOpts{Placeholder: "dav.example.com", Mono: true})
				}).Description(i18n.T("settings.calendars.server.help"))
			}
			userPlaceholder := "alice@example.com"
			switch v.preset {
			case core.PresetICloud:
				userPlaceholder = "you@icloud.com"
			case core.PresetFastmail:
				userPlaceholder = "you@fastmail.com"
			}
			ui.Field(i18n.T("onboarding.username"), func() {
				kit.Input(live.Sig(&v.username), kit.InputOpts{Placeholder: userPlaceholder})
			})
			ui.Field(presetSecretName(v.preset), func() { secretInput(&v.password, &v.showSecret) })
			secretWhitespaceHint(&v.password)
			ui.Field(i18n.T("settings.addressbooks.name.optional"), func() {
				kit.Input(live.Sig(&v.name), kit.InputOpts{Placeholder: presetPlaceholderName(v.preset)})
			})
		}
		if v.dlgErr != nil {
			kit.Alert(kit.ToneDanger, humanize(v.dlgErr), nil)
		}
	}
	footer = func() {
		kit.Button(i18n.T("common.cancel"), kit.ButtonOpts{Variant: kit.Outline}).OnClick(live.H(v.close))
		if v.preset == core.PresetGoogle {
			client := v.client.client(pub)
			kit.Button(i18n.T("onboarding.own_client.signin"), kit.ButtonOpts{
				Disabled: v.busy || v.signIn.waiting() || client.ID == "" || client.Secret == "",
			}).OnClick(func() { defer live.Bump(); v.submitGoogleAdd(client) })
			return
		}
		if v.busy {
			connecting := i18n.T("onboarding.check.connecting")
			kit.ButtonFrame(kit.ButtonOpts{Disabled: true}).Label(connecting).Children(func() {
				kit.Spinner().Style(style.Width(theme.Icon), style.Height(theme.Icon))
				ui.Text(connecting)
			})
			return
		}
		incomplete := live.F(func() bool { // typing does not make the dialog anew
			return strings.TrimSpace(v.username) == "" || v.password == "" || v.preset == core.PresetCustom && strings.TrimSpace(v.serverURL) == ""
		})
		kit.Button(i18n.T("onboarding.connect"), kit.ButtonOpts{}).Disabled(incomplete).OnClick(live.H(v.submitPasswordAdd))
	}
	return body, footer
}

// added closes the add dialog onto the new calendar account's page.
func (v *calendarsView) added(gen uint64, cs core.CalendarSource, err error) {
	a := v.a
	if gen == v.dlgGen && v.dialog == "add" {
		v.busy, v.dlgErr = false, err
		if err == nil {
			v.close()
			a.navigate(Route{Page: PageSettings, Settings: calendarSourceRoute(cs.ID)})
		}
	}
	a.load()
}

func (v *calendarsView) submitPasswordAdd() {
	if v.busy {
		return
	}
	a := v.a
	v.busy, v.dlgErr = true, nil
	gen := v.dlgGen
	in := core.CalendarSourceInput{
		Preset:    v.preset,
		Name:      strings.TrimSpace(v.name),
		Username:  strings.TrimSpace(v.username),
		Password:  v.password,
		SyncLater: true, // the dialog closes once saved; the events follow
	}
	if v.preset == core.PresetCustom {
		in.URL = strings.TrimSpace(v.serverURL)
	}
	var cs core.CalendarSource
	a.writes.Chain("calendars", func(ctx context.Context) (err error) {
		cs, err = a.svc.AddCalendarSource(ctx, in)
		return err
	}, func(err error) { v.added(gen, cs, err) })
}

func (v *calendarsView) submitGoogleAdd(client core.OAuthClient) {
	if v.busy || v.signIn.waiting() {
		return
	}
	a := v.a
	name := strings.TrimSpace(v.name)
	v.dlgGen++
	gen := v.dlgGen
	v.dlgErr = nil
	v.signIn.Start(a, signInRequest{Provider: core.ProviderGoogleCalDAV, Client: client}, func(s signIn, err error) {
		if gen != v.dlgGen || v.dialog != "add" {
			return
		}
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				v.dlgErr = err
			}
			return
		}
		v.busy = true
		in := core.CalendarSourceInput{Preset: core.PresetGoogle, Name: name, Username: s.Email, OAuthFlowID: s.Flow, Client: client, SyncLater: true}
		var cs core.CalendarSource
		a.writes.Chain("calendars", func(ctx context.Context) (err error) {
			cs, err = a.svc.AddCalendarSource(ctx, in)
			return err
		}, func(err error) { v.added(gen, cs, err) })
	})
}

// openCalendarSource closes the add-account sheet onto Settings' dialog that
// adds a calendar account with no mail account.
func (a *App) openCalendarSource(preset string) {
	a.closeAddAccount()
	if a.route.Page != PageSettings {
		a.navigate(Route{Page: PageSettings})
	}
	a.pages[PageSettings].(*settingsPage).calendars.openAdd(preset)
}

// syncCalendarsAll is Sync All's for calendars: every source, at most one run at a time.
func (a *App) syncCalendarsAll() {
	if a.calSyncing || len(a.calendarSources) == 0 {
		return
	}
	a.calSyncing = true
	a.do(func(ctx context.Context) error { return a.svc.SyncCalendars(ctx, 0) }, func(error) {
		// A failure shows on the source's settings, as a background sync's.
		a.calSyncing = false
		a.load()
	})
}
