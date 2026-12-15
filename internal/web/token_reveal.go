package web

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"

	"github.com/gofrs/uuid/v5"
)

// tokenRevealTTL is how long a new token waits to be shown. The redirect
// after the form comes right away; a later visit finds nothing.
const tokenRevealTTL = 2 * time.Minute

// tokenReveals keeps a new token in memory between the form POST and the
// page that shows it (Post/Redirect/Get). A reload of that page or of the
// form then makes no second token, and the secret is never in a URL, a
// cookie or the database. Each entry is shown once.
type tokenReveals struct {
	mu      sync.Mutex
	entries map[string]tokenReveal
}

type tokenReveal struct {
	userID  uuid.UUID
	name    string
	secret  string
	expires time.Time
}

func newTokenReveals() *tokenReveals {
	return &tokenReveals{entries: map[string]tokenReveal{}}
}

// put stores a secret for userID and returns the one-time key for the URL.
func (r *tokenReveals) put(userID uuid.UUID, name, secret string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)

	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for k, e := range r.entries {
		if now.After(e.expires) {
			delete(r.entries, k)
		}
	}
	r.entries[key] = tokenReveal{userID: userID, name: name, secret: secret, expires: now.Add(tokenRevealTTL)}
	return key, nil
}

// take returns the secret for key and removes it. It returns nothing for an
// unknown or expired key, or for a key of another user.
func (r *tokenReveals) take(key string, userID uuid.UUID) (name, secret string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, found := r.entries[key]
	if !found || e.userID != userID {
		return "", "", false
	}
	delete(r.entries, key)
	if time.Now().After(e.expires) {
		return "", "", false
	}
	return e.name, e.secret, true
}
