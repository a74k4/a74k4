package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type wishlist struct {
	db     *sql.DB
	photos string
}

type gift struct {
	ID           int64           `json:"id"`
	Category     string          `json:"category"`
	Name         string          `json:"name"`
	ProductURL   string          `json:"productUrl"`
	PriceKopecks *int64          `json:"priceKopecks,omitempty"`
	Image        string          `json:"image,omitempty"`
	Description  string          `json:"description,omitempty"`
	Details      json.RawMessage `json:"details,omitempty"`
}

const giftTable = `CREATE TABLE gifts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	category TEXT NOT NULL,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	product_url TEXT NOT NULL,
	image_path TEXT,
	description TEXT,
	specs TEXT CHECK (json_valid(specs))
)`

func openWishlist(dir string) (*wishlist, error) {
	photos := filepath.Join(dir, "photos")
	if err := os.MkdirAll(photos, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "wishlist.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initializeGifts(db); err != nil {
		db.Close()
		return nil, err
	}
	return &wishlist{db: db, photos: photos}, nil
}

func initializeGifts(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var schema string
	err = tx.QueryRow(`SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'gifts'`).Scan(&schema)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.Exec(giftTable)
	case err == nil && !strings.Contains(strings.ToUpper(schema), "AUTOINCREMENT"):
		// Preserve existing links by preventing reuse of IDs after deletion.
		_, err = tx.Exec(`ALTER TABLE gifts RENAME TO old_gifts;` + giftTable + `;
			INSERT INTO gifts (id, category, name, created_at, product_url, image_path, description, specs)
			SELECT id, category, name, created_at, product_url, image_path, description, specs FROM old_gifts;
			DROP TABLE old_gifts;`)
	}
	if err != nil {
		return err
	}
	var hasPrice bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM pragma_table_info('gifts') WHERE name = 'price_kopecks')").Scan(&hasPrice); err != nil {
		return err
	}
	if !hasPrice {
		if _, err := tx.Exec(`ALTER TABLE gifts ADD COLUMN price_kopecks INTEGER
			CHECK (price_kopecks IS NULL OR (typeof(price_kopecks) = 'integer' AND price_kopecks >= 0))`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (w *wishlist) gifts(ctx context.Context, id int64) ([]gift, error) {
	query := `SELECT id, category, name, product_url, price_kopecks, COALESCE(image_path, ''),
		COALESCE(description, ''), COALESCE(specs, '') FROM gifts`
	var args []any
	if id != 0 {
		query += ` WHERE id = ?`
		args = append(args, id)
	}
	rows, err := w.db.QueryContext(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gifts := []gift{}
	for rows.Next() {
		var g gift
		var details string
		if err := rows.Scan(&g.ID, &g.Category, &g.Name, &g.ProductURL, &g.PriceKopecks, &g.Image, &g.Description, &details); err != nil {
			return nil, err
		}
		g.Details = json.RawMessage(details)
		gifts = append(gifts, g)
	}
	return gifts, rows.Err()
}

func (w *wishlist) saveGift(ctx context.Context, g gift) (int64, error) {
	values := []any{g.Category, g.Name, g.ProductURL, g.PriceKopecks, g.Image, g.Description, string(g.Details)}
	query := `INSERT INTO gifts (category, name, product_url, price_kopecks, image_path, description, specs)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, '')) RETURNING id`
	if g.ID != 0 {
		query = `UPDATE gifts SET category = ?, name = ?, product_url = ?, price_kopecks = ?,
			image_path = NULLIF(?, ''), description = NULLIF(?, ''), specs = NULLIF(?, '') WHERE id = ? RETURNING id`
		values = append(values, g.ID)
	}
	var id int64
	err := w.db.QueryRowContext(ctx, query, values...).Scan(&id)
	return id, err
}

func (w *wishlist) deleteGift(ctx context.Context, id int64) (string, error) {
	var photo string
	err := w.db.QueryRowContext(ctx, `DELETE FROM gifts WHERE id = ? RETURNING COALESCE(image_path, '')`, id).Scan(&photo)
	return photo, err
}

func (w *wishlist) hasPhoto(ctx context.Context, name string) (bool, error) {
	var exists bool
	err := w.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM gifts WHERE image_path = ?)`, name).Scan(&exists)
	return exists, err
}
