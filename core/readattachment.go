package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	markitdown "github.com/godwit-email/markitdown-go"
	_ "github.com/godwit-email/markitdown-go/csv"
	_ "github.com/godwit-email/markitdown-go/docx"
	_ "github.com/godwit-email/markitdown-go/html"
	_ "github.com/godwit-email/markitdown-go/pdf"
	_ "github.com/godwit-email/markitdown-go/pptx"
	_ "github.com/godwit-email/markitdown-go/text"
	_ "github.com/godwit-email/markitdown-go/xls"
	_ "github.com/godwit-email/markitdown-go/xlsx"

	"github.com/godwit-email/godwit/core/ai"
	"github.com/godwit-email/godwit/core/store"
)

// attachmentRunes caps the text one read_attachment call shows the model,
// the same as one message body.
const attachmentRunes = 24000

// readAttachment is the read_attachment tool: the attachment's text (PDF,
// Office, CSV, HTML, plain text), fetched on demand and shown like a mail
// body, as untrusted content. No OCR and no archives: images and zips are unsupported.
func (s *Service) readAttachment(ctx context.Context, args json.RawMessage) (any, error) {
	var in idArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	runOf(ctx).scope.MarkReadMail()
	path, info, err := s.GetAttachment(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	res, err := extractAttachment(ctx, path, info, 4*attachmentRunes)
	if errors.Is(err, markitdown.ErrUnsupported) {
		return nil, fmt.Errorf("attachment %d (%s) is not a type whose text can be read", in.ID, info.ContentType)
	}
	if err != nil {
		return nil, err
	}
	text, cut := res.Text, res.Partial
	if utf8.RuneCountInString(text) > attachmentRunes {
		text, cut = string([]rune(text)[:attachmentRunes]), true
	}
	head := fmt.Sprintf("Attachment: %s (%s)\n\n", info.Filename, info.ContentType)
	block := ai.Untrusted(fmt.Sprintf("attachment:%d", in.ID), head+text, ai.InjectionQuote(head+text) != "")
	if cut {
		block += truncatedNote
	}
	return map[string]any{"attachment_id": in.ID, "text": block}, nil
}

// extractAttachment is the text of the attachment file at path, at most maxOut
// bytes: by its type, else (senders mislabel files) by its name, else as plain
// text when it is that. The file is the sender's: a parser that panics or
// outlasts ctx fails this call only.
func extractAttachment(ctx context.Context, path string, info AttachmentInfo, maxOut int) (markitdown.Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return markitdown.Result{}, err
	}
	type outcome struct {
		res markitdown.Result
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		var o outcome
		defer func() {
			if recover() != nil {
				o = outcome{err: markitdown.ErrCorrupt}
			}
			ch <- o
		}()
		try := func(mime string) bool {
			o.res, o.err = markitdown.Extract(ctx, markitdown.Request{R: bytes.NewReader(data), MIME: mime, Filename: info.Filename, MaxOut: maxOut})
			return !errors.Is(o.err, markitdown.ErrUnsupported)
		}
		if !try(info.ContentType) && !try("") && utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
			try("text/plain")
		}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return markitdown.Result{}, ctx.Err()
	}
}

// Failures of the two calls below that a program may be told.
var (
	ErrAttachmentNotFound = errors.New("attachment not found")
	ErrAttachmentNoText   = errors.New("not a type whose text can be read")
	ErrAttachmentCorrupt  = errors.New("the attachment is damaged or protected and cannot be read")
	ErrAttachmentBlocked  = errors.New("the attachment is a program, script or installer: only the user can save it, in Godwit")
)

const (
	attachmentPageRunes = 48000              // AttachmentText's text per call
	attachmentTimeout   = 2 * time.Minute    // download and extraction
	attachmentCopyAge   = 7 * 24 * time.Hour // SaveAttachmentCopy's files older than this go at the next copy or start
)

// AttachmentPage is a part of an attachment's text.
type AttachmentPage struct {
	Info       AttachmentInfo
	Text       string
	NextOffset int  // where the next part starts, in characters; 0 at the end
	Partial    bool // the file has more text than can be extracted
}

// programAttachment is attachment id for a program over the Local API,
// downloaded from the user's mail server first if needed. For the mcp role its
// message must be in the access scope (ADR 0045): one outside it answers as
// one that does not exist.
func (s *Service) programAttachment(ctx context.Context, id int64) (string, AttachmentInfo, error) {
	rows, err := s.db.Query(ctx, "SELECT 1 FROM attachments a JOIN messages m ON m.id = a.message_id WHERE a.id = ? AND "+s.accessScope(ctx).messages("m"), id)
	if err != nil {
		return "", AttachmentInfo{}, err
	}
	if len(rows.Values) == 0 {
		return "", AttachmentInfo{}, ErrAttachmentNotFound
	}
	return s.GetAttachment(ctx, id)
}

