package auth

import (
	"atria/internal/core"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid/v5"
)

// contextKey is the Gin context key of the principal.
const contextKey = "principal"

// Principal is the caller of one request.
type Principal struct {
	User    *core.User
	Source  core.AuthSource // proxy, local or token
	TokenID *uuid.UUID      // set only when Source is token
	Scopes  ScopeSet        // all scopes for proxy and local
}

// NewPersonPrincipal returns the principal of a person who logged in through
// the proxy or with a session. A person has every scope.
func NewPersonPrincipal(user *core.User, source core.AuthSource) *Principal {
	return &Principal{User: user, Source: source, Scopes: AllScopeSet()}
}

// Can reports whether the principal has scope s. It says nothing about a
// single entity: that is the ACL's decision.
func (p *Principal) Can(s Scope) bool {
	return p != nil && p.Scopes.Has(s)
}

// SetPrincipal stores p in the Gin context.
func SetPrincipal(c *gin.Context, p *Principal) {
	c.Set(contextKey, p)
}

// FromContext returns the principal of the request, or nil when the request
// is not authenticated.
func FromContext(c *gin.Context) *Principal {
	val, ok := c.Get(contextKey)
	if !ok {
		return nil
	}
	p, _ := val.(*Principal)
	return p
}
