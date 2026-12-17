package core

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/internal/testmail"
	"github.com/stretchr/testify/require"
)

func TestGraphAttachmentDuringSync(t *testing.T) {
	e := newOAuthEnv(t, false)
	setFor(t, &oauthConfig, func(string) (auth.OAuthConfig, error) {
		cfg := e.oa.Config("openid", "email", "offline_access", auth.GraphMailReadWrite, auth.GraphMailSend)
		cfg.GraphRead, cfg.GraphSend = auth.GraphMailReadWrite, auth.GraphMailSend
		return cfg, nil
	})
	e.oa.GrantScope("Mail.ReadWrite Mail.Send offline_access")
	srv := testmail.StartGraph(t)
	srv.SetTokenValidator(e.oa.ValidAccess)
	u, err := url.Parse(srv.URL())
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	const email = "alice@outlook.com"
	e.acc, err = e.s.AddAccount(bg, AccountInput{Email: email, Provider: "outlook", OAuthFlowID: e.signIn(t, email),
		Receiving: Server{Protocol: auth.Graph, Host: u.Hostname(), Port: port, Security: SecurityNone, Path: u.Path}})
	require.NoError(t, err)
	srv.Deliver("INBOX", []byte(withAttachments("file@example.com", "file", 1)))
	e.sync(t)
	id := e.rows(t, "SELECT id FROM attachments")[0][0].(int64)
	unlock, err := e.s.lockAccount(bg, e.acc.ID)
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	path, _, err := e.s.GetAttachment(ctx, id)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "%PDF-1.4\n", string(data))
}
