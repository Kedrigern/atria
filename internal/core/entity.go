package core

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"atria/internal/acl"

	"github.com/gofrs/uuid/v5"
)

// SoftDeleteEntity marks an entity as deleted without removing it from the database.
// The entity must have entityType, so that a route for one type cannot move
// an entity of another type to the trash.
func SoftDeleteEntity(ctx context.Context, db *sql.DB, ownerID, entityID uuid.UUID, entityType EntityType) error {
	query := `UPDATE entities SET deleted_at = CURRENT_TIMESTAMP WHERE id = $1 AND ` + acl.WritableSQL("", 2) + ` AND type = $3 AND deleted_at IS NULL`
	result, err := db.ExecContext(ctx, query, entityID, ownerID, entityType)
	if err != nil {
		return fmt.Errorf("failed to delete entity: %w", err)
	}
	return RequireAffected(result, "entity not found")
}

// UpdateVisibility sets the visibility of any entity owned by ownerID.
func UpdateVisibility(ctx context.Context, db *sql.DB, ownerID, entityID uuid.UUID, visibility Visibility) error {
	// Only the owner shares an entity, also when grants let others change it.
	query := `UPDATE entities SET visibility = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2 AND ` + acl.OwnedSQL("", 3) + ` AND deleted_at IS NULL`
	result, err := db.ExecContext(ctx, query, visibility, entityID, ownerID)
	if err != nil {
		return fmt.Errorf("failed to update visibility: %w", err)
	}
	return RequireAffected(result, "entity not found")
}

// VerifyOwner returns the owner UUID for the given entity, or an error if not found.
func VerifyOwner(ctx context.Context, db *sql.DB, entityID uuid.UUID) (uuid.UUID, error) {
	var ownerID uuid.UUID
	err := db.QueryRowContext(ctx,
		`SELECT owner_id FROM entities WHERE id = $1 AND deleted_at IS NULL`,
		entityID,
	).Scan(&ownerID)
	if err == sql.ErrNoRows {
		return uuid.Nil, NewUserError("entity not found")
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("failed to verify owner: %w", err)
	}
	return ownerID, nil
}

// RenameEntity updates the title (and recalculates slug) for any entity.
func RenameEntity(ctx context.Context, db *sql.DB, ownerID, entityID uuid.UUID, newTitle string) error {
	newTitle = strings.TrimSpace(newTitle)
	if newTitle == "" {
		return NewUserError("entity title is required")
	}

	// Simple slug generation
	slug := strings.ToLower(strings.ReplaceAll(newTitle, " ", "-"))
	slug = strings.ReplaceAll(slug, "/", "-")
	slug = strings.ReplaceAll(slug, "\\", "-")
	slug = LimitRunes(slug, MaxSlugLength)

	query := `
		UPDATE entities
		SET title = $1, slug = $2, updated_at = CURRENT_TIMESTAMP
		WHERE id = $3 AND ` + acl.WritableSQL("", 4) + ` AND deleted_at IS NULL
	`
	result, err := db.ExecContext(ctx, query, newTitle, slug, entityID, ownerID)
	if err != nil {
		return fmt.Errorf("failed to rename entity: %w", err)
	}
	return RequireAffected(result, "entity not found")
}
