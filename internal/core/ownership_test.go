package core_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"atria/internal/attachments"
	"atria/internal/core"
	"atria/internal/links"
	"atria/internal/notes"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Read helpers take the owner and must not return another user's data even
// when given a valid ID.
func TestReadHelpersAreOwnerScoped(t *testing.T) {
	db, owner := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	t.Setenv("STORAGE_PATH", t.TempDir())

	other, err := users.CreateUser(ctx, db, "other@atria.local", "Other", "pass", core.RoleUser)
	require.NoError(t, err)

	note, err := notes.CreateNote(ctx, db, owner.ID, "Private", "/", "secret body")
	require.NoError(t, err)
	target, err := notes.CreateNote(ctx, db, owner.ID, "Target", "/", "x")
	require.NoError(t, err)
	foreign, err := notes.CreateNote(ctx, db, other.ID, "Foreign", "/", "y")
	require.NoError(t, err)

	require.NoError(t, core.AttachTagByTitle(ctx, db, owner.ID, note.ID, "secret"))
	require.NoError(t, links.AddLink(ctx, db, note.ID, target.ID, "user_defined"))
	// A cross-user link, as the old missing ownership check could create.
	_, err = db.Exec(`INSERT INTO rel_entity_links (source_id, target_id, context) VALUES ($1, $2, 'x')`, foreign.ID, note.ID)
	require.NoError(t, err)
	// And the other way: a link from the owner's note to the foreign note.
	_, err = db.Exec(`INSERT INTO rel_entity_links (source_id, target_id, context) VALUES ($1, $2, 'x')`, note.ID, foreign.ID)
	require.NoError(t, err)

	file := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(file, []byte("attachment"), 0o600))
	att, err := attachments.AddAttachment(ctx, db, owner.ID, file, "a.txt")
	require.NoError(t, err)
	require.NoError(t, attachments.LinkAttachment(ctx, db, note.ID, att.ID))

	t.Run("owner sees everything", func(t *testing.T) {
		content, err := notes.GetNoteContent(ctx, db, owner.ID, note.ID)
		require.NoError(t, err)
		assert.Equal(t, "secret body", content)

		tags, err := core.GetEntityTags(ctx, db, owner.ID, note.ID)
		require.NoError(t, err)
		assert.Len(t, tags, 1)

		tagged, err := core.GetTagEntities(ctx, db, owner.ID, "secret")
		require.NoError(t, err)
		assert.Len(t, tagged, 1, "the owner sees the note with the tag")

		out, in, err := links.GetEntityLinks(ctx, db, owner.ID, note.ID)
		require.NoError(t, err)
		require.Len(t, out, 1, "the link to the foreign note must not reveal its title")
		assert.Equal(t, target.ID, out[0].ID, "the link to the owner's own note stays")
		assert.Empty(t, in, "the foreign user's link must not reveal their note title")

		atts, err := attachments.GetEntityAttachments(ctx, db, owner.ID, note.ID)
		require.NoError(t, err)
		assert.Len(t, atts, 1)
	})

	t.Run("other user sees nothing", func(t *testing.T) {
		_, err := notes.GetNoteContent(ctx, db, other.ID, note.ID)
		assert.Error(t, err)

		tags, err := core.GetEntityTags(ctx, db, other.ID, note.ID)
		require.NoError(t, err)
		assert.Empty(t, tags)

		all, err := core.ListTags(ctx, db, other.ID)
		require.NoError(t, err)
		assert.Empty(t, all, "the tag list of the other user does not show the owner's tag")
		_, err = core.FindTagByName(ctx, db, other.ID, "secret")
		assert.ErrorIs(t, err, sql.ErrNoRows, "the other user cannot find the owner's tag by name")
		tagged, err := core.GetTagEntities(ctx, db, other.ID, "secret")
		require.NoError(t, err)
		assert.Empty(t, tagged, "the other user does not see the entities with the owner's tag")

		out, in, err := links.GetEntityLinks(ctx, db, other.ID, note.ID)
		require.NoError(t, err)
		assert.Empty(t, out)
		assert.Empty(t, in)

		atts, err := attachments.GetEntityAttachments(ctx, db, other.ID, note.ID)
		require.NoError(t, err)
		assert.Empty(t, atts)

		list, err := attachments.ListAttachments(ctx, db, other.ID)
		require.NoError(t, err)
		assert.Empty(t, list, "the attachment list of the other user does not show the owner's file")

		for _, identifier := range []string{att.ID.String(), "a.txt"} {
			found, err := attachments.FindAttachments(ctx, db, other.ID, identifier)
			require.NoError(t, err)
			assert.Empty(t, found, "the other user cannot find the owner's attachment by %q", identifier)
		}
	})

	t.Run("other user resolves only own entities and folders", func(t *testing.T) {
		for _, identifier := range []string{note.ID.String(), "Private"} {
			found, err := core.FindEntities(ctx, db, other.ID, "", identifier, true)
			require.NoError(t, err)
			assert.Empty(t, found, "the other user cannot resolve the owner's note by %q", identifier)
		}
		found, err := core.FindEntities(ctx, db, owner.ID, core.TypeNote, "Private", false)
		require.NoError(t, err)
		assert.Len(t, found, 1, "the owner resolves the note by its title")

		// A note visible to users can be read by the other user, but not
		// resolved: the callers of FindEntities change what they resolve.
		shared, err := notes.CreateNote(ctx, db, owner.ID, "Kniha mlýna", "/", "z")
		require.NoError(t, err)
		require.NoError(t, core.UpdateVisibility(ctx, db, owner.ID, shared.ID, core.VisibilityUsers))
		found, err = core.FindEntities(ctx, db, other.ID, "", shared.ID.String(), false)
		require.NoError(t, err)
		assert.Empty(t, found, "the other user cannot resolve the owner's note even when it is visible to users")

		ownNote, err := notes.CreateNote(ctx, db, owner.ID, "Mlýnské účty", "/rodina/mlýn", "x")
		require.NoError(t, err)
		otherNote, err := notes.CreateNote(ctx, db, other.ID, "Nákup osiva", "/rodina/mlýn", "y")
		require.NoError(t, err)
		var ownFolderOwner, otherFolderOwner string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT f.owner_id FROM entities n JOIN entities f ON f.id = n.parent_id WHERE n.id = $1`, ownNote.ID).Scan(&ownFolderOwner))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT f.owner_id FROM entities n JOIN entities f ON f.id = n.parent_id WHERE n.id = $1`, otherNote.ID).Scan(&otherFolderOwner))
		assert.Equal(t, owner.ID.String(), ownFolderOwner)
		assert.Equal(t, other.ID.String(), otherFolderOwner, "a folder with the same path is a new folder of the other user, not the owner's folder")
	})

	t.Run("other user cannot rename or delete an attachment", func(t *testing.T) {
		// An attachment without a link to an entity, so that its owner may delete it.
		file := filepath.Join(t.TempDir(), "účtenka z mlýna.txt")
		require.NoError(t, os.WriteFile(file, []byte("Mouka 2 pytle, 340 Kč"), 0o600))
		loose, err := attachments.AddAttachment(ctx, db, owner.ID, file, "účtenka z mlýna.txt")
		require.NoError(t, err)

		assert.ErrorIs(t, attachments.RenameAttachment(ctx, db, other.ID, loose.ID, "přejmenováno.txt"), core.ErrNotFound, "the other user cannot rename it")
		assert.ErrorIs(t, attachments.DeleteAttachment(ctx, db, other.ID, loose.ID), core.ErrNotFound, "the other user cannot delete it")
		found, err := attachments.FindAttachments(ctx, db, owner.ID, loose.ID.String())
		require.NoError(t, err)
		require.Len(t, found, 1, "the attachment still exists")
		assert.Equal(t, "účtenka z mlýna.txt", found[0].Filename, "the name of the owner stays")

		require.NoError(t, attachments.RenameAttachment(ctx, db, owner.ID, loose.ID, "účtenka.txt"), "the owner can rename it")
		require.NoError(t, attachments.DeleteAttachment(ctx, db, owner.ID, loose.ID), "the owner can delete it")
	})
}

