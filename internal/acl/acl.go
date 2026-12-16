// Package acl holds the access rules for entities in one place.
//
// The functions return SQL conditions, so that the rule stays in the query
// and PostgreSQL can use the indexes. A service joins the condition into its
// WHERE clause and passes the user ID as the parameter with the given number.
//
// The rules (docs/architecture/permissions.md, section 3):
//
//   - The owner can read and change an entity.
//   - Other users can read an entity with visibility users or public.
//   - Only the owner can change an entity.
//
// This package must not import internal/core, because core uses it.
package acl

import "fmt"

// visibleToOthers lists the visibility values that let other users read an
// entity. The values match core.VisibilityUsers and core.VisibilityPublic.
const visibleToOthers = "'users', 'public'"

// column returns the column name with the table alias, or without it when
// the alias is empty (for example in a query on a single view).
func column(alias, name string) string {
	if alias == "" {
		return name
	}
	return alias + "." + name
}

// OwnedSQL returns the condition for the entities that the user owns, for
// example the inbox of the user or the full view of an entity for its owner.
// userParam is the number of the query parameter with the user ID.
func OwnedSQL(alias string, userParam int) string {
	return fmt.Sprintf("%s = $%d", column(alias, "owner_id"), userParam)
}

// WritableSQL returns the condition for the entities that the user can
// change. Today only the owner can change an entity.
func WritableSQL(alias string, userParam int) string {
	return OwnedSQL(alias, userParam)
}

// SharedSQL returns the condition for the entities of other users that the
// user can read, for the read-only view of an entity.
func SharedSQL(alias string, userParam int) string {
	return fmt.Sprintf("(%s <> $%d AND %s IN (%s))",
		column(alias, "owner_id"), userParam, column(alias, "visibility"), visibleToOthers)
}
