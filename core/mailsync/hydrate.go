package mailsync

import (
	"context"
	"errors"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/core/mail"
	"github.com/godwit-email/godwit/core/store"
)

// Hydrate replaces a Graph backfill preview in place. A second download,
// deletion or change of server identity while fetching makes this a no-op.
func Hydrate(ctx context.Context, db *store.DB, id int64, serverID string, content *backend.Content) error {
	// Recheck on every write: a read before the transaction alone cannot
	// protect a concurrent download, including its attachment rows.
	const pending = `SELECT g.message_id FROM graph_pending g JOIN messages m ON m.id = g.message_id
		WHERE g.message_id = ? AND m.server_id = ?`
	key := []any{id, serverID}
	rows, err := db.Query(ctx, `SELECT account_id, (SELECT f.role FROM message_locations l JOIN folders f ON f.id = l.folder_id
		WHERE l.message_id = messages.id AND l.shown ORDER BY f.role = 'drafts' DESC, f.role = 'inbox' DESC LIMIT 1)
		FROM messages WHERE id = (`+pending+`)`, key...)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	if content == nil || content.Preview != nil || content.Structure == nil && len(content.Raw) == 0 {
		return errors.New("mailsync: hydration requires message content")
	}
	role := store.Str(rows.Values[0][1])
	var selves []string
	if role == "sent" {
		a, err := loadAccount(ctx, db, store.Int(rows.Values[0][0]))
		if err != nil {
			return err
		}
		selves = a.selves
	}
	p := toParsed(content)
	fields, _ := messageFields(selves, role, p, content, false)
	// messages_au and message_bodies_au refresh FTS. Update the headers
	// first, so the potentially large body is indexed only once.
	stmts := []sqlite.Statement{{
		SQL:  `UPDATE messages SET (` + messageColumns + `) = (` + marks(len(fields)) + `) WHERE id = (` + pending + `)`,
		Args: append(fields, key...),
	}, {
		SQL:  `UPDATE message_bodies SET (body_text, body_html) = (?, ?) WHERE message_id = (` + pending + `)`,
		Args: append([]any{p.Text, nullable(p.HTML)}, key...),
	}, {
		SQL:  `UPDATE message_locations SET date = ? WHERE message_id = (` + pending + `)`,
		Args: append([]any{p.Date.Unix()}, key...),
	}, {
		SQL: `UPDATE threads SET last_date = (SELECT max(date) FROM messages WHERE thread_id = threads.id)
			WHERE id = (SELECT thread_id FROM messages WHERE id = (` + pending + `))`,
		Args: key,
	}, {
		SQL: `DELETE FROM attachments WHERE message_id = (` + pending + `)`, Args: key,
	}}
	stmts = append(stmts, messageParts(sqlite.Statement{SQL: pending, Args: key}, p)...)
	// Preserve the preview's thread and any existing conversations; add
	// newly learned references for future imports.
	ids, _ := mail.ThreadKeys(p)
	for _, ref := range ids {
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT OR IGNORE INTO thread_refs(account_id, message_id_hdr, thread_id)
				SELECT account_id, ?, thread_id FROM messages WHERE id = (` + pending + `)`,
			Args: append([]any{ref}, key...),
		})
	}
	stmts = append(stmts, sqlite.Statement{SQL: `DELETE FROM graph_pending WHERE message_id = (` + pending + `)`, Args: key})
	_, err = db.Transaction(ctx, stmts)
	return err
}
