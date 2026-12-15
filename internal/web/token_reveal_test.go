package web

import (
	"testing"
	"time"

	"atria/internal/core"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenRevealsShowOnceToTheOwner(t *testing.T) {
	r := newTokenReveals()
	owner, other := core.NewUUID(), core.NewUUID()

	key, err := r.put(owner, "agent", "atria_secret")
	require.NoError(t, err)

	_, _, ok := r.take(key, other)
	assert.False(t, ok, "another user gets nothing")

	name, secret, ok := r.take(key, owner)
	require.True(t, ok, "another user's attempt does not use up the key")
	assert.Equal(t, "agent", name)
	assert.Equal(t, "atria_secret", secret)

	_, _, ok = r.take(key, owner)
	assert.False(t, ok, "shown once")

	_, _, ok = r.take("unknown", owner)
	assert.False(t, ok)
}

func TestTokenRevealsExpire(t *testing.T) {
	r := newTokenReveals()
	owner := core.NewUUID()
	key, err := r.put(owner, "agent", "atria_secret")
	require.NoError(t, err)

	e := r.entries[key]
	e.expires = time.Now().Add(-time.Second)
	r.entries[key] = e

	_, _, ok := r.take(key, owner)
	assert.False(t, ok)

	// A new entry clears expired ones.
	stale, _ := r.put(owner, "a", "s")
	e = r.entries[stale]
	e.expires = time.Now().Add(-time.Second)
	r.entries[stale] = e
	_, _ = r.put(owner, "b", "s")
	assert.NotContains(t, r.entries, stale)
}
