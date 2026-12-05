package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// TagTranslation is one EhTagTranslation entry.
type TagTranslation struct {
	Namespace string
	Raw       string
	Name      string
	Intro     string
}

// TagTranslationSHA returns the upstream commit the table holds, or "" when
// nothing has been synced yet.
func (d *DB) TagTranslationSHA(ctx context.Context) (string, error) {
	var sha string
	err := d.pool.QueryRow(ctx, `SELECT sha FROM tag_translation_source`).Scan(&sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return sha, err
}

// ReplaceTagTranslations swaps the whole table for entries in one
// transaction, so readers never see a half-written set.
func (d *DB) ReplaceTagTranslations(ctx context.Context, sha string, entries []TagTranslation) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM tag_translations`); err != nil {
		return fmt.Errorf("clear tag_translations: %w", err)
	}
	rows := make([][]any, len(entries))
	for i, e := range entries {
		rows[i] = []any{e.Namespace, e.Raw, e.Name, e.Intro}
	}
	if _, err := tx.CopyFrom(ctx,
		pgx.Identifier{"tag_translations"},
		[]string{"namespace", "raw", "name", "intro"},
		pgx.CopyFromRows(rows),
	); err != nil {
		return fmt.Errorf("copy tag_translations: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tag_translation_source (id, sha, entries, synced_at)
		VALUES (TRUE, $1, $2, NOW())
		ON CONFLICT (id) DO UPDATE
		SET sha = EXCLUDED.sha, entries = EXCLUDED.entries, synced_at = NOW()
	`, sha, len(entries)); err != nil {
		return fmt.Errorf("record tag_translation_source: %w", err)
	}
	return tx.Commit(ctx)
}
