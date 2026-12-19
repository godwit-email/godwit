package coretest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/internal/testmail"
	"github.com/godwit-email/godwit/core/internal/testoauth"
)

// AddOutlookIMAP adds email as an Outlook account receiving over a fake IMAP
// server, signed in with OAuth at a fake sign-in server whose grant allows
// Microsoft Graph, and makes a fake Graph server the provider's Graph slot,
// all until t ends, for core.Service.SwitchToGraph. It returns the sign-in
// server's token URL and the Graph server's API root.
func (e *Env) AddOutlookIMAP(t *testing.T, email string) (acc core.Account, tokenURL, graphURL string) {
	t.Helper()
	in, oa, g := e.outlookInput(t, email)
	core.SetGraphSlotForTest(t, in.Receiving)
	im := testmail.StartIMAP(t, testmail.WithXOAuth2Func(oa.ValidAccess))
	addr, _ := testmail.StartSMTP(t, testmail.WithXOAuth2Func(oa.ValidAccess))
	ih, ip := splitHostPort(t, im.Addr)
	sh, sp := splitHostPort(t, addr)
	in.Receiving = core.Server{Protocol: auth.IMAP, Host: ih, Port: ip, Security: core.SecurityNone}
	in.Sending = core.Server{Protocol: auth.SMTP, Host: sh, Port: sp, Security: core.SecurityNone}
	acc, err := e.Svc.AddAccount(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return acc, oa.TokenURL, g.URL()
}

// AddGraphPreviews interrupts a fake Graph sync after the first folder has
// committed its previews, before the background MIME pass can start.
func (e *Env) AddGraphPreviews(t *testing.T) (core.Account, []core.MessageSummary, *testmail.Graph, *testoauth.Server) {
	t.Helper()
	in, oa, srv := e.outlookInput(t, "alice@outlook.com")
	for _, folder := range []string{"INBOX", "Sent Items", "Drafts", "Archive", "Deleted Items", "Junk Email"} {
		for i := range 3 {
			srv.Deliver(folder, Msg("bob@example.com", in.Email, fmt.Sprintf("History %s %d", folder, i), "complete message"))
		}
	}
	acc, err := e.Svc.AddAccount(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var folders atomic.Int32
	srv.SetAfterFolderDelta(func(string) {
		if folders.Add(1) == 2 {
			cancel()
		}
	})
	if err := e.Svc.SyncNow(ctx, acc.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interrupted Graph sync, got %v", err)
	}
	srv.SetAfterFolderDelta(nil)
	list, err := e.Svc.Search(t.Context(), acc.ID, "History", 20)
	if err != nil || len(list) < 3 {
		t.Fatalf("expected at least three Graph previews, got %d: %v", len(list), err)
	}
	return acc, list, srv, oa
}

func (e *Env) outlookInput(t *testing.T, email string) (core.AccountInput, *testoauth.Server, *testmail.Graph) {
	t.Helper()
	oa := testoauth.Start(t)
	oa.GrantScope("openid email offline_access IMAP.AccessAsUser.All SMTP.Send Mail.ReadWrite Mail.Send")
	core.SetOAuthConfigForTest(t, func(provider string) (auth.OAuthConfig, error) {
		p, ok := auth.ByID(provider)
		if !ok || p.OAuth == nil {
			return auth.OAuthConfig{}, auth.ErrOAuthNotConfigured
		}
		cfg := oa.Config(append(slices.Clone(p.OAuth.Scopes), "offline_access")...)
		cfg.GraphSend, cfg.GraphRead = p.OAuth.GraphSend, p.OAuth.GraphRead
		return cfg, nil
	})
	g := testmail.StartGraph(t)
	g.SetTokenValidator(oa.ValidAccess)
	u, err := url.Parse(g.URL())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	slot := core.Server{Protocol: auth.Graph, Host: u.Hostname(), Port: port, Security: core.SecurityNone, Path: u.Path}
	flow, authURL, err := e.Svc.BeginOAuth(t.Context(), "outlook", email, core.OAuthClient{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.Svc.AwaitOAuth(t.Context(), flow)
		done <- err
	}()
	oa.Browse(t, authURL, email)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return core.AccountInput{Email: email, Provider: "outlook", OAuthFlowID: flow, Receiving: slot}, oa, g
}
