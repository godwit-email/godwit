package graph

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/godwit-email/godwit/backend"
	"github.com/godwit-email/godwit/backend/conn"
)

const mimeConcurrency = 4

type messagePage struct {
	folder   backend.FolderRef
	held     map[backend.MessageRef]bool
	known    map[string]bool
	changes  []backend.Change
	inWindow func(time.Time) (bool, error) // delta only; history is already filtered
	backfill bool
	partial  func(backend.Page) error // first delta round only
}

type mimeDownload struct {
	received time.Time
	ready    chan struct{}
	raw      []byte
	err      error
}

// Hydration (no ready channel) can retain an individually refused ID in
// the queue while storing its siblings. A delta must instead stop before
// committing its cursor on any refusal except a disappeared message.
func (j *mimeDownload) complete() bool {
	refusal, ok := j.err.(*ResponseError)
	return j.err == nil || ok && (j.ready == nil || refusal.Status == http.StatusNotFound)
}

// A wave owns the same account slot as ordinary Graph calls, including during
// backoff. Retry only throttled IDs, after the longest delay in the wave.
func (c *client) downloadMIME(ctx context.Context, jobs map[string]*mimeDownload) error {
	cr, err := c.cfg.Credentials(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	try := 0
	return conn.Serial(ctx, c.account(cr), c.cfg.Wait, func() error {
		var wg sync.WaitGroup
		for id, job := range jobs {
			if try > 0 && job.complete() {
				continue
			}
			wg.Go(func() {
				target := c.base + "/me/messages/" + url.PathEscape(id) + "/$value"
				job.raw, job.err = c.sendOnce(ctx, http.MethodGet, target, "", nil, cr)
				if job.complete() {
					if job.ready != nil {
						close(job.ready)
					}
				} else if _, retry := conn.BackOff(job.err, try); !retry {
					cancel(job.err)
				}
			})
		}
		wg.Wait()
		if err := context.Cause(ctx); err != nil {
			return err
		}
		var delay time.Duration
		for _, job := range jobs {
			if d, retry := conn.BackOff(job.err, try); retry {
				delay = max(delay, d)
			}
		}
		try++
		if delay > 0 {
			return &conn.BusyError{BackOff: delay}
		}
		return nil
	})
}

// FetchBodies fills previews by ImmutableId, omitting 404s. An individual
// refusal returns a partial map and an error; a failed wave returns nil.
func (r *Receiver) FetchBodies(ctx context.Context, ids []string, req backend.SyncRequest) (map[string]*backend.Content, error) {
	var refusal error
	out := make(map[string]*backend.Content, len(ids))
	for chunk := range slices.Chunk(ids, mimeConcurrency) {
		jobs := make(map[string]*mimeDownload, len(chunk))
		for _, id := range chunk {
			jobs[id] = &mimeDownload{}
		}
		if err := r.c.downloadMIME(ctx, jobs); err != nil {
			return nil, err
		}
		for _, id := range chunk {
			job := jobs[id]
			if isStatus(job.err, http.StatusNotFound) {
				continue
			}
			if job.err != nil {
				refusal = job.err
				continue
			}
			out[id] = messageContent(job.raw, time.Time{}, req)
		}
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return out, refusal
}

// Keep at most four raw messages resident. Only HTTP runs concurrently:
// flag lookups, TextParts, and commits stay on the sync goroutine in page order.
func (r *Receiver) importMessages(ctx context.Context, req backend.SyncRequest, messages []graphMessage, page *messagePage) error {
	if page.known == nil {
		page.known = make(map[string]bool)
	}
	var timer *time.Timer
	if page.partial != nil {
		timer = time.NewTimer(2 * time.Second)
		defer timer.Stop()
	}
	for chunk := range slices.Chunk(messages, mimeConcurrency) {
		jobs := make(map[string]*mimeDownload)
		var pending []backend.MessageAppeared
		for _, m := range chunk {
			if err := ctx.Err(); err != nil {
				return err
			}
			loc := backend.Location{Folder: page.folder, Ref: backend.MessageRef(m.ID), ServerID: m.ID}
			flags := m.flags()
			if page.inWindow != nil {
				full, ok, err := r.fullFlags(ctx, m)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				flags = full
				if !page.held[loc.Ref] {
					in, err := page.inWindow(m.ReceivedDateTime)
					if err != nil {
						return err
					}
					if !in && !page.known[m.ID] && jobs[m.ID] == nil {
						continue
					}
				}
			} else if page.held[loc.Ref] {
				continue
			}
			msg := backend.MessageAppeared{Location: loc, Flags: flags, Backfill: page.backfill}
			if !page.held[loc.Ref] && !page.known[m.ID] && jobs[m.ID] == nil {
				if req.PreviewFirst && page.backfill && req.Older == 0 {
					msg.Content = m.previewContent()
				}
				if msg.Content != nil {
					page.known[m.ID] = true
				} else {
					jobs[m.ID] = &mimeDownload{received: m.ReceivedDateTime, ready: make(chan struct{})}
				}
			}
			pending = append(pending, msg)
		}
		if err := r.consumeMIME(ctx, req, page, pending, jobs, timer); err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}

func (r *Receiver) consumeMIME(ctx context.Context, req backend.SyncRequest, page *messagePage, pending []backend.MessageAppeared, jobs map[string]*mimeDownload, timer *time.Timer) error {
	ctx, cancel := context.WithCancelCause(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(nil); wg.Wait() }()
	if len(jobs) > 0 {
		wg.Go(func() {
			if err := r.c.downloadMIME(ctx, jobs); err != nil {
				cancel(err)
			}
		})
	}
	for _, msg := range pending {
		loc := msg.Location
		if page.held[loc.Ref] {
			page.changes = append(page.changes, backend.FlagsChanged{Location: loc, Flags: msg.Flags})
			continue
		}
		if job := jobs[loc.ServerID]; job != nil && !page.known[loc.ServerID] {
			if err := page.await(ctx, job.ready, timer); err != nil {
				return err
			}
			if isStatus(job.err, http.StatusNotFound) {
				continue
			}
			msg.Content = messageContent(job.raw, job.received, req)
			page.known[loc.ServerID] = true
		}
		page.changes = append(page.changes, msg)
	}
	return context.Cause(ctx)
}

// While waiting for the next ID in order, persist the completed prefix of a
// slow initial import. Only syncFolder's final page advances the cursor.
func (page *messagePage) await(ctx context.Context, ready <-chan struct{}, timer *time.Timer) error {
	var tick <-chan time.Time
	if timer != nil && len(page.changes) > 0 {
		tick = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ready:
			return context.Cause(ctx)
		case <-tick:
			if err := page.partial(backend.Page{Changes: page.changes}); err != nil {
				return err
			}
			page.changes = nil
			timer.Reset(2 * time.Second)
			tick = nil // nothing else to flush until this download completes
		}
	}
}
