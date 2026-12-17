package core

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/core/mailsync"
	"github.com/godwit-email/godwit/core/store"
)

// Only Graph supports a second pass over historical messages. The pending
// marker survives a restart independently of the server's delta cursor.
type graphBodyReader interface {
	FetchBodies(context.Context, []string, backend.SyncRequest) (map[string]*backend.Content, error)
}

type graphBody struct {
	id, thread int64
	server     string
	date       time.Time
}

func pendingBody(row []any) graphBody {
	return graphBody{id: store.Int(row[0]), thread: store.Int(row[1]), server: store.Str(row[2]), date: time.Unix(store.Int(row[3]), 0)}
}

const graphPending = `SELECT m.id, m.thread_id, m.server_id, m.date, m.account_id
 FROM graph_pending p JOIN messages m ON m.id=p.message_id `

// Read a selected message ahead of queued batches, without waiting for the
// whole sync to relinquish the account lock. Graph serializes HTTP per account;
// Hydrate conditionally writes once even if a background batch raced this read.
func (s *Service) ensureGraphBody(ctx context.Context, id, sourceAccount int64, action string) error {
	// Like quote images, MCP draft sources must already be on this device.
	// sourceMessage rejects a still-pending preview after checking access.
	if src, _ := ctx.Value(externalSourceKey{}).(string); src == AuditMCP && uiSessionFromContext(ctx) == nil {
		return nil
	}
	rows, err := s.db.Query(ctx, graphPending+`WHERE m.id=? AND (? = 0 OR m.account_id=?)`, id, sourceAccount, sourceAccount)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	row := rows.Values[0]
	accountID := store.Int(row[4])
	ctx, end, err := s.begin(ctx, accountID)
	if err != nil {
		return err
	}
	defer end()
	acc, err := s.account(ctx, accountID)
	if err != nil {
		return err
	}
	if acc.Receiving.Protocol != auth.Graph {
		return fmt.Errorf("message %d no longer belongs to a Graph mailbox", id)
	}
	if err := s.auditAPI(ctx, action, id, graphURL(acc.Receiving)); err != nil {
		return err
	}
	recv := newReceiver(acc.Receiving, acc.Email, func(ctx context.Context) (backend.Credentials, error) {
		cr, _, err := s.slotCredentials(ctx, acc, false, "")
		return cr, err
	})
	defer recv.Close()
	reader, ok := recv.(graphBodyReader)
	if !ok {
		return backend.ErrUnsupported
	}
	m := pendingBody(row)
	bodies, err := reader.FetchBodies(ctx, []string{m.server}, mailsync.ContentRequest())
	if err != nil {
		return err
	}
	body := bodies[m.server]
	if body == nil {
		return backend.ErrNotFound
	}
	body.Date = m.date
	if err := mailsync.Hydrate(ctx, s.db, id, m.server, body); err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.MessagesChanged, AccountID: accountID, MessageIDs: []int64{id}, ThreadIDs: []int64{m.thread}})
	return nil
}

// Bound each pass so queued sends, flag changes and incoming mail have a turn.
// A missing immutable ID stays pending until the next folder delta reconciles it.
func (s *Service) fillGraphBodies(ctx context.Context, accountID int64, reader graphBodyReader) (bool, error) {
	rows, err := s.db.Query(ctx, graphPending+`WHERE m.account_id=? AND m.server_id IS NOT NULL
 ORDER BY (SELECT CASE f.role WHEN 'inbox' THEN 0 WHEN 'sent' THEN 1 WHEN 'drafts' THEN 2 WHEN 'archive' THEN 4 WHEN 'junk' THEN 5 WHEN 'trash' THEN 6 ELSE 3 END
 FROM message_locations l JOIN folders f ON f.id=l.folder_id WHERE l.message_id=m.id AND l.shown=1 LIMIT 1), m.date DESC, m.id DESC`, accountID)
	if err != nil || len(rows.Values) == 0 {
		return false, err
	}
	start := time.Now()
	last := start
	changed := events.Event{Type: events.MessagesChanged, AccountID: accountID}
	publish := func() {
		if len(changed.MessageIDs) > 0 {
			s.bus.Publish(changed)
			changed.MessageIDs, changed.ThreadIDs = nil, nil
		}
	}
	defer publish()
	var refusal error
	processed := 0
	for batch := range slices.Chunk(rows.Values, 4) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if processed > 0 && s.opts.AutoSync {
			s.workersMu.Lock()
			w := s.workers[accountID]
			yield := w != nil && (len(w.wake) > 0 || time.Since(start) > 30*time.Second)
			s.workersMu.Unlock()
			if yield {
				return true, refusal
			}
		}
		ids := make([]string, len(batch))
		for i, r := range batch {
			ids[i] = store.Str(r[2])
		}
		bodies, err := reader.FetchBodies(ctx, ids, mailsync.ContentRequest())
		if err != nil {
			if bodies == nil { // transport, authentication or throttle failure
				return false, err
			}
			// An individual refusal must not block other messages on every pass.
			refusal = err
		}
		for _, r := range batch {
			m := pendingBody(r)
			body := bodies[m.server]
			if body == nil {
				continue
			}
			body.Date = m.date
			if err := mailsync.Hydrate(ctx, s.db, m.id, m.server, body); err != nil {
				return false, err
			}
			changed.MessageIDs = append(changed.MessageIDs, m.id)
			changed.ThreadIDs = append(changed.ThreadIDs, m.thread)
			processed++
		}
		if time.Since(last) >= 2*time.Second {
			publish()
			last = time.Now()
		}
	}
	return false, refusal
}
