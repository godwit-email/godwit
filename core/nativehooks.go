package core

// Events for native plugins (issue #1008): message.received,
// message.junked and message.unjunked, on the same cursor on events_log as a script plugin's hooks
// (hooks.go), each event a call of the plugin's method of the same name,
// with the full original message lent as a read-only file for the call.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/core/plugins"
	"github.com/godwit-email/godwit/core/store"
)

// startNativeHooks starts rp's dispatcher if its manifest declares events.
// The caller holds pluginsMu; as startHooks, Close cancels and waits for it,
// and stopPlugin cancels it without waiting.
func (s *Service) startNativeHooks(ctx context.Context, rp *runningPlugin) error {
	if len(rp.row.m.Events) == 0 {
		return nil
	}
	name := rp.row.m.Name
	if err := s.subscribeCursor(ctx, pluginCursor(name, rp.row.m.Events...)); err != nil {
		return err
	}
	hctx, end, err := s.begin(context.Background(), 0)
	if err != nil {
		return nil // closing: nothing to deliver to
	}
	hctx, rp.stopHooks = context.WithCancel(hctx)
	wake, unwake := s.addWake()
	go func() {
		defer end()
		defer unwake()
		s.dispatchNative(hctx, rp, wake)
		callPluginHook("hook.stopped", name)
	}()
	return nil
}

// dispatchNative delivers the plugin's events until ctx ends. A failure of
// the plugin (a crash, a timeout, a broken answer) counts towards disabling
// it; an error envelope does not (ADR 0015): a retryable one is tried again
// after hookBackoff, any other is logged and the event skipped, for the
// plugin has answered it. A failure of Godwit's own, such as the original
// not downloading while offline, is tried again and never counts.
func (s *Service) dispatchNative(ctx context.Context, rp *runningPlugin, wake <-chan struct{}) {
	name := rp.row.m.Name
	holdsMail := func(ctx context.Context) error { return s.markHoldsMail(ctx, name) }
	s.consume(ctx, pluginCursor(name, rp.row.m.Events...), wake, holdsMail, func(ctx context.Context, ev hookEvent) error {
		key := name + ":" + strconv.FormatInt(ev.seq, 10)
		msg := map[string]any{"id": ev.messageID, "accountId": ev.accountID, "subject": ev.subject, "from": ev.from,
			"date": time.Unix(ev.date, 0).UTC().Format(time.RFC3339), "deleted": ev.deleted, "folderRoles": []string{}}
		req := map[string]any{"message": msg, "idempotencyKey": key}
		if ev.typ != plugins.EventReceived {
			req["source"] = ev.source
		}
		var raw string
		if !ev.deleted {
			roles, gone, err := s.nativeLend(ctx, name, ev.messageID, &raw)
			if ctx.Err() != nil {
				return errStopConsumer
			}
			if err != nil {
				return err
			}
			msg["deleted"], msg["folderRoles"] = gone, roles
			if !gone {
				req["rawPath"] = raw
			}
		}
		res, err := rp.native.CallThen(ctx, ev.typ, req, func() {
			if raw != "" {
				os.Chmod(raw, 0o600) // Windows removes no read-only file
				os.Remove(raw)
			}
		})
		var ne *plugins.NativeError
		switch {
		case ctx.Err() != nil || errors.Is(err, plugins.ErrClosed):
			return errStopConsumer // stopped: the event is delivered again by the next instance
		case errors.As(err, &ne) && ne.Retryable:
			return err
		case errors.As(err, &ne):
			slog.Warn("plugins: native plugin refused an event; skipped", "plugin", name, "event", key, "code", ne.Code, "err", ne.Message)
		case plugins.IsNativeFailure(err):
			s.pluginFailed(ctx, name, rp.gen)
			return err
		case err != nil:
			return err
		}
		acts, verr := parseVerdict(res)
		if verr == nil && len(acts) > 0 && ev.typ != plugins.EventReceived {
			verr = fmt.Errorf("%w: %s answers no actions", plugins.ErrNativeABI, ev.typ)
		}
		if verr != nil { // a broken answer: as a crash, it counts and the event comes again
			s.pluginFailed(ctx, name, rp.gen)
			return verr
		}
		s.pluginSucceeded(ctx, name, rp.gen)
		if err == nil && len(acts) > 0 && msg["deleted"] == false {
			if err := s.runPluginVerdict(ctx, name, ev.messageID, acts); err != nil {
				return err // the database's: delivered again, the run resumes from its saved actions
			}
		}
		if callPluginHook("hook.advance", name) != nil {
			return errStopConsumer // tests: a crash before the cursor moves
		}
		return nil
	})
}

// nativeRawDir holds the originals lent to native plugins, one folder per
// plugin; emptied at start (with rawOutDir).
func (s *Service) nativeRawDir(name string) string {
	return filepath.Join(s.rawOutDir(), "plugins", name)
}

// nativeLend writes the message's full original to a new read-only file for
// the plugin, its path in *path, and reads the roles of the folders it shows
// in. gone reports a message deleted (or no longer shown) meanwhile: then
// there is no file. The caller removes *path once the plugin is done.
func (s *Service) nativeLend(ctx context.Context, name string, msgID int64, path *string) (roles []string, gone bool, err error) {
	roles, ok, err := s.messageFolderRoles(ctx, msgID)
	if err != nil || !ok {
		return nil, !ok, err
	}
	data, err := s.GetRawMessage(ctx, msgID)
	if err != nil {
		if _, ok, err2 := s.messageFolderRoles(ctx, msgID); err2 == nil && !ok {
			return nil, true, nil // deleted while it downloaded
		}
		return nil, false, err
	}
	dir := s.nativeRawDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.CreateTemp(dir, "*.eml")
	if err != nil {
		return nil, false, err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(0o400) // the plugin's copy: it reads it, Godwit removes it
	}
	if err2 := f.Close(); err == nil {
		err = err2
	}
	if err != nil {
		os.Remove(f.Name())
		return nil, false, err
	}
	*path = f.Name()
	return roles, false, nil
}

