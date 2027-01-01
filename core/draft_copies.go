package core

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/store"
)

// draftCopy is a file a draft takes from the mail it answers or forwards,
// read before any row lists it: an image its quote shows (cid, data), or an
// attachment it forwards, copied from src, the fetched attachment's cached
// file.
type draftCopy struct {
	filename, contentType, cid string
	data                       []byte
	src                        string
}

// stageDraftCopies stores copies in dir (stageDraftCopy), in order. On an
// error the ones already stored are removed and nothing is returned.
func stageDraftCopies(ctx context.Context, dir string, copies []draftCopy) ([]stagedDraftFile, error) {
	staged := make([]stagedDraftFile, 0, len(copies))
	for _, c := range copies {
		if err := ctx.Err(); err != nil {
			removeStagedFiles(staged)
			return nil, err
		}
		f, err := stageDraftCopy(filepath.Join(dir, "c-"+rand.Text()), c)
		if err != nil {
			removeStagedFiles(staged)
			return nil, err
		}
		staged = append(staged, f)
	}
	return staged, nil
}

// stageDraftCopy stores c at a new path of its own, durably (the
// file, its name and any directory made for it) before a row lists it, so
// a listed file survives a crash. The name never starts with .tmp-, which
// CleanOrphans removes even when listed; an unlisted file is an orphan the
// next start removes. A variable so tests can make a write fail.
var stageDraftCopy = func(path string, c draftCopy) (stagedDraftFile, error) {
	f := stagedDraftFile{filename: c.filename, contentType: c.contentType, cid: c.cid, path: path}
	var err error
	if c.src == "" {
		f.size = len(c.data)
		err = store.WriteFileAtomic(f.path, c.data)
	} else {
		f.size, err = copyFileAtomic(f.path, c.src)
	}
	if err != nil {
		os.Remove(f.path) // the path is this copy's alone
		return stagedDraftFile{}, err
	}
	return f, nil
}

// copyFileAtomic copies src to path as store.WriteFileAtomic writes, a piece
// at a time; more than attachLimit is ErrTooLarge.
func copyFileAtomic(path, src string) (int, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp, err := store.CreateTemp(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(tmp, io.LimitReader(in, attachLimit+1))
	if err == nil && n > attachLimit {
		err = ErrTooLarge
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = store.CommitTemp(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return 0, err
	}
	return int(n), nil
}

// draftFilesStmt lists files as draft id's attachments, in order, in one
// statement that inserts them all only where cond (SQL, with args) holds.
func draftFilesStmt(id int64, files []stagedDraftFile, cond string, args ...any) sqlite.Statement {
	type row struct {
		Filename    string `json:"f"`
		ContentType string `json:"t"`
		Size        int    `json:"s"`
		CID         string `json:"c"`
		Path        string `json:"p"`
	}
	rows := make([]row, len(files))
	for i, f := range files {
		rows[i] = row{f.filename, f.contentType, f.size, f.cid, f.path}
	}
	b, _ := json.Marshal(rows)
	return sqlite.Statement{SQL: `INSERT INTO draft_attachments(draft_id, filename, content_type, size, cid, path)
		SELECT ?, j.value ->> '$.f', j.value ->> '$.t', j.value ->> '$.s', NULLIF(j.value ->> '$.c', ''), j.value ->> '$.p'
		FROM json_each(?) j WHERE ` + cond + ` ORDER BY j.key`, Args: append([]any{id, string(b)}, args...)}
}

// reserveDraftID takes the next draft ID before the draft has a row:
// AUTOINCREMENT never gives it out again, so NewDraft can store the files
// the draft takes in its directory first, and list the draft only once it
// is whole. An ID left unused is a gap.
func (s *Service) reserveDraftID(ctx context.Context) (int64, error) {
	if _, err := s.db.Execute(ctx, `INSERT INTO sqlite_sequence(name, seq) SELECT 'drafts', COALESCE((SELECT max(id) FROM drafts), 0)
		WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'drafts')`); err != nil {
		return 0, err
	}
	rows, err := s.db.Query(ctx, `UPDATE sqlite_sequence SET seq = max(seq, COALESCE((SELECT max(id) FROM drafts), 0)) + 1
		WHERE name = 'drafts' RETURNING seq`)
	if err != nil {
		return 0, err
	}
	if len(rows.Values) != 1 {
		return 0, errors.New("no draft ID to reserve")
	}
	return store.Int(rows.Values[0][0]), nil
}

// draftOp is a quote restore in flight on a draft (restoreQuote). Queuing the
// draft revokes it: the draft the user takes back from the outbox is theirs
// again, and a restore that read it before it was queued never writes it.
type draftOp struct{ revoked bool }

// beginDraftOp registers a restore of draft id. The caller holds editMu and
// has checked the draft is writable.
func (s *Service) beginDraftOp(id int64) *draftOp {
	if s.draftOps == nil {
		s.draftOps = map[int64]map[*draftOp]bool{}
	}
	if s.draftOps[id] == nil {
		s.draftOps[id] = map[*draftOp]bool{}
	}
	op := &draftOp{}
	s.draftOps[id][op] = true
	return op
}

// endDraftOp forgets op, a restore of draft id that ended.
func (s *Service) endDraftOp(id int64, op *draftOp) {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	delete(s.draftOps[id], op)
	if len(s.draftOps[id]) == 0 {
		delete(s.draftOps, id)
	}
}

// revokeDraftOps revokes the restores in flight of draft id, just queued.
// The caller holds editMu.
func (s *Service) revokeDraftOps(id int64) {
	for op := range s.draftOps[id] {
		op.revoked = true
	}
}

// draftCommitHook, when set, runs as NewDraft or a quote restore is about to
// take the locks to store what it prepared ("before") and once it has stored
// it ("after"), with the draft's ID and no lock held. Tests use it to change,
// queue or cancel at those points.
var draftCommitHook func(at string, draftID int64)
