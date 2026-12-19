package app

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/coretest"
	"github.com/godwit-email/godwit/internal/i18n"
)

func TestReaderPrefetchedPreviewRetriesOnDemand(t *testing.T) {
	h, accs := mailHarness(t, []coretest.Option{coretest.WithoutAutoSync()}, "alice@example.com")
	for _, subject := range []string{"First", "Second"} {
		h.deliverOne(accs[0], coretest.Msg("bob@example.com", accs[0].Email, subject, "full content"))
	}
	p, r := h.app.mail, h.app.mail.reader
	h.waitMail("two messages", func() bool { return len(p.shown()) == 2 })
	rows := p.shown()
	next := rowRoute(rows[1])
	open, get := r.openThread, r.getMessage
	var downloads atomic.Int32
	r.openThread = func(ctx context.Context, tid, mid int64) (core.OpenedThread, error) {
		ot, err := open(ctx, tid, mid)
		if tid == next[0] {
			ot.Message.BodyPending, ot.Message.Truncated = true, true
			ot.Message.Text = "preview"
		}
		return ot, err
	}
	r.getMessage = func(ctx context.Context, id int64, remote bool) (core.Message, error) {
		m, err := get(ctx, id, remote)
		if m.ThreadID == next[0] && downloads.Add(1) == 1 {
			m.BodyPending, m.Truncated = true, true
			m.Text = "preview"
		}
		return m, err
	}
	p.open(rows, 0)
	h.until("first open painted", func() bool { b := r.bodies[r.newestID()]; return b != nil && b.shown })
	h.settleOpen()
	h.post(r.prefetch)
	h.until("cached preview", func() bool { pf := r.pre.opens[next]; return pf != nil && pf.ot != nil && pf.ot.Message.BodyPending })
	if downloads.Load() != 0 {
		t.Fatal("prefetch requested a full download")
	}
	p.open(rows, 1)
	notice := i18n.T("reader.body_pending")
	h.see(notice)
	id := r.newestID()
	h.seeBody(id)
	if downloads.Load() != 1 || r.bodies[id].msg.Text != "preview" || h.tt.HasText(i18n.T("reader.truncated")) {
		t.Fatal("expected the cached preview with a retry action")
	}
	h.click(i18n.T("common.retry"))
	h.until("complete body after retry", func() bool {
		b := r.bodies[id]
		return b != nil && b.ready && !b.msg.BodyPending && !h.tt.HasText(notice)
	})
	h.seeBody(id)
	if downloads.Load() != 2 {
		t.Fatalf("got %d requests, want one open and one retry", downloads.Load())
	}
}
