package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/mail"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/imagefetch"
)

const quoteImageCountMax = 32
const quoteImageBytesMax = 2 << 20
const quoteImagesTotalMax = 10 << 20

// replyImageTimeout bounds waiting on uncached network fetches for optional
// quoted images in a reply, without cancelling the draft or skipping images
// already cached on disk.
var replyImageTimeout = 1500 * time.Millisecond

// draftQuote marks the attribution and original as read-only for Wit.
// The outer blockquote is styled away to avoid indenting the content twice.
func (s *Service) draftQuote(orig *mail.Parsed, format string, st Settings, keep map[string]bool) string {
	if format == FormatPlain && orig.Text != "" {
		text := *orig
		text.HTML = ""
		orig = &text
	}
	lang := cmp.Or(st.ReadingLanguage, st.UILanguage, s.opts.SystemLanguage)
	return `<blockquote data-godwit="quote" style="margin:0;padding:0;border:0">` + defuseRefs(mail.QuoteHTMLInWithCIDs(orig, lang, keep)) + `</blockquote>`
}

// restoreQuote puts the removed quote of reply d (as read at d.Revision)
// back, its images copied from the source (sent to account sourceAccount):
// all of it in one durable transaction, as d.Revision + 1, or nothing. Only
// the quote changes, even after switching senders or formats. Nothing
// changes once the draft changed meanwhile or was queued (ErrStaleDraft,
// even after it was taken back), or the source went; a restore that failed
// can be tried again.
func (s *Service) restoreQuote(ctx context.Context, d Draft, op *draftOp, sourceAccount int64) (Draft, error) {
	orig, err := s.sourceMessage(ctx, sourceAccount, d.SourceMessageID)
	if err != nil {
		return Draft{}, err
	}
	var keep map[string]bool
	var copies []draftCopy
	if d.Format != FormatPlain { // a plain reply would attach quoted images as ordinary files
		if keep, copies, err = s.collectQuoteImages(ctx, d, orig); err != nil {
			return Draft{}, err
		}
	}
	st, err := s.loadSettings(ctx)
	if err != nil {
		return Draft{}, err
	}
	staged, err := stageDraftCopies(ctx, s.draftDir(d.ID), copies)
	if err != nil {
		return Draft{}, err
	}
	defer func() { removeStagedFiles(staged) }() // the files no row took
	if draftCommitHook != nil {
		draftCommitHook("before", d.ID)
	}
	if err := s.commitQuote(ctx, d, op, s.draftQuote(orig, d.Format, st, keep), staged); err != nil {
		return Draft{}, err
	}
	if draftCommitHook != nil {
		draftCommitHook("after", d.ID)
	}
	// Restored: a caller gone meanwhile must not undo it, nor see it fail.
	out, err := s.GetDraft(context.WithoutCancel(ctx), d.ID)
	if err != nil {
		return Draft{}, fmt.Errorf("the quote of draft %d was restored but the draft could not be read: %w", d.ID, err)
	}
	// The window only adopts the quote. Giving it a concurrent editor's
	// revision would let its next save overwrite the unseen edit.
	if out.Revision != d.Revision+1 {
		return Draft{}, ErrStaleDraft
	}
	return out, nil
}

