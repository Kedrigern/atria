package notes_test

import (
	"context"
	"testing"

	"atria/internal/core"
	"atria/internal/notes"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Jana and Martin use the same Atria, as the CLI does (it calls the note
// service directly). Martin does not see Jana's note in his tree, cannot find
// it by its title or ID, cannot read its content, and cannot delete it, not
// even with a hard delete. Jana still can (docs/architecture/permissions.md,
// section 3).
func TestNotesOfAnotherUserStayHiddenAndUndeletable(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	martin, err := users.CreateUser(ctx, db, "martin@atria.local", "Martin Profant", "heslo", core.RoleUser)
	require.NoError(t, err)

	note, err := notes.CreateNote(ctx, db, jana.ID, "Mlýnské účty", "/rodina/mlýn", "Dluh u kupce z Plzně: 40 zlatých.")
	require.NoError(t, err)
	own, err := notes.CreateNote(ctx, db, martin.ID, "Nákup osiva", "/statek", "Ječmen, oves.")
	require.NoError(t, err)

	tree, err := notes.ListNotes(ctx, db, martin.ID)
	require.NoError(t, err)
	require.Len(t, tree, 1, "Martin's tree holds only his own note")
	assert.Equal(t, own.ID, tree[0].ID)

	for _, identifier := range []string{"Mlýnské účty", note.ID.String()} {
		found, err := notes.FindNotes(ctx, db, martin.ID, identifier, true)
		require.NoError(t, err)
		assert.Empty(t, found, "Martin cannot find Jana's note by %q", identifier)
	}

	_, err = notes.GetNoteContent(ctx, db, martin.ID, note.ID)
	assert.Error(t, err, "Martin cannot read the content of Jana's note")
	_, err = notes.GetNote(ctx, db, note.ID, martin.ID)
	assert.Error(t, err, "Martin does not get the full view of Jana's note")

	assert.Error(t, notes.DeleteEntity(ctx, db, martin.ID, note.ID, true, false), "Martin cannot move Jana's note to the trash")
	assert.Error(t, notes.DeleteEntity(ctx, db, martin.ID, note.ID, true, true), "Martin cannot delete Jana's note for good")
	active, err := notes.FindNotes(ctx, db, jana.ID, note.ID.String(), false)
	require.NoError(t, err)
	assert.Len(t, active, 1, "Jana's note still exists and is not in the trash")

	require.NoError(t, notes.DeleteEntity(ctx, db, jana.ID, note.ID, false, false), "Jana can move her note to the trash")
	found, err := notes.FindNotes(ctx, db, jana.ID, note.ID.String(), true)
	require.NoError(t, err)
	assert.Len(t, found, 1, "Jana finds her note in the trash")
}
