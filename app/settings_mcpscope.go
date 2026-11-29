package app

import (
	"context"
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/icons"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/theme"
)

// AI 工具能访问的邮件 (ADR 0045): the mcp role's access scope, summed up on
// the Local API page, chosen on its own subpage ("mcpscope") and per account
// on the account pages. This step chooses whole accounts only.

// setMCPScope shows sc at once and saves it; a save still waiting is
// replaced. A failure shows and reads the stored scope back.
func (a *App) setMCPScope(sc core.MCPScope) {
	a.mcpScope = sc
	a.scopeVer++
	a.writes.Submit("mcp-scope", a.scopeVer, func(ctx context.Context) error { return a.svc.SetMCPScope(ctx, sc) },
		func(ver uint64, err error) {
			if ver != a.scopeVer {
				return
			}
			a.scopeSavedVer = ver
			if err != nil {
				a.toastErr(err)
				a.load()
			}
		})
}

// scopeEntry is the account's place in sc: absent, whole, or some of its mail.
func scopeEntry(sc core.MCPScope, id int64) (core.MCPScopeAccount, bool) {
	i := slices.IndexFunc(sc.Accounts, func(e core.MCPScopeAccount) bool { return e.AccountID == id })
	if i < 0 {
		return core.MCPScopeAccount{}, false
	}
	return sc.Accounts[i], true
}

// scopeWith is sc with the account given whole (on) or taken out. Taken out
// under 全部邮件, the scope becomes the other accounts, whole.
func scopeWith(sc core.MCPScope, accs []core.Account, id int64, on bool) core.MCPScope {
	out := core.MCPScope{Scoped: true}
	switch {
	case !sc.Scoped && on:
		return sc
	case !sc.Scoped:
		for _, acc := range accs {
			if acc.ID != id {
				out.Accounts = append(out.Accounts, core.MCPScopeAccount{AccountID: acc.ID, Whole: true})
			}
		}
		return out
	}
	out.Accounts = slices.DeleteFunc(slices.Clone(sc.Accounts), func(e core.MCPScopeAccount) bool { return e.AccountID == id })
	if on {
		out.Accounts = append(out.Accounts, core.MCPScopeAccount{AccountID: id, Whole: true})
	}
	return out
}

// scopeSummary is the Local API row's word for sc.
func scopeSummary(sc core.MCPScope) string {
	switch {
	case !sc.Scoped:
		return i18n.T("settings.mcp_scope.all")
	case len(sc.Accounts) == 0:
		return i18n.T("settings.mcp_scope.none")
	case slices.ContainsFunc(sc.Accounts, func(e core.MCPScopeAccount) bool { return !e.Whole }):
		return i18n.Tf("settings.mcp_scope.partial", len(sc.Accounts))
	}
	return i18n.Tf("settings.mcp_scope.accounts", len(sc.Accounts))
}

// scopeRow is the Local API page's row into the scope's page.
func (p *settingsPage) scopeRow(c *ui.Context) {
	t, th, a := theme.Of(c), c.Theme(), p.a
	b := kit.Pressable(c, kit.PressableOpts{OnClick: func() { a.navigate(Route{Page: PageSettings, Settings: "mcpscope"}) }}).
		FillWidth().MinHeight(th.Space(12)).Padding(th.Space(2), th.Space(4)).Gap(th.Space(6)).AlignItems(ui.Center).Radius(0).Label(i18n.T("settings.mcp_scope"))
	b.Children(func() {
		ui.Column(c).Grow(1).Shrink(1).Gap(th.Space(0.5)).Children(func() {
			kit.Text(c, i18n.T("settings.mcp_scope"), t.Text.Sm)
			kit.Text(c, i18n.T("settings.mcp_scope.help"), t.Text.Xs).TextColor(t.Muted)
		})
		ui.Row(c).Gap(th.Space(1)).AlignItems(ui.Center).Children(func() {
			kit.Text(c, scopeSummary(a.mcpScope), t.Text.Sm).TextColor(t.Muted)
			ui.Icon(c, icons.Get("chevron-right")).Size(theme.Icon, theme.Icon).TextColor(t.Muted)
		})
	})
}

// scopeChoice is an account's 范围 select: 整个账户, and 部分文件夹和标签
// while the account has that (set over the Local API) until it can be chosen.
func scopeChoice(c *ui.Context, a *App, e core.MCPScopeAccount, in bool) ui.Element {
	sel := "whole"
	opts := []kit.Option[string]{{Value: "whole", Label: i18n.T("settings.mcp_scope.whole")}}
	if in && !e.Whole {
		sel = "part"
		opts = append(opts, kit.Option[string]{Value: "part", Label: i18n.T("settings.mcp_scope.part")})
	}
	el := settingSelect(c, i18n.T("settings.account.mcp.range"), &sel, opts).Disabled(!in)
	if in && !e.Whole && sel == "whole" {
		a.setMCPScope(scopeWith(a.mcpScope, a.accounts, e.AccountID, true))
	}
	return el
}

