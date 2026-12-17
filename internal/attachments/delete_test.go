package attachments_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"atria/internal/attachments"
	"atria/internal/core"
	"atria/internal/notes"
	"atria/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Jana deletes an attachment that looks unused on /settings/attachments. At
// the same moment, a second request attaches the file to a note. Only the
// attachment may disappear when nothing links to it: either the delete waits
// and then refuses, or the link fails. The link must never be dropped by the
// cascade of the delete.
func TestDeleteAttachmentDoesNotDropALinkAddedAtTheSameTime(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	defer db.Close()
	t.Setenv("STORAGE_PATH", t.TempDir())
	ctx := context.Background()

	note, err := notes.CreateNote(ctx, db, jana.ID, "Mlýn u Vejvanova", "/rodina", "Plán mlýna z roku 1870.")
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "plán mlýna.pdf")
	require.NoError(t, os.WriteFile(file, []byte("%PDF-1.4 plán mlýna"), 0o600))
	att, err := attachments.AddAttachment(ctx, db, jana.ID, file, "plán mlýna.pdf")
	require.NoError(t, err)

	// The second request: it links the file and has not committed yet.
	linking, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = linking.Rollback() }()
	_, err = linking.ExecContext(ctx, `INSERT INTO rel_entity_attachments (entity_id, attachment_id) VALUES ($1, $2)`, note.ID, att.ID)
	require.NoError(t, err)

	deleted := make(chan error, 1)
	go func() { deleted <- attachments.DeleteAttachment(ctx, db, jana.ID, att.ID) }()

	// Wait until the delete waits for the lock that the link holds, or ends.
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var deleteErr error
	finished := false
	for !finished {
		var waiting bool
		require.NoError(t, db.QueryRowContext(waitCtx,
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			  WHERE datname = current_database() AND pid <> pg_backend_pid()
			    AND wait_event_type = 'Lock' AND query ILIKE '%attachments%')`).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case deleteErr = <-deleted:
			finished = true
		case <-waitCtx.Done():
			t.Fatal("the delete neither waited for the link nor finished")
		default:
		}
	}

	require.NoError(t, linking.Commit())
	if !finished {
		deleteErr = <-deleted
	}

	var links int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rel_entity_attachments WHERE attachment_id = $1`, att.ID).Scan(&links))
	assert.Equal(t, 1, links, "the link that the second request added stays")
	assert.Error(t, deleteErr, "the delete refuses an attachment that is linked now")
	found, err := attachments.FindAttachments(ctx, db, jana.ID, att.ID.String())
	require.NoError(t, err)
	assert.Len(t, found, 1, "the attachment stays")
}

// An attachment that is missing or belongs to another user answers "not
// found", so that the web shows 404 and the CLI shows a clear message.
func TestDeleteAttachmentReportsNotFound(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.Background()

	err := attachments.DeleteAttachment(ctx, db, jana.ID, core.NewUUID())
	assert.ErrorIs(t, err, core.ErrNotFound)
	msg, ok := core.UserMessage(err)
	assert.True(t, ok, "the CLI and the web show the message, not a database error")
	assert.Equal(t, "attachment not found", msg)
}