// AttachmentText reads an attachment's text (PDF, Word, Excel, PowerPoint,
// CSV, HTML, plain text) from character offset on, for a program over the
// Local API. No OCR and no archives. It changes nothing and gives no path.
func (s *Service) AttachmentText(ctx context.Context, attachmentID int64, offset int) (AttachmentPage, error) {
	ctx, cancel := context.WithTimeout(ctx, attachmentTimeout)
	defer cancel()
	path, info, err := s.programAttachment(ctx, attachmentID)
	if err != nil {
		return AttachmentPage{}, err
	}
	res, err := extractAttachment(ctx, path, info, markitdown.DefaultMaxOut)
	switch {
	case errors.Is(err, markitdown.ErrUnsupported):
		return AttachmentPage{}, ErrAttachmentNoText
	case errors.Is(err, markitdown.ErrTooLarge):
		return AttachmentPage{}, ErrTooLarge
	case errors.Is(err, markitdown.ErrCorrupt):
		return AttachmentPage{}, ErrAttachmentCorrupt
	case err != nil:
		return AttachmentPage{}, err
	}
	text := []rune(res.Text)
	start := min(max(offset, 0), len(text))
	end := min(start+attachmentPageRunes, len(text))
	p := AttachmentPage{Info: info, Text: string(text[start:end]), Partial: res.Partial}
	if end < len(text) {
		p.NextOffset = end
	}
	return p, nil
}

// AttachmentCopy is a file SaveAttachmentCopy wrote.
type AttachmentCopy struct {
	Info AttachmentInfo
	Path string
}

// attachmentCopies holds SaveAttachmentCopy's files, one directory per attachment.
func (s *Service) attachmentCopies() string { return filepath.Join(s.dataDir, "mcp-files") }

// SaveAttachmentCopy writes a copy of an attachment for a program over the
// Local API to work with, and returns its path. The caller chooses neither
// folder nor name: the file goes into Godwit's own folder under a safe name,
// readable by the user only, marked as from the internet, and is removed after
// attachmentCopyAge. A program, script or installer, by name or content, is
// refused. Each copy is in the audit log.
func (s *Service) SaveAttachmentCopy(ctx context.Context, attachmentID int64) (AttachmentCopy, error) {
	ctx, cancel := context.WithTimeout(ctx, attachmentTimeout)
	defer cancel()
	s.sweepAttachmentCopies(time.Now().Add(-attachmentCopyAge))
	src, info, err := s.programAttachment(ctx, attachmentID)
	if err != nil {
		return AttachmentCopy{}, err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return AttachmentCopy{}, err
	}
	name := info.Name()
	if runnable(name, data) {
		return AttachmentCopy{}, ErrAttachmentBlocked
	}
	ext := filepath.Ext(name)
	if len(ext) > 20 {
		ext = ""
	}
	name = shellSafe(capBytes(strings.TrimSuffix(name, ext), 150) + ext)
	dir, err := filepath.Abs(filepath.Join(s.attachmentCopies(), strconv.FormatInt(attachmentID, 10)))
	if err != nil {
		return AttachmentCopy{}, err
	}
	if err := s.auditAPI(ctx, "SaveAttachmentCopy", attachmentID); err != nil {
		return AttachmentCopy{}, err
	}
	// A fresh directory: a copy the program changed is replaced, a link it left is not followed.
	if err := os.RemoveAll(dir); err != nil {
		return AttachmentCopy{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return AttachmentCopy{}, err
	}
	path := filepath.Join(dir, name)
	if err := store.WriteFileAtomic(path, data); err != nil {
		return AttachmentCopy{}, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return AttachmentCopy{}, err
	}
	_ = markFromInternet(path) // best effort, as app.copyFile: a volume without the mark still gets the file
	return AttachmentCopy{Info: info, Path: path}, nil
}

// shellSafe replaces all but letters, digits and ._- in name: the program may
// put the path in a shell command, where the sender's quotes, $ or ; would run.
func shellSafe(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r) {
			return r
		}
		return '_'
	}, name)
}

// sweepAttachmentCopies removes the copies made before t.
func (s *Service) sweepAttachmentCopies(t time.Time) {
	dirs, err := os.ReadDir(s.attachmentCopies())
	if err != nil {
		return
	}
	for _, d := range dirs {
		var info fs.FileInfo
		if info, err = d.Info(); err == nil && info.ModTime().Before(t) {
			_ = os.RemoveAll(filepath.Join(s.attachmentCopies(), d.Name()))
		}
	}
}

// runnableExts are the names of files that a double click, a shell or an
// interpreter runs or installs.
var runnableExts = strings.Fields(`.action .apk .app .appimage .applescript .appref-ms .bash .bat .chm .cmd .com .command .cpl .csh .deb .dll .dmg
	.dylib .exe .fish .gadget .hta .img .inetloc .ins .inf .iso .jar .js .jse .jsx .ksh .lnk .mjs .mobileconfig .mpkg .msc .msi .msix .msp .mst
	.osax .php .pif .pkg .pl .prefpane .ps1 .psm1 .py .pyc .pyw .rb .reg .rpm .scpt .scptd .scr .sct .sh .so .terminal .tool .url .vb .vbe .vbs
	.vhd .vhdx .webloc .wsc .wsf .wsh .workflow .xpi .zsh`)

// runnableMagic is how a program's or script's content begins, whatever its name.
var runnableMagic = []string{"MZ", "#!", "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "xar!"}

func runnable(name string, data []byte) bool {
	return slices.Contains(runnableExts, strings.ToLower(filepath.Ext(name))) ||
		slices.ContainsFunc(runnableMagic, func(m string) bool { return bytes.HasPrefix(data, []byte(m)) })
}