// scopePage is AI 工具能访问的邮件, a subpage of 接入 AI 应用: 全部邮件, or
// the accounts ticked; changes save at once.
func (p *settingsPage) scopePage(c *ui.Context) {
	t, th, a := theme.Of(c), c.Theme(), p.a
	sc := a.mcpScope
	pageHeading(c, i18n.T("settings.mcp_scope"), i18n.T("settings.mcp_scope.sub"))
	kit.Alert(c, kit.ToneInfo, i18n.T("settings.mcp_scope.bypass"), nil)
	mode := 0
	if sc.Scoped {
		mode = 1
	}
	kit.Tabs(c, &mode, kit.TabsOpts{Look: kit.TabsSegmented}, kit.TabLabels(i18n.T("settings.mcp_scope.all"), i18n.T("settings.mcp_scope.selected"))).AlignSelf(ui.Start)
	switch {
	case mode == 0 && sc.Scoped:
		a.setMCPScope(core.MCPScope{})
	case mode == 1 && !sc.Scoped: // what the AI tools see stays as it was
		a.setMCPScope(scopeWith(sc, a.accounts, 0, false)) // every account (none has ID 0), whole
	}
	if !a.mcpScope.Scoped {
		kit.Text(c, i18n.Tf("settings.mcp_scope.all.desc", len(a.accounts)), t.Text.Sm).TextColor(t.Muted).PaddingX(th.Space(4))
		return
	}
	if len(a.mcpScope.Accounts) == 0 {
		kit.TitledAlert(c, kit.ToneWarning, i18n.T("settings.mcp_scope.empty"), i18n.T("settings.mcp_scope.empty.help"), nil)
	}
	rows := make([]func(), len(a.accounts))
	for i, acc := range a.accounts {
		rows[i] = func() {
			e, in := scopeEntry(a.mcpScope, acc.ID)
			desc := i18n.T("settings.mcp_scope.off")
			switch {
			case in && e.Whole:
				desc = i18n.T("settings.mcp_scope.whole")
			case in:
				desc = i18n.T("settings.mcp_scope.part")
			}
			ui.Row(c.Key(fmt.Sprint("scope-", acc.ID))).FillWidth().Gap(th.Space(3)).Padding(th.Space(2), th.Space(4)).MinHeight(th.Space(12)).AlignItems(ui.Center).Children(func() {
				on := in
				if kit.Checkbox(c, &on, "").Label(i18n.Tf("settings.mcp_scope.account.allow", accountAddr(acc))).Changed() && on != in {
					a.setMCPScope(scopeWith(a.mcpScope, a.accounts, acc.ID, on))
				}
				ui.Box(c).Size(theme.MarkSm, theme.MarkSm).Shrink(0).Children(func() { a.accountIcon(c, acc, theme.MarkSm) })
				ui.Column(c).Grow(1).Shrink(1).Gap(th.Space(0.5)).Children(func() {
					kit.Text(c, accountAddr(acc), t.Text.Sm).SingleLine()
					kit.Text(c, desc, t.Text.Xs).TextColor(t.Muted).SingleLine()
				})
				scopeChoice(c, a, e, in)
			})
		}
	}
	settingsSection(c, i18n.T("settings.accounts"), i18n.T("settings.mcp_scope.foot"), rows...)
}

// accountScopeSection is an account page's AI 工具: whether the AI tools
// read the account, and how much of it. Turned off under 全部邮件, the scope
// becomes the other accounts, with a toast whose 撤销 puts 全部邮件 back.
func (p *settingsPage) accountScopeSection(c *ui.Context, acc core.Account) {
	a := p.a
	sc := a.mcpScope
	e, in := scopeEntry(sc, acc.ID)
	if !sc.Scoped {
		e = core.MCPScopeAccount{AccountID: acc.ID, Whole: true}
	}
	on := !sc.Scoped || in // the AI tools read some of its mail
	help := i18n.T("settings.account.mcp.allow.off")
	switch {
	case !sc.Scoped:
		help = i18n.T("settings.account.mcp.allow.all")
	case in && e.Whole:
		help = i18n.T("settings.account.mcp.allow.whole")
	case in:
		help = i18n.T("settings.account.mcp.allow.part")
	}
	settingsSection(c, i18n.T("settings.account.mcp"), i18n.T("settings.account.mcp.foot"),
		func() {
			was := on
			if kit.FieldWith(c, kit.FieldOpts{Horizontal: true, Switch: &on}, i18n.T("settings.account.mcp.allow"), help, "", nil).Changed() && on != was {
				a.setMCPScope(scopeWith(sc, a.accounts, acc.ID, on))
				if !sc.Scoped {
					p.scopeNarrowed(acc.ID)
				}
			}
		},
		func() {
			settingRow(c, i18n.T("settings.account.mcp.range"), i18n.T("settings.account.mcp.range.help"), func() ui.Element {
				return scopeChoice(c, a, e, on)
			})
		})
}

// scopeNarrowed is the toast after an account page turned the account off
// under 全部邮件: who still reads, and 撤销 back to 全部邮件.
func (p *settingsPage) scopeNarrowed(id int64) {
	a := p.a
	var others []string
	for _, acc := range a.accounts {
		if acc.ID != id {
			others = append(others, accountAddr(acc))
		}
	}
	desc := ""
	switch len(others) {
	case 0:
	case 1:
		desc = i18n.Tf("settings.account.mcp.narrowed.one", others[0])
	default:
		desc = i18n.Tf("settings.account.mcp.narrowed.many", len(others))
	}
	title := i18n.T("settings.account.mcp.narrowed")
	a.toasts = append(a.toasts, ui.Toast{ID: title, Title: title, Description: desc, Action: i18n.T("compose.undo"),
		Timeout: actionToastTime, OnAction: func() { a.setMCPScope(core.MCPScope{}) }})
}