// commitQuote stores quote as the quote of draft d and lists staged, its
// images, as the draft's files, in one durable transaction, only while the
// draft is at d.Revision, writable, in the caller's scope and answering its
// source, still there and in the scope, and op is not revoked; else nothing
// changes. An image the draft has already, its file there, stays as it is;
// one whose file is missing is replaced. The staged files it lists are the
// draft's from then on (their paths cleared).
func (s *Service) commitQuote(ctx context.Context, d Draft, op *draftOp, quote string, staged []stagedDraftFile) error {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	if op.revoked {
		return ErrStaleDraft // queued since it was read, even if taken back since
	}
	var add []stagedDraftFile
	var added []int
	var gone []int64
	have := map[string]bool{}
	if len(staged) > 0 {
		cids := make([]string, len(staged))
		for i, f := range staged {
			cids[i] = f.cid
		}
		rows, err := s.db.Query(ctx, `SELECT id, cid, path FROM draft_attachments
			WHERE draft_id = ? AND cid IN (SELECT value FROM json_each(?))`, d.ID, encodeList(cids))
		if err != nil {
			return err
		}
		for _, r := range rows.Values {
			// Older writes could leave the CID row without its file.
			// An inaccessible file may still belong to the user.
			if path := store.Str(r[2]); path != "" {
				info, err := os.Stat(path)
				if err == nil && info.Mode().IsRegular() {
					have[store.Str(r[1])] = true
					continue
				}
				if err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			gone = append(gone, store.Int(r[0]))
		}
	}
	shows, err := s.draftCIDs(ctx, d.ID)
	if err != nil {
		return err
	}
	for i, f := range staged {
		if have[f.cid] {
			continue // the draft's own copy stays
		}
		add, added = append(add, f), append(added, i)
		shows[f.cid] = true
	}
	ed, _, sig := mail.SplitDraft(d.HTML)
	body := mail.SanitizeDraft(mail.JoinDraft(ed, quote, sig), shows) // stored safe, so every read of a draft is safe
	if d.Format == FormatPlain {
		body = plainDraft(body)
	}
	sc := s.accessScope(ctx)
	guard := `id = ? AND revision = ? AND NOT EXISTS (SELECT 1 FROM outbox WHERE draft_id = drafts.id) AND ` + sc.drafts("drafts") +
		` AND source_message_id = ? AND EXISTS (SELECT 1 FROM messages m WHERE m.id = drafts.source_message_id AND ` + sc.messages("m") + `)`
	args := []any{d.ID, d.Revision, d.SourceMessageID}
	var stmts []sqlite.Statement
	if len(gone) > 0 {
		ids, _ := json.Marshal(gone)
		stmts = append(stmts, sqlite.Statement{SQL: `DELETE FROM draft_attachments WHERE draft_id = ? AND id IN (SELECT value FROM json_each(?))
			AND EXISTS (SELECT 1 FROM drafts WHERE ` + guard + `)`, Args: append([]any{d.ID, string(ids)}, args...)})
	}
	update := len(stmts)
	stmts = append(stmts, sqlite.Statement{SQL: `UPDATE drafts SET body_html = ?, updated_at = ?, revision = revision + 1,
		from_program = MAX(from_program, ?) WHERE ` + guard, Args: append([]any{body, time.Now().Unix(), fromProgram(ctx)}, args...)})
	if len(add) > 0 {
		stmts = append(stmts, draftFilesStmt(d.ID, add, "changes() > 0")) // right after the update: only if it changed the draft
	}
	rs, err := s.db.DurableTransaction(ctx, stmts)
	if err != nil {
		return err
	}
	if rs[update].Changes == 0 {
		return s.quoteNotRestored(ctx, d)
	}
	for _, i := range added {
		staged[i].path = "" // the draft's now
	}
	s.programChanged(ctx, nil)
	s.draftChanged(context.WithoutCancel(ctx), d.ID)
	return nil
}

// quoteNotRestored is why commitQuote changed nothing in draft d: it is gone
// or out of the scope, it changed or is queued (ErrStaleDraft), or its
// source went. The caller holds editMu.
func (s *Service) quoteNotRestored(ctx context.Context, d Draft) error {
	rev, err := s.draftRevision(ctx, d.ID)
	if err != nil {
		return err
	}
	if rev != d.Revision {
		return ErrStaleDraft
	}
	if err := s.checkWritable(ctx, d.ID); err != nil {
		return err
	}
	return fmt.Errorf("message %d not found", d.SourceMessageID)
}

// collectQuoteImages reads the images the quote of reply or forward d can
// show from orig, its source, storing nothing: copies, each under the
// Content-ID the draft gives it (the same image once), and keep, those
// Content-IDs, which orig.HTML now shows in place of the source's (for
// draftQuote). Copying is best effort: an image that cannot be had stays out
// of the quote. nil keep: none to show, buildDraft's quote stays as it is.
func (s *Service) collectQuoteImages(ctx context.Context, d Draft, orig *mail.Parsed) (map[string]bool, []draftCopy, error) {
	if len(orig.HTML) > 2<<20 {
		return nil, nil, nil // too large to project: keep buildDraft's quote, which has no images
	}
	candidates := map[string]bool{}
	for _, id := range mail.CIDs(orig.HTML) {
		if id != "" {
			candidates[id] = true
		}
	}
	if len(candidates) == 0 {
		return nil, nil, nil
	}
	// The compose projection excludes references in scripts and disallowed elements.
	projected := mail.ProjectQuoteImages(orig.HTML, candidates)
	ids := mail.CIDs(projected)
	if len(ids) == 0 {
		return nil, nil, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id, content_id, size FROM attachments WHERE message_id = ? AND inline = 1 ORDER BY id`, d.SourceMessageID)
	if err != nil {
		return nil, nil, err
	}
	type source struct{ id, size int64 }
	sources := map[string]source{}
	ambiguous := map[string]bool{}
	for _, r := range rows.Values {
		id := strings.TrimSpace(strings.Trim(strings.TrimSpace(store.Str(r[1])), "<>"))
		if _, exists := sources[id]; exists {
			ambiguous[id] = true
		}
		sources[id] = source{store.Int(r[0]), store.Int(r[2])}
	}
	// The mcp role may reply but not download attachments (rpc/roles.go): for
	// it, only images already on this device are copied.
	src, _ := ctx.Value(externalSourceKey{}).(string)
	cacheOnly := src == AuditMCP && uiSessionFromContext(ctx) == nil
	// A sync may hold the account lock for minutes. Bound the total wait
	// for optional uncached reply images without cancelling the draft itself
	// or dropping images that are already cached on disk.
	fetchCtx := ctx
	if !cacheOnly && (d.Mode == "reply" || d.Mode == "reply_all") {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, replyImageTimeout)
		defer cancel()
	}
	fetcher := s.newAttachmentFetcher(fetchCtx)
	defer fetcher.close()
	fetcher.cacheOnly = cacheOnly
	// Once fetchCtx expires, still check and copy locally cached images on the
	// parent context without waiting on the account lock or touching the network.
	var cached *attachmentFetcher
	getCached := func(attID int64) (string, AttachmentInfo, error) {
		if cached == nil {
			cached = s.newAttachmentFetcher(ctx)
			cached.cacheOnly = true
		}
		return cached.get(attID)
	}
	defer func() {
		if cached != nil {
			cached.close()
		}
	}()
	remap := map[string]string{}
	tried := map[string]bool{}
	copied := map[string]bool{}
	var copies []draftCopy
	budget := imagefetch.NewBudget()
	total := 0
	for _, id := range ids {
		if tried[id] {
			continue
		}
		if len(tried) == quoteImageCountMax {
			break // the rest of the images stay out of the quote
		}
		tried[id] = true
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		src, ok := sources[id]
		if !ok || ambiguous[id] || src.size > quoteImageBytesMax {
			continue
		}
		var path string
		var info AttachmentInfo
		if fetchCtx.Err() != nil {
			path, info, err = getCached(src.id)
		} else {
			path, info, err = fetcher.get(src.id)
			if err != nil && fetchCtx.Err() != nil && ctx.Err() == nil {
				path, info, err = getCached(src.id)
			}
		}
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, nil, cerr
			}
			continue // offline, not on the server yet, or gone
		}
		data, ok := readQuoteImage(path)
		if !ok {
			continue
		}
		if total+len(data) > quoteImagesTotalMax {
			break // over the total: keep what is copied, leave the rest out
		}
		format, pixels, err := imagefetch.Config(data)
		if err == nil && format == "gif" {
			pixels, err = imagefetch.GIFPixels(data)
		}
		if err != nil || budget.TakeInline(int64(len(data)), pixels) != nil {
			continue
		}
		if format != "gif" {
			if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
				continue
			}
		}
		ct, clean, cid, err := inlineImage(data)
		if err != nil {
			continue
		}
		if !copied[cid] { // the same image under two Content-IDs is one file
			copied[cid] = true
			copies = append(copies, draftCopy{filename: info.Filename, contentType: ct, cid: cid, data: clean})
		}
		total += len(data)
		remap[id] = cid
	}
	orig.HTML = mail.ReplaceImages(projected, func(src string) string {
		if len(src) >= 4 && strings.EqualFold(src[:4], "cid:") {
			id := strings.TrimSpace(strings.Trim(strings.TrimSpace(src[4:]), "<>"))
			if cid := remap[id]; cid != "" {
				return "cid:" + cid
			}
		}
		return ""
	})
	keep := map[string]bool{}
	for _, cid := range remap {
		keep[cid] = true
	}
	return keep, copies, nil
}

// readQuoteImage reads a cached source image, false when unreadable or over quoteImageBytesMax.
func readQuoteImage(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, quoteImageBytesMax+1))
	return data, err == nil && len(data) <= quoteImageBytesMax
}
