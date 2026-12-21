package app

import (
	"context"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/internal/i18n"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/live"
)

// quotaEvery is how often the mail list reads the mailboxes' quotas, for
// 邮箱快满了 (core reads a server's at most every storageQuotaFresh).
const quotaEvery = 10 * time.Minute

// readQuotas reads the quota of each mailbox on a server, at most every
// quotaEvery.
// shortcut: StorageUsage counts all of an account's mail to give its quota;
// a quota-only core method would spare that, if it shows in a profile.
func (a *App) readQuotas() {
	now := a.clock.Now()
	if len(a.accounts) == 0 || (!a.quotaAt.IsZero() && now.Sub(a.quotaAt) < quotaEvery) {
		return
	}
	a.quotaAt = now
	var ids []int64
	for _, acc := range a.accounts {
		if !isArchive(acc) && acc.Receiving.Protocol != auth.POP3 {
			ids = append(ids, acc.ID)
		}
	}
	got := map[int64]core.Quota{}
	a.do(func(ctx context.Context) error {
		for _, id := range ids {
			if r, err := a.svc.StorageUsage(ctx, id); err == nil && r.Quota != nil && r.Quota.Limit > 0 {
				got[id] = *r.Quota
			}
		}
		return nil
	}, func(error) { a.quotas = got })
}

// quotaAlert is 邮箱快满了 over the mail list: the view's mailbox, or in a
// unified view the first, at 90% of its quota or more, with Wit asked to
// clean it up and its 空间占用.
func (p *mailPage) quotaAlert() {
	a := p.a
	live.Dynamic(func() {
		want := p.viewAccount(p.view)
		for _, acc := range a.accounts {
			q, ok := a.quotas[acc.ID]
			if !ok || (want != 0 && acc.ID != want) || !nearlyFull(&q) {
				continue
			}
			c := ui.Current()
			th := ui.Untrack(c.Theme)
			addr := accountAddr(acc)
			ui.Column().Style(style.Width(style.Fill), style.Padding(th.Space(2), th.Space(2), 0, th.Space(2))).Children(func() {
				kit.TitledAlert(kit.ToneWarning, i18n.T("mail.quota.full"), i18n.Tf("mail.quota.full.desc", addr, quotaText(q.Used, q.Limit)), func() {
					ui.Column().Style(style.Gap(th.Space(1)), style.Align(style.Stretch)).Children(func() {
						kit.Button(i18n.T("mail.quota.full.wit"), kit.ButtonOpts{Variant: kit.Outline, Size: kit.SizeSm}).OnClick(func() {
							defer live.Bump()
							a.askWit(i18n.Tf("mail.quota.full.ask", addr))
						})
						kit.Button(pageName("storage"), kit.ButtonOpts{Variant: kit.Ghost, Size: kit.SizeSm}).OnClick(func() {
							defer live.Bump()
							a.navigate(Route{Page: PageSettings, Settings: storageRoute(acc.ID)})
						})
					})
				})
			})
			return
		}
	})
}
