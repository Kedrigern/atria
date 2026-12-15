package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"atria/internal/core"

	"github.com/gofrs/uuid/v5"
	"github.com/lib/pq"
)

const (
	// TokenPrefix starts every API token, so that secret scanners can find a
	// leaked one.
	TokenPrefix = "atria_"
	// DefaultTokenTTL is the lifetime of a token when the user does not
	// choose one.
	DefaultTokenTTL = 90 * 24 * time.Hour
	// MaxTokenTTL is the longest lifetime of a token. A token without expiry
	// is not possible.
	MaxTokenTTL = 365 * 24 * time.Hour
	// TokenExpiryWarning is how long before the expiry Atria warns the user.
	TokenExpiryWarning = 14 * 24 * time.Hour
	// tokenLastUsedInterval is how often a request with a token updates
	// last_used_at, so that each request does not write to the database.
	tokenLastUsedInterval = time.Minute
	// displayPrefixLen is the number of characters of the token that Atria
	// stores and shows, so that the user can tell the tokens apart.
	displayPrefixLen = len(TokenPrefix) + 6
	maxTokenNameLen  = 100
)

var (
	// ErrTokenInvalid means the token is unknown, expired or revoked. The
	// caller must not learn which of them.
	ErrTokenInvalid = errors.New("invalid API token")
	// ErrTokenNotFound means the user has no such token.
	ErrTokenNotFound = errors.New("API token not found")
)

// InputError is a token request that Atria rejects, with a message that can
// be shown to the user.
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

func inputErrorf(format string, args ...any) error {
	return &InputError{msg: fmt.Sprintf(format, args...)}
}

// Token is a stored API token. It never holds the secret.
type Token struct {
	ID         uuid.UUID  `json:"id"`
	UserID     uuid.UUID  `json:"user_id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []Scope    `json:"scopes"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Status is "active", "expired" or "revoked" at time now.
func (t *Token) Status(now time.Time) string {
	switch {
	case t.RevokedAt != nil:
		return "revoked"
	case !now.Before(t.ExpiresAt):
		return "expired"
	default:
		return "active"
	}
}

// ExpiresSoon reports whether an active token expires within
// TokenExpiryWarning of now.
func (t *Token) ExpiresSoon(now time.Time) bool {
	return t.Status(now) == "active" && t.ExpiresAt.Sub(now) <= TokenExpiryWarning
}

// ScopeSet returns the scopes of the token as a set.
func (t *Token) ScopeSet() ScopeSet {
	return NewScopeSet(t.Scopes...)
}

func hashToken(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// ParseScopes turns names such as "articles:read" into scopes. It rejects an
// unknown name and an empty list, and drops duplicates.
func ParseScopes(names []string) ([]Scope, error) {
	var scopes []Scope
	for _, name := range names {
		s := Scope(strings.TrimSpace(name))
		if !s.Valid() {
			return nil, inputErrorf("unknown scope %q", name)
		}
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		return nil, inputErrorf("a token needs at least one scope")
	}
	return scopes, nil
}

// CreateToken makes a token for userID and returns its secret. Atria shows
// the secret once: only its hash is stored. ttl must be positive and at most
// MaxTokenTTL.
func CreateToken(ctx context.Context, db *sql.DB, userID uuid.UUID, name string, scopes []Scope, ttl time.Duration) (string, *Token, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, inputErrorf("a token needs a name")
	}
	if len([]rune(name)) > maxTokenNameLen {
		return "", nil, inputErrorf("the token name is longer than %d characters", maxTokenNameLen)
	}
	scopes, err := ParseScopes(scopeNames(scopes))
	if err != nil {
		return "", nil, err
	}
	if ttl <= 0 {
		return "", nil, inputErrorf("the token lifetime must be positive")
	}
	if ttl > MaxTokenTTL {
		return "", nil, inputErrorf("the token lifetime is longer than %d days", int(MaxTokenTTL.Hours()/24))
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate token: %w", err)
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw)

	t := &Token{
		ID:     core.NewUUID(),
		UserID: userID,
		Name:   name,
		Prefix: secret[:displayPrefixLen],
		Scopes: scopes,
	}
	err = db.QueryRowContext(ctx, `
		INSERT INTO api_tokens (id, user_id, name, token_hash, token_prefix, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW() + make_interval(secs => $7))
		RETURNING expires_at, created_at`,
		t.ID, userID, name, hashToken(secret), t.Prefix, pq.Array(scopeNames(scopes)), ttl.Seconds(),
	).Scan(&t.ExpiresAt, &t.CreatedAt)
	if err != nil {
		return "", nil, fmt.Errorf("store token: %w", err)
	}
	return secret, t, nil
}

func scopeNames(scopes []Scope) []string {
	out := make([]string, len(scopes))
	for i, s := range scopes {
		out[i] = string(s)
	}
	return out
}

const tokenColumns = `id, user_id, name, token_prefix, scopes, expires_at, last_used_at, revoked_at, created_at`

func scanToken(row interface{ Scan(...any) error }) (*Token, error) {
	var t Token
	var scopes []string
	if err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, pq.Array(&scopes), &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt, &t.CreatedAt); err != nil {
		return nil, err
	}
	for _, s := range scopes {
		t.Scopes = append(t.Scopes, Scope(s))
	}
	return &t, nil
}

