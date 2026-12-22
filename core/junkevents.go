package core

// message.junked and message.unjunked (issue #1008): a message moved into
// the account's Junk, or out of it to any folder but Trash, logged in
// events_log in the move's own transaction, so a plugin that learns from
// the user's corrections (a spam filter) hears of them. move writes them; a
// rule's or a plugin verdict's move does not go through move, so a filter
// never learns from its own verdicts. Undoing a run's junk action writes
// message.unjunked: taking the message back is the user's correction; undoing
// another of its actions writes none. Undoing an archive out of Junk (the
// list's undo) writes message.junked, taking back its message.unjunked.

import (
	"context"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/mailsync"
	"github.com/godwit-email/godwit/core/plugins"
)

// Who moved, as message.junked and message.unjunked say it (source).
const (
	MoveByUser   = "manual" // a click in Godwit's own interface
	MoveByWit    = "wit"    // a batch the user approved in a Wit chat
	MoveByPlugin = "plugin" // a script plugin's ctx.mail.move
)

type moveSourceKey struct{}

// withMoveSource marks the moves made under ctx as source's.
func withMoveSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, moveSourceKey{}, source)
}

// moveSource is who makes a move under ctx: a source set by withMoveSource,
// else a script plugin's call, a Local API or MCP caller (AuditLocalAPI,
// AuditMCP) or the interface (MoveByUser); "" for Godwit's own.
func moveSource(ctx context.Context) string {
	if src, _ := ctx.Value(moveSourceKey{}).(string); src != "" {
		return src
	}
	if ctx.Value(pluginCallKey{}) != nil {
		return MoveByPlugin
	}
	if src, _ := ctx.Value(externalSourceKey{}).(string); src != "" {
		return src
	}
	if uiSessionFromContext(ctx) != nil {
		return MoveByUser
	}
	return ""
}

// junkEvents are the events of moving the messages to folderID: junked for
// one not in Junk going there, unjunked for one in Junk going anywhere but
// Trash. None on an account without a Junk folder.
func (s *Service) junkEvents(ctx context.Context, accountID int64, ts []target, folderID int64) ([]sqlite.Statement, error) {
	junk, _, err := mailsync.RoleFolder(ctx, s.db, accountID, "junk")
	if err != nil || junk == 0 {
		return nil, err
	}
	trash, _, err := mailsync.RoleFolder(ctx, s.db, accountID, "trash")
	if err != nil {
		return nil, err
	}
	var source any // NULL: Godwit's own
	if src := moveSource(ctx); src != "" {
		source = src
	}
	var stmts []sqlite.Statement
	for _, t := range ts {
		inJunk := t.folder == junk
		for _, at := range t.in {
			inJunk = inJunk || at.folder == junk
		}
		typ := ""
		switch {
		case folderID == junk && !inJunk:
			typ = plugins.EventJunked
		case inJunk && folderID != junk && (trash == 0 || folderID != trash):
			typ = plugins.EventUnjunked
		default:
			continue
		}
		stmts = append(stmts, sqlite.Statement{SQL: `INSERT INTO events_log(type, account_id, message_id, subject, from_addr, msg_date, source, created_at)
			SELECT ?, account_id, id, subject, from_addr, date, ?, unixepoch() FROM messages WHERE id = ?`, Args: []any{typ, source, t.id}})
	}
	return stmts, nil
}
