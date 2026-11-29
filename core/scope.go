package core

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/core/gateway"
	"github.com/godwit-email/godwit/core/store"
)

// MCPScope is the mcp role's access scope (ADR 0045), kept on this device.
// Unscoped, the mcp role reads every account; scoped, only the accounts
// listed, and none when the list is empty.
type MCPScope struct {
	Scoped   bool
	Accounts []MCPScopeAccount
}

// MCPScopeAccount is one account of the scope: the whole account, or only the
// mail in FolderIDs or carrying LabelIDs. A partial account with neither is
// no mail at all, and is not stored.
type MCPScopeAccount struct {
	AccountID           int64
	Whole               bool
	FolderIDs, LabelIDs []int64
}

func (s *Service) mcpScoped(ctx context.Context) (bool, error) {
	rows, err := s.db.Query(ctx, "SELECT 1 FROM meta WHERE key = 'mcp_scoped'")
	return err == nil && len(rows.Values) > 0, err
}

// MCPScope is the mcp role's access scope: accounts by ID, their folders and
// labels in the order set. Accounts, folders and labels deleted since are gone.
func (s *Service) MCPScope(ctx context.Context) (MCPScope, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return MCPScope{}, err
	}
	defer end()
	return s.mcpScope(ctx)
}

func (s *Service) mcpScope(ctx context.Context) (MCPScope, error) {
	scoped, err := s.mcpScoped(ctx)
	if err != nil {
		return MCPScope{}, err
	}
	sc := MCPScope{Scoped: scoped}
	rows, err := s.db.Query(ctx, "SELECT account_id, folder_id, label_id FROM mcp_scope ORDER BY account_id, rowid")
	if err != nil {
		return MCPScope{}, err
	}
	for _, r := range rows.Values {
		id := store.Int(r[0])
		if n := len(sc.Accounts); n == 0 || sc.Accounts[n-1].AccountID != id {
			sc.Accounts = append(sc.Accounts, MCPScopeAccount{AccountID: id})
		}
		a := &sc.Accounts[len(sc.Accounts)-1]
		switch {
		case r[1] != nil:
			a.FolderIDs = append(a.FolderIDs, store.Int(r[1]))
		case r[2] != nil:
			a.LabelIDs = append(a.LabelIDs, store.Int(r[2]))
		default:
			a.Whole = true
		}
	}
	return sc, nil
}

// SetMCPScope replaces the mcp role's access scope, switch and accounts in
// one transaction. The Local API's full role widening it (lifting the limit,
// or adding an account, a whole account, a folder or a label) writes an audit
// row in that transaction (ADR 0045); narrowing, and Godwit's interface, do not.
func (s *Service) SetMCPScope(ctx context.Context, sc MCPScope) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()
	stmts := []sqlite.Statement{{SQL: "DELETE FROM meta WHERE key = 'mcp_scoped'"}, {SQL: "DELETE FROM mcp_scope"}}
	if sc.Scoped {
		stmts = append(stmts, sqlite.Statement{SQL: "INSERT INTO meta(key, value) VALUES ('mcp_scoped', '1')"})
	}
	seen := map[int64]bool{}
	for _, a := range sc.Accounts {
		switch {
		case seen[a.AccountID]:
			return fmt.Errorf("account %d is in the MCP scope twice", a.AccountID)
		case a.Whole && len(a.FolderIDs)+len(a.LabelIDs) > 0:
			return fmt.Errorf("account %d is in the MCP scope whole, with folders or labels", a.AccountID)
		}
		seen[a.AccountID] = true
		row := func(folder, label any) {
			stmts = append(stmts, sqlite.Statement{SQL: "INSERT OR IGNORE INTO mcp_scope(account_id, folder_id, label_id) VALUES (?, ?, ?)", Args: []any{a.AccountID, folder, label}})
		}
		if a.Whole {
			row(nil, nil)
		}
		for _, f := range a.FolderIDs {
			row(f, nil)
		}
		for _, l := range a.LabelIDs {
			row(nil, l)
		}
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if e, ok := apiAudit(ctx, "SetMCPScope", 0); ok && e.Source != AuditUI {
		prev, err := s.mcpScope(ctx)
		if err != nil {
			return err
		}
		if prev.widenedBy(sc) {
			stmts = append(stmts, gateway.Audit(e, s.secrets.Redact))
		}
	}
	if _, err := s.db.Transaction(ctx, stmts); err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.SettingsChanged})
	return nil
}

// accessScope is the mcp role's scope for one call (ADR 0045), read from the
// database each time so a change applies to the next call; nil, no limit, for
// every other caller and while the user set none. Its predicates go into a
// method's own WHERE: what is outside the scope takes the same path as what
// does not exist. A scope it cannot read gives nothing.
type accessScope struct {
	whole string // the IDs of the accounts given whole, as an SQL list
}

func (s *Service) accessScope(ctx context.Context) *accessScope {
	if src, _ := ctx.Value(externalSourceKey{}).(string); src != AuditMCP || uiSessionFromContext(ctx) != nil {
		return nil
	}
	sc, err := s.mcpScope(ctx)
	if err != nil {
		slog.Default().Warn("could not read the MCP scope: the call sees no mail", "err", err)
		return &accessScope{}
	}
	if !sc.Scoped {
		return nil
	}
	var ids []string
	for _, a := range sc.Accounts {
		// shortcut: an account given in part (folders, labels) is outside every predicate, no mail at all, until #932 adds them.
		if a.Whole {
			ids = append(ids, strconv.FormatInt(a.AccountID, 10))
		}
	}
	return &accessScope{whole: strings.Join(ids, ",")}
}

// in is col IN the whole accounts; "1" for no limit.
func (sc *accessScope) in(col string) string {
	if sc == nil {
		return "1"
	}
	return col + " IN (" + sc.whole + ")" // SQLite takes an empty list: nothing
}

// accounts is the condition on an account ID column that the account is in the scope.
func (sc *accessScope) accounts(col string) string { return sc.in(col) }

// folders is the condition on folders alias f that the folder is in the scope.
func (sc *accessScope) folders(f string) string { return sc.in(f + ".account_id") }

// messages is the condition on messages alias m that the message is in the scope.
func (sc *accessScope) messages(m string) string { return sc.in(m + ".account_id") }

// threads is the condition on threads alias t that the conversation has mail in the scope.
func (sc *accessScope) threads(t string) string { return sc.in(t + ".account_id") }

// drafts is the condition on drafts alias d that the draft is in the scope.
func (sc *accessScope) drafts(d string) string { return sc.in(d + ".account_id") }

// books is the condition on address_books alias ab that its contacts are in
// the scope: only books bound to an account given whole, never a standalone one.
func (sc *accessScope) books(ab string) string { return sc.in(ab + ".account_id") }

// widenedBy says whether next lets the mcp role read anything prev does not.
func (prev MCPScope) widenedBy(next MCPScope) bool {
	if !prev.Scoped || !next.Scoped {
		return prev.Scoped && !next.Scoped
	}
	was := map[int64]MCPScopeAccount{}
	for _, a := range prev.Accounts {
		was[a.AccountID] = a
	}
	within := func(ids, of []int64) bool {
		return !slices.ContainsFunc(ids, func(id int64) bool { return !slices.Contains(of, id) })
	}
	for _, a := range next.Accounts {
		p, ok := was[a.AccountID]
		if !a.Whole && len(a.FolderIDs)+len(a.LabelIDs) == 0 || p.Whole {
			continue
		}
		if !ok || a.Whole || !within(a.FolderIDs, p.FolderIDs) || !within(a.LabelIDs, p.LabelIDs) {
			return true
		}
	}
	return false
}