// ListTokens returns all tokens of userID, revoked and expired included,
// newest first.
func ListTokens(ctx context.Context, db *sql.DB, userID uuid.UUID) ([]Token, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT `+tokenColumns+` FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer rows.Close()

	tokens := []Token{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		tokens = append(tokens, *t)
	}
	return tokens, rows.Err()
}

// RevokeToken revokes one token of userID. Revoking a revoked token changes
// nothing. A token of another user is ErrTokenNotFound.
func RevokeToken(ctx context.Context, db *sql.DB, userID, tokenID uuid.UUID) error {
	res, err := db.ExecContext(ctx,
		`UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, NOW()) WHERE id = $1 AND user_id = $2`,
		tokenID, userID)
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTokenNotFound
	}
	return nil
}

// Authenticate returns the active token with this secret. An unknown,
// expired or revoked token is ErrTokenInvalid. It records the use at most
// once per minute.
func Authenticate(ctx context.Context, db *sql.DB, secret string) (*Token, error) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return nil, ErrTokenInvalid
	}
	t, err := scanToken(db.QueryRowContext(ctx, `
		SELECT `+tokenColumns+` FROM api_tokens
		WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > NOW()`,
		hashToken(secret)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("look up token: %w", err)
	}

	if t.LastUsedAt == nil || time.Since(*t.LastUsedAt) >= tokenLastUsedInterval {
		// Best effort: a failed write must not fail the request.
		_ = db.QueryRowContext(ctx,
			`UPDATE api_tokens SET last_used_at = NOW() WHERE id = $1 RETURNING last_used_at`, t.ID,
		).Scan(&t.LastUsedAt)
	}
	return t, nil
}

// CountExpiringTokens returns how many active tokens of userID expire within
// TokenExpiryWarning. Every page shows a notice when it is not zero.
func CountExpiringTokens(ctx context.Context, db *sql.DB, userID uuid.UUID) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM api_tokens
		WHERE user_id = $1 AND revoked_at IS NULL
		  AND expires_at > NOW() AND expires_at <= NOW() + make_interval(secs => $2)`,
		userID, TokenExpiryWarning.Seconds()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count expiring tokens: %w", err)
	}
	return n, nil
}

// UserToken is a token with its user, for the admin view.
type UserToken struct {
	Token
	UserEmail string `json:"user_email"`
	UserName  string `json:"user_name"`
}

// ListAllTokens returns the tokens of all users, newest first, for the
// admin. It never holds a secret, and it gives no access to entities.
func ListAllTokens(ctx context.Context, db *sql.DB) ([]UserToken, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT t.id, t.user_id, t.name, t.token_prefix, t.scopes, t.expires_at, t.last_used_at, t.revoked_at, t.created_at,
		       u.email, u.display_name
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		ORDER BY t.created_at DESC, t.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list all tokens: %w", err)
	}
	defer rows.Close()

	tokens := []UserToken{}
	for rows.Next() {
		var ut UserToken
		var scopes []string
		if err := rows.Scan(&ut.ID, &ut.UserID, &ut.Name, &ut.Prefix, pq.Array(&scopes), &ut.ExpiresAt, &ut.LastUsedAt, &ut.RevokedAt, &ut.CreatedAt,
			&ut.UserEmail, &ut.UserName); err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		for _, s := range scopes {
			ut.Scopes = append(ut.Scopes, Scope(s))
		}
		tokens = append(tokens, ut)
	}
	return tokens, rows.Err()
}

// RevokeAnyToken revokes a token of any user; it is for the admin. It
// returns the token's user, or ErrTokenNotFound.
func RevokeAnyToken(ctx context.Context, db *sql.DB, tokenID uuid.UUID) (uuid.UUID, error) {
	var userID uuid.UUID
	err := db.QueryRowContext(ctx,
		`UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, NOW()) WHERE id = $1 RETURNING user_id`,
		tokenID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, ErrTokenNotFound
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("revoke token: %w", err)
	}
	return userID, nil
}
