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
// entity. The values match core.VisibilityUsers and core.VisibilityPublic,
// and PublicSQL uses core.VisibilityPublic.
const visibleToOthers = "'users', 'public'"

// column returns the column name with the table alias, or without it when
// the alias is empty (for example in a query on a single view).
func column(alias, name string) string {
	if alias == "" {
		return name
	}
	return alias + "." + name
}

// Each function returns a condition in parentheses, so that a caller can join
// it with AND or OR, and a later rule (for example grants to one person) can
// add an OR without a change in the callers.
//
// Tables: OwnedSQL works on any table with owner_id, for example tags, which
// always belong to one user. The other functions need owner_id and visibility
// and are for entities and attachments. A grant to one person (section 9.1 of
// docs/architecture/permissions.md) will widen WritableSQL, ReadableSQL and
// SharedSQL for entities. When it comes, decide how attachments follow it.
//
// Rule for changes: use WritableSQL to edit, rename or move to the trash. Use
// OwnedSQL to change the visibility, and to resolve or create inside the own
// namespace of the user (paths, names). Decide the permanent delete when the
// grants come.

// OwnedSQL returns the condition for the entities that the user owns, for
// example the inbox of the user or the full view of an entity for its owner.
// userParam is the number of the query parameter with the user ID.
func OwnedSQL(alias string, userParam int) string {
	return fmt.Sprintf("(%s = $%d)", column(alias, "owner_id"), userParam)
}

// WritableSQL returns the condition for the entities that the user can
// change. Today only the owner can change an entity.
func WritableSQL(alias string, userParam int) string {
	return OwnedSQL(alias, userParam)
}

// ReadableSQL returns the condition for the entities that the user can read:
// the own entities and the entities of other users with visibility users or
// public. Lists such as search use it.
func ReadableSQL(alias string, userParam int) string {
	return fmt.Sprintf("(%s = $%d OR %s IN (%s))",
		column(alias, "owner_id"), userParam, column(alias, "visibility"), visibleToOthers)
}

// SharedSQL returns the condition for the entities of other users that the
// user can read, for the read-only view of an entity.
func SharedSQL(alias string, userParam int) string {
	return fmt.Sprintf("(%s <> $%d AND %s IN (%s))",
		column(alias, "owner_id"), userParam, column(alias, "visibility"), visibleToOthers)
}

// PublicSQL returns the condition for the entities that anyone with the link
// can read through /public/....
func PublicSQL(alias string) string {
	return fmt.Sprintf("(%s = 'public')", column(alias, "visibility"))
}

// An attachment has its own owner_id and visibility, so the functions above
// also work on the attachments table. A file is also readable through an
// entity it is attached to: the images of a shared note load for everyone
// who can read the note.

// linkedEntitySQL returns the condition that the attachment is linked to an
// active entity whose visibility matches the given values. The alias of the
// attachments table must not be empty: a bare id would bind to the entity in
// the subquery. The subquery uses its own aliases, so that they do not hide a
// table of the caller.
func linkedEntitySQL(alias, visibility string) string {
	if alias == "" {
		panic("acl: an attachment condition needs the alias of the attachments table")
	}
	return fmt.Sprintf(`EXISTS (
		SELECT 1 FROM rel_entity_attachments acl_rea JOIN entities acl_e ON acl_e.id = acl_rea.entity_id
		WHERE acl_rea.attachment_id = %s AND acl_e.deleted_at IS NULL AND acl_e.visibility IN (%s))`,
		column(alias, "id"), visibility)
}

// AttachmentReadableSQL returns the condition for the attachments that the
// user can open: the own attachments, the attachments visible to users, and
// the attachments of an entity visible to users.
func AttachmentReadableSQL(alias string, userParam int) string {
	return fmt.Sprintf("(%s OR %s)", ReadableSQL(alias, userParam), linkedEntitySQL(alias, visibleToOthers))
}

// AttachmentPublicSQL returns the condition for the attachments that anyone
// can open: public attachments and the attachments of a public entity.
func AttachmentPublicSQL(alias string) string {
	return fmt.Sprintf("(%s OR %s)", PublicSQL(alias), linkedEntitySQL(alias, "'public'"))
}
