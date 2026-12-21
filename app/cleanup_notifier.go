package app

import (
	"cmp"
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/godwit-email/godwit/core"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/i18n"
)

// CleanupNotifierService is what CleanupNotifier reads.
type CleanupNotifierService interface {
	CleanupBatches(ctx context.Context) ([]core.CleanupBatch, error)
	GetSettings(ctx context.Context) (core.Settings, error)
}

// CleanupNotifier posts a system notification for each batch of mail that
// Wit, an AI tool over MCP or a program deleted into the hold (ADR 0071):
// who, how much and when it is deleted for good, no mail content. Clicking
// it opens the cleanup record, where it is undone or released.
// shortcut: no 立即释放 button on it, as Notification carries no actions;
// add one when the platforms' notifications take actions.
type CleanupNotifier struct {
	svc   CleanupNotifierService
	sink  NotificationSink
	clock Clock
	lang  func() string
	logf  func(format string, args ...any)
	start time.Time // batches made before are not news

	mu       sync.Mutex
	notified map[int64]bool
	running  bool
	again    bool
}

// NewCleanupNotifier is a CleanupNotifier from now on.
func NewCleanupNotifier(svc CleanupNotifierService, sink NotificationSink, clock Clock, lang func() string, logf func(string, ...any)) *CleanupNotifier {
	if clock == nil {
		clock = realClock{}
	}
	if lang == nil {
		lang = i18n.Language
	}
	return &CleanupNotifier{svc: svc, sink: sink, clock: clock, lang: lang, logf: logf, start: clock.Now(), notified: map[int64]bool{}}
}

// HandleEvent reads the batches as the cleanup record changes, one read at
// a time: changes while it reads read again after.
func (n *CleanupNotifier) HandleEvent(ev events.Event) {
	if ev.Type != events.CleanupChanged {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running {
		n.again = true
		return
	}
	n.running = true
	go n.run()
}

func (n *CleanupNotifier) run() {
	for {
		n.check(context.Background())
		n.mu.Lock()
		if !n.again {
			n.running = false
			n.mu.Unlock()
			return
		}
		n.again = false
		n.mu.Unlock()
	}
}

// check notifies the held batches it has not yet.
func (n *CleanupNotifier) check(ctx context.Context) {
	if !n.sink.NotificationsSupported() {
		return
	}
	bs, err := n.svc.CleanupBatches(ctx)
	if err != nil {
		n.logf("notify: cleanup: %v", err)
		return
	}
	lang := n.lang()
	if st, err := n.svc.GetSettings(ctx); err == nil {
		lang = cmp.Or(st.UILanguage, lang)
	}
	lang = i18n.Match(lang)
	texts := i18n.In(lang)
	now := n.clock.Now()
	for _, b := range bs {
		if b.Action != core.CleanupDelete || b.Confirmed || b.Source == core.CleanupUI || b.Held == 0 || b.Created.Before(n.start) {
			continue
		}
		n.mu.Lock()
		seen := n.notified[b.ID]
		n.notified[b.ID] = true
		n.mu.Unlock()
		if seen {
			continue
		}
		who := texts.CleanupWhoMcp()
		switch b.Source {
		case core.CleanupWit:
			who = texts.CleanupWhoWit()
		case core.CleanupFull:
			who = texts.CleanupWhoFull()
		}
		body := texts.CleanupNotify(who, texts.MailMessageCount(b.Messages), formatBytes(b.Bytes), i18n.FormatDateIn(b.Due, now, lang))
		if err := n.sink.Notify(Notification{ID: cleanupNote + strconv.FormatInt(b.ID, 10), Title: "Godwit", Body: body}); err != nil {
			n.logf("notify: cleanup %d: %v", b.ID, err)
		}
	}
}