// messageFolderRoles are the roles of the folders the message shows in (inbox,
// archive, junk, ...), each once; ok is false when it is gone or shows in none.
func (s *Service) messageFolderRoles(ctx context.Context, msgID int64) (roles []string, ok bool, err error) {
	rows, err := s.db.Query(ctx, `SELECT EXISTS (SELECT 1 FROM messages m WHERE m.id = ?1 AND `+shownFolder+` IS NOT NULL),
		(SELECT json_group_array(r) FROM (SELECT DISTINCT `+folderRoleSQL+` AS r FROM messages m
			JOIN message_locations l ON l.message_id = m.id AND l.shown JOIN folders f ON f.id = l.folder_id
			WHERE m.id = ?1) WHERE r != '')`, msgID)
	if err != nil || len(rows.Values) == 0 || store.Int(rows.Values[0][0]) == 0 {
		return nil, false, err
	}
	return append([]string{}, jsonList(store.Str(rows.Values[0][1]))...), true, nil
}

// pluginActions are the actions a native plugin's verdict may name: local
// ones an undo puts back (ruleUndoable), without block, which changes a
// setting, and star. Nothing a verdict does leaves the machine.
var pluginActions = []string{ActionLabel, ActionUnlabel, ActionRead, ActionArchive, ActionJunk, ActionTrash}

// maxVerdictActions caps a verdict; more is a broken answer.
const maxVerdictActions = 8

var verdictLabelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// parseVerdict reads a message.received result: nothing, {} or
// {"actions": [...]}, each action {"kind"} or, for label and unlabel,
// {"kind", "label": slug}. Anything else is an error.
func parseVerdict(res json.RawMessage) ([]RuleAction, error) {
	res = bytes.TrimSpace(res)
	if len(res) == 0 || string(res) == "null" {
		return nil, nil
	}
	var v struct {
		Actions []struct {
			Kind  string `json:"kind"`
			Label string `json:"label"`
		} `json:"actions"`
	}
	dec := json.NewDecoder(bytes.NewReader(res))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: message.received must answer {} or {\"actions\": [...]}: %v", plugins.ErrNativeABI, err)
	}
	if len(v.Actions) > maxVerdictActions {
		return nil, fmt.Errorf("%w: more than %d actions", plugins.ErrNativeABI, maxVerdictActions)
	}
	out := make([]RuleAction, 0, len(v.Actions))
	for _, a := range v.Actions {
		labeled := a.Kind == ActionLabel || a.Kind == ActionUnlabel
		switch {
		case !slices.Contains(pluginActions, a.Kind):
			return nil, fmt.Errorf("%w: action %q is not one of %v", plugins.ErrNativeABI, a.Kind, pluginActions)
		case labeled && !verdictLabelRE.MatchString(a.Label):
			return nil, fmt.Errorf("%w: %s needs a label slug", plugins.ErrNativeABI, a.Kind)
		case !labeled && a.Label != "":
			return nil, fmt.Errorf("%w: %s takes no label", plugins.ErrNativeABI, a.Kind)
		}
		out = append(out, RuleAction{Kind: a.Kind, Label: a.Label})
	}
	return out, nil
}

// runPluginVerdict applies a native plugin's verdict on new mail as a rule
// run does its actions: a run (plugin, not rule_id) written once per
// message before its actions, each result with what undo needs
// (UndoRuleRun), stopping at the first that fails. A verdict on a message
// that already has the plugin's run resumes that run's saved actions:
// delivered again, the plugin's new answer changes nothing.
func (s *Service) runPluginVerdict(ctx context.Context, plugin string, msgID int64, acts []RuleAction) error {
	s.ruleRunMu.Lock()
	defer s.ruleRunMu.Unlock()
	doc, err := json.Marshal(RuleDoc{Trigger: TriggerReceive, Actions: acts})
	if err != nil {
		return err
	}
	if _, err := s.db.Execute(ctx, `INSERT INTO rule_runs(plugin, message_id, trigger, state, at, doc) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(plugin, message_id) DO NOTHING`, plugin, msgID, TriggerReceive, RuleRunRunning, time.Now().Unix(), string(doc)); err != nil {
		return err
	}
	rows, err := s.db.Query(ctx, `SELECT id, state, (SELECT COALESCE(MAX(idx) + 1, 0) FROM rule_action_results WHERE run_id = rule_runs.id AND state = 'done'), doc
		FROM rule_runs WHERE plugin = ? AND message_id = ?`, plugin, msgID)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	runID, from := store.Int(rows.Values[0][0]), int(store.Int(rows.Values[0][2]))
	if store.Str(rows.Values[0][1]) != RuleRunRunning {
		return nil
	}
	var saved RuleDoc
	if err := json.Unmarshal([]byte(store.Str(rows.Values[0][3])), &saved); err != nil {
		return fmt.Errorf("plugin run %d: %w", runID, err)
	}
	state := RuleRunDone
	for i := from; i < len(saved.Actions); i++ {
		s.editMu.Lock() // the action reads the message and writes it, as an edit does
		failed, err := s.runAction(ctx, runID, saved.Actions, i, msgID)
		s.editMu.Unlock()
		if err != nil {
			return err
		}
		if failed {
			state = RuleRunFailed
			break
		}
	}
	if err := s.exec(ctx, sqlite.Statement{SQL: "UPDATE rule_runs SET state = ? WHERE id = ?", Args: []any{state, runID}}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.LabelsChanged})
	return nil
}
