package graph

import (
	"slices"
	"testing"

	"github.com/godwit-email/godwit/backend"
)

func TestSyncOrderByRole(t *testing.T) {
	refs := []backend.FolderRef{"trash", "z", "draft", "archive", "junk", "a", "sent", "in"}
	roles := map[backend.FolderRef]backend.Role{
		"trash": backend.RoleTrash, "junk": backend.RoleJunk, "archive": backend.RoleArchive,
		"sent": backend.RoleSent, "in": backend.RoleInbox, "draft": backend.RoleDrafts,
	}
	prioritizeFolders(refs, roles)
	if !slices.Equal(refs, []backend.FolderRef{"in", "sent", "draft", "z", "a", "archive", "junk", "trash"}) {
		t.Fatalf("unexpected sync order %v", refs)
	}
}
