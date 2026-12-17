package rss_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"atria/internal/core"
	"atria/internal/netutil"
	"atria/internal/rss"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/gofrs/uuid/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Jana reads a feed. Martin calls the RSS service with the IDs of her feed
// and her items, as a caller that skips the check of the web page would. He
// must not see, fetch or mark any of them (docs/architecture/permissions.md,
// section 3).
func TestAnotherUserCannotReadFetchOrMarkAFeed(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.WithValue(context.Background(), netutil.AllowLocalKey, true)
	martin, err := users.CreateUser(ctx, db, "martin@atria.local", "Martin Profant", "heslo", core.RoleUser)
	require.NoError(t, err)

	fake := &fakeFeed{body: guidlessFeed}
	server := httptest.NewServer(fake)
	defer server.Close()
	feed, err := rss.CreateFeed(ctx, db, jana.ID, "Mlynářské zprávy", server.URL+"/feed")
	require.NoError(t, err)
	require.NoError(t, core.AttachTagByTitle(ctx, db, jana.ID, feed.ID, "remesla"))

	require.NoError(t, rss.FetchActiveFeedsForOwner(ctx, db, martin.ID))
	assert.Nil(t, fake.last(), "a fetch for another user does not fetch the feed")
	require.NoError(t, rss.FetchActiveFeedsForOwner(ctx, db, jana.ID))
	require.NotNil(t, fake.last(), "a fetch for the owner fetches the feed")

	items, err := rss.ListItemsToRead(ctx, db, jana.ID, 100, 0)
	require.NoError(t, err)
	require.Len(t, items, 3)

	feeds, err := rss.ListFeeds(ctx, db, martin.ID)
	require.NoError(t, err)
	assert.Empty(t, feeds, "another user does not see the feed")
	_, err = rss.GetFeedDetail(ctx, db, martin.ID, feed.ID, true, 100, 0)
	assert.Error(t, err, "another user cannot open the feed")
	list, err := rss.ListItemsToRead(ctx, db, martin.ID, 100, 0)
	require.NoError(t, err)
	assert.Empty(t, list, "another user does not see the items")
	count, err := rss.CountItemsToRead(ctx, db, martin.ID)
	require.NoError(t, err)
	assert.Zero(t, count, "another user does not count the items")
	found, err := rss.FindItems(ctx, db, martin.ID, items[0].ID.String())
	require.NoError(t, err)
	assert.Empty(t, found, "another user does not find an item by its ID")
	tags, err := rss.ListFeedTags(ctx, db, martin.ID)
	require.NoError(t, err)
	assert.Empty(t, tags, "another user does not see the tags of the feed")
	byTag, err := rss.ListItemsToReadByTag(ctx, db, martin.ID, "remesla", 100, 0)
	require.NoError(t, err)
	assert.Empty(t, byTag, "another user does not see the items by the tag")

	_, err = rss.SaveItemAsArticle(ctx, db, martin.ID, items[0].ID)
	assert.EqualError(t, err, "rss item not found", "another user cannot save an item as an article")
	assert.ErrorIs(t, rss.MarkAsRead(ctx, db, martin.ID, items[0].ID), core.ErrNotFound, "another user cannot mark an item")
	require.NoError(t, rss.MarkBatchAsRead(ctx, db, martin.ID, []uuid.UUID{items[1].ID}))
	assert.ErrorIs(t, rss.MarkFeedAsRead(ctx, db, martin.ID, feed.ID), core.ErrNotFound, "another user cannot mark the feed")

	left, err := rss.CountItemsToRead(ctx, db, jana.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, left, "the items of the owner stay unread")
	tagged, err := rss.ListItemsToReadByTag(ctx, db, jana.ID, "remesla", 100, 0)
	require.NoError(t, err)
	assert.Len(t, tagged, 3, "the owner sees the items by the tag")

	require.NoError(t, rss.MarkFeedAsRead(ctx, db, jana.ID, feed.ID))
	left, err = rss.CountItemsToRead(ctx, db, jana.ID)
	require.NoError(t, err)
	assert.Zero(t, left, "the owner marks the whole feed as read")
}