// Updates that match no row used to report success.
func TestUpdatesReportMissingEntities(t *testing.T) {
	db, owner := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.Background()

	other, err := users.CreateUser(ctx, db, "other2@atria.local", "Other", "pass", core.RoleUser)
	require.NoError(t, err)
	note, err := notes.CreateNote(ctx, db, owner.ID, "Mine", "/", "x")
	require.NoError(t, err)

	notFound := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		msg, ok := core.UserMessage(err)
		assert.True(t, ok, "expected a user-facing error, got %v", err)
		assert.Contains(t, msg, "not found")
	}

	notFound(t, core.RenameEntity(ctx, db, other.ID, note.ID, "Hijacked"))
	notFound(t, core.UpdateVisibility(ctx, db, other.ID, note.ID, core.VisibilityPublic))
	notFound(t, core.SoftDeleteEntity(ctx, db, other.ID, note.ID, core.TypeNote))
	notFound(t, core.RenameEntity(ctx, db, owner.ID, core.NewUUID(), "Unknown"))

	require.NoError(t, core.SoftDeleteEntity(ctx, db, owner.ID, note.ID, core.TypeNote))
	notFound(t, core.SoftDeleteEntity(ctx, db, owner.ID, note.ID, core.TypeNote))
	notFound(t, core.RenameEntity(ctx, db, owner.ID, note.ID, "Renamed in trash"))
}
