package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type wishlist struct {
	db     *sql.DB
	photos string
}

type gift struct {
	ID           int64           `json:"-"`
	Number       int64           `json:"id"`
	Category     string          `json:"category"`
	Name         string          `json:"name"`
	ProductURL   string          `json:"productUrl"`
	PriceKopecks *int64          `json:"priceKopecks,omitempty"`
	Image        string          `json:"image,omitempty"`
	Description  string          `json:"description,omitempty"`
	Details      json.RawMessage `json:"details,omitempty"`
}

// The original public wishlist keeps this row even when the bot is offline.
const ownerID int64 = 1

const giftTable = `CREATE TABLE IF NOT EXISTS gifts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id),
	category TEXT NOT NULL,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	product_url TEXT NOT NULL,
	image_path TEXT,
	description TEXT,
	specs TEXT CHECK (json_valid(specs)),
	price_kopecks INTEGER CHECK (price_kopecks IS NULL OR (typeof(price_kopecks) = 'integer' AND price_kopecks >= 0))
)`

func openWishlist(dir string) (*wishlist, error) {
	photos := filepath.Join(dir, "photos")
	if err := os.MkdirAll(photos, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "wishlist.db")+"?_pragma=foreign_keys(1)")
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
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY,
		telegram_id INTEGER UNIQUE,
		username TEXT COLLATE NOCASE UNIQUE,
		first_name TEXT NOT NULL DEFAULT '',
		last_name TEXT NOT NULL DEFAULT '',
		fallback_slug TEXT NOT NULL UNIQUE DEFAULT ('u-' || lower(hex(randomblob(8))))
	);
	INSERT INTO users (id) VALUES (?) ON CONFLICT(id) DO NOTHING;`+giftTable, ownerID)
	if err != nil {
		return err
	}
	var hasOwner, hasPrice, hasNumber bool
	if err := tx.QueryRow(`SELECT count(*) FILTER (WHERE name = 'user_id'),
		count(*) FILTER (WHERE name = 'price_kopecks'), count(*) FILTER (WHERE name = 'number')
		FROM pragma_table_info('gifts')`).Scan(&hasOwner, &hasPrice, &hasNumber); err != nil {
		return err
	}
	if !hasOwner {
		price := "NULL"
		if hasPrice {
			price = "price_kopecks"
		}
		// Keep the high-water mark too: deleted gift IDs may still be in shared links.
		_, err := tx.Exec(`ALTER TABLE gifts RENAME TO old_gifts;`+giftTable+`;
			INSERT INTO gifts (id, user_id, category, name, created_at, product_url, image_path, description, specs, price_kopecks)
			SELECT id, ?, category, name, created_at, product_url, image_path, description, specs, `+price+` FROM old_gifts;
			UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'old_gifts'), 0))
			WHERE name = 'gifts';
			DROP TABLE old_gifts`, ownerID)
		if err != nil {
			return err
		}
	}
	if !hasNumber {
		// Keep the counter after deletion so a shared link can never be reused.
		_, err := tx.Exec(`ALTER TABLE users ADD COLUMN last_gift_number INTEGER NOT NULL DEFAULT 0;
			ALTER TABLE gifts ADD COLUMN number INTEGER NOT NULL DEFAULT 1 CHECK (typeof(number) = 'integer' AND number > 0);
			WITH ranked AS (SELECT id, row_number() OVER (PARTITION BY user_id ORDER BY id) AS n FROM gifts)
			UPDATE gifts SET number = ranked.n FROM ranked WHERE gifts.id = ranked.id;
			CREATE UNIQUE INDEX gifts_user_number ON gifts(user_id, number);
			DROP INDEX IF EXISTS gifts_user_id;
			UPDATE users SET last_gift_number = coalesce((SELECT max(number) FROM gifts WHERE user_id = users.id), 0);
			CREATE TRIGGER gifts_advance_number AFTER INSERT ON gifts BEGIN
				UPDATE users SET last_gift_number = max(last_gift_number, NEW.number) WHERE id = NEW.user_id;
			END`)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (w *wishlist) rememberUser(ctx context.Context, telegramID int64, username, firstName, lastName string) (int64, string, error) {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	// Telegram can reassign a username before its former owner talks to the bot again.
	if _, err := tx.ExecContext(ctx, `UPDATE users SET username = NULL WHERE username = ? AND telegram_id <> ?`, username, telegramID); err != nil {
		return 0, "", err
	}
	var id int64
	var slug string
	err = tx.QueryRowContext(ctx, `INSERT INTO users (telegram_id, username, first_name, last_name)
		VALUES (?, NULLIF(?, ''), ?, ?) ON CONFLICT(telegram_id) DO UPDATE SET
		username = excluded.username, first_name = excluded.first_name, last_name = excluded.last_name
		RETURNING id, coalesce(username, fallback_slug)`, telegramID, username, firstName, lastName).Scan(&id, &slug)
	if err != nil {
		return 0, "", err
	}
	return id, slug, tx.Commit()
}

func (w *wishlist) gifts(ctx context.Context, userID, number int64) ([]gift, error) {
	query := `SELECT id, number, category, name, product_url, price_kopecks, COALESCE(image_path, ''),
		COALESCE(description, ''), COALESCE(specs, '') FROM gifts WHERE user_id = ?`
	args := []any{userID}
	if number != 0 {
		query += ` AND number = ?`
		args = append(args, number)
	}
	rows, err := w.db.QueryContext(ctx, query+` ORDER BY number`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gifts := []gift{}
	for rows.Next() {
		var g gift
		var details string
		if err := rows.Scan(&g.ID, &g.Number, &g.Category, &g.Name, &g.ProductURL, &g.PriceKopecks, &g.Image, &g.Description, &details); err != nil {
			return nil, err
		}
		g.Details = json.RawMessage(details)
		gifts = append(gifts, g)
	}
	return gifts, rows.Err()
}

func (w *wishlist) saveGift(ctx context.Context, userID int64, g gift) (int64, error) {
	values := []any{g.Category, g.Name, g.ProductURL, g.PriceKopecks, g.Image, g.Description, string(g.Details), userID}
	query := `INSERT INTO gifts (category, name, product_url, price_kopecks, image_path, description, specs, user_id, number)
		SELECT ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), id, last_gift_number + 1
		FROM users WHERE id = ? RETURNING id`
	if g.ID != 0 {
		query = `UPDATE gifts SET category = ?, name = ?, product_url = ?, price_kopecks = ?,
			image_path = NULLIF(?, ''), description = NULLIF(?, ''), specs = NULLIF(?, '') WHERE user_id = ? AND id = ? RETURNING id`
		values = append(values, g.ID)
	}
	var id int64
	err := w.db.QueryRowContext(ctx, query, values...).Scan(&id)
	return id, err
}

func (w *wishlist) deleteGift(ctx context.Context, userID, id int64) (string, error) {
	var photo string
	err := w.db.QueryRowContext(ctx, `DELETE FROM gifts WHERE user_id = ? AND id = ? RETURNING COALESCE(image_path, '')`, userID, id).Scan(&photo)
	return photo, err
}

func (w *wishlist) hasPhoto(ctx context.Context, name string) (bool, error) {
	var exists bool
	err := w.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM gifts WHERE image_path = ?)`, name).Scan(&exists)
	return exists, err
}
