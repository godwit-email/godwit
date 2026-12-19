package mailsync

import (
	netmail "net/mail"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/mail"
)

// appleRelayMail records that the message selected by source
// came through Apple's private relay (ADR 0058): its From is a relay address
// that stands for a sender. It stores the relay address, the sender it
// spells out with the sender's display name, the user's alias the mail
// names and whether the receiver's results show Apple's signature; core
// believes only verified rows. Other mail gets no statement.
func appleRelayMail(source sqlite.Statement, p *mail.Parsed) (sqlite.Statement, bool) {
	sender := mail.AppleRelaySender(p.From)
	if sender == "" {
		return sqlite.Statement{}, false
	}
	relay, name := mail.AddrKey(p.From), ""
	if a, err := netmail.ParseAddress(p.From); err == nil {
		name = strings.TrimSpace(a.Name)
	}
	return sqlite.Statement{
		SQL: `INSERT OR REPLACE INTO apple_relay_mail(message_id, relay, alias, sender_name, sender_email, verified)
			SELECT message_id, ?, ?, ?, ?, ? FROM (` + source.SQL + `)`,
		Args: append([]any{relay, mail.AppleRelayAlias(p.From, p.To, p.Cc), name, sender, mail.AppleRelayVerified(p.From, p.AuthenticationResults)}, source.Args...),
	}, true
}

// appleRelayVerify updates whether Apple's relay sent message id, once late
// authentication results arrive for it (refreshAuthenticationResults). It
// changes a row only when the mail has one.
func appleRelayVerify(id int64, from, authResults string) (sqlite.Statement, bool) {
	if !mail.IsAppleRelayReverse(from) {
		return sqlite.Statement{}, false
	}
	return sqlite.Statement{SQL: "UPDATE apple_relay_mail SET verified = ? WHERE message_id = ?",
		Args: []any{mail.AppleRelayVerified(from, authResults), id}}, true
}
