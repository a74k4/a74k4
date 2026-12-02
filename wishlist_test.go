package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func TestWishlist(t *testing.T) {
	dir := t.TempDir()
	w, err := openWishlist(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.db.Close()
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	type prompt struct {
		id        int
		chatID    string
		text      string
		parseMode string
		models.InlineKeyboardMarkup
	}
	var messageID atomic.Int32
	prompts := make(chan prompt, 2)
	telegram := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot1:test/getFile":
			rw.Write([]byte("{\"ok\":true,\"result\":{\"file_id\":\"photo\",\"file_path\":\"photo.jpg\"}}"))
		case "/file/bot1:test/photo.jpg":
			rw.Write(photo.Bytes())
		case "/bot1:test/answerCallbackQuery":
			rw.Write([]byte("{\"ok\":true,\"result\":true}"))
		case "/bot1:test/sendMessage", "/bot1:test/editMessageText":
			id, _ := strconv.Atoi(r.FormValue("message_id"))
			if id == 0 {
				id = int(messageID.Add(1))
			}
			p := prompt{id: id, chatID: r.FormValue("chat_id"), text: r.FormValue("text"), parseMode: r.FormValue("parse_mode")}
			if markup := r.FormValue("reply_markup"); markup != "" {
				if err := json.Unmarshal([]byte(markup), &p.InlineKeyboardMarkup); err != nil {
					t.Error(err)
				}
			}
			select {
			case prompts <- p:
			default:
				t.Error("unexpected extra prompt: " + p.text)
			}
			fmt.Fprintf(rw, "{\"ok\":true,\"result\":{\"message_id\":%d}}", id)
		default:
			http.NotFound(rw, r)
		}
	}))
	defer telegram.Close()
	b, err := bot.New("1:test", bot.WithServerURL(telegram.URL), bot.WithSkipGetMe())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	owner := models.User{ID: 101, Username: "A74K4"}
	friend := models.User{ID: 202, Username: "ChessFan", FirstName: "Саша"}
	sender := owner
	if _, err := w.telegram("1:test", strconv.FormatInt(owner.ID, 10)); err != nil {
		t.Fatal(err)
	}
	update := w.telegramHandler()
	chat := func() models.Chat { return models.Chat{ID: sender.ID, Type: models.ChatTypePrivate} }
	post := func(text string, photos ...models.PhotoSize) {
		update(ctx, b, &models.Update{Message: &models.Message{
			ID: int(messageID.Add(1)), From: &sender, Chat: chat(), Text: text, Photo: photos,
		}})
	}
	expect := func(text string, buttons ...string) prompt {
		t.Helper()
		select {
		case p := <-prompts:
			if p.chatID != strconv.FormatInt(sender.ID, 10) {
				t.Fatalf("reply sent to chat %s, want %d", p.chatID, sender.ID)
			}
			var labels []string
			for _, row := range p.InlineKeyboard {
				for _, button := range row {
					labels = append(labels, button.Text)
				}
			}
			if !strings.Contains(p.text, text) || !slices.Equal(labels, buttons) {
				t.Fatalf("got prompt %q and buttons %q, want %q and %q", p.text, labels, text, buttons)
			}
			return p
		default:
			t.Fatalf("missing prompt %q", text)
			return prompt{}
		}
	}
	expectSaved := func(name string) {
		t.Helper()
		want := "Подарок «" + name + "» сохранён."
		if got := expect(want).text; got != want {
			t.Fatalf("got save confirmation %q, want %q", got, want)
		}
	}
	expectCurrent := func(current string, buttons ...string) prompt {
		t.Helper()
		p := expect("\n\nСейчас:\n<code>"+html.EscapeString(current)+"</code>", buttons...)
		if p.parseMode != "HTML" {
			t.Fatalf("invalid formatting: %+v", p)
		}
		return p
	}
	press := func(p prompt, label string) {
		t.Helper()
		for _, row := range p.InlineKeyboard {
			for _, button := range row {
				if button.Text == label {
					update(ctx, b, &models.Update{CallbackQuery: &models.CallbackQuery{
						ID: "test", From: sender, Data: button.CallbackData,
						Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: p.id, Chat: chat()}},
					}})
					return
				}
			}
		}
		t.Fatalf("button %q not found", label)
	}
	routes := w.routes()
	get := func(path string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		routes.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, path, nil))
		return rw
	}
	catalog := func(slug string) []gift {
		t.Helper()
		res := get("/wishlist" + slug + "/api/gifts")
		var list []gift
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &list) != nil || list == nil {
			t.Fatalf("invalid catalog response: %d %s", res.Code, res.Body)
		}
		return list
	}

	update(ctx, b, &models.Update{Message: &models.Message{From: &friend, Chat: chat(), Text: "/add"}})
	update(ctx, b, &models.Update{Message: &models.Message{From: &friend, Chat: models.Chat{ID: -1, Type: models.ChatTypeGroup}, Text: "/add"}})
	if get("/wishlist/ChessFan").Code != http.StatusNotFound || get("/wishlist/ChessFan/api/gifts").Code != http.StatusNotFound {
		t.Fatal("registered a user outside their private chat")
	}
	post("/link")
	if got := expect("https://a74k4.ru/wishlist").text; got != "https://a74k4.ru/wishlist" {
		t.Fatalf("wrong owner link: %s", got)
	}
	post("/edit")
	expect("Вишлист пока пуст")
	post("/add")
	expect("Введи группу")
	post("Аудио")
	expect("Введи название")
	sender = friend
	post("Привет")
	expect("/help")
	if get("/wishlist/ChessFan").Code != http.StatusOK || len(catalog("/chessfan")) != 0 {
		t.Fatal("first message did not create an empty wishlist")
	}
	post("/link")
	expect("https://a74k4.ru/wishlist/ChessFan")
	post("/add")
	expect("Введи группу")
	post("Игры")
	expect("Введи название")
	sender = owner
	post("Наушники")
	expect("Пришли ссылку", "Пропустить")
	post("javascript:alert(1)")
	expect("http:// или https://")
	productURL := "https://example.com/product?a=1&b=2"
	post(productURL)
	expect("Укажи цену", "Пропустить")
	post("2490,500")
	expect("с точностью до копейки")
	post("2490,50")
	expect("Введи описание", "Пропустить")
	description := strings.Repeat("я", 4090) + "\n<дом>"
	post(description)
	expect("Пришли характеристики", "Пропустить")
	details := "Цвет: Чёрный & белый\nИмпеданс: 32 Ом"
	savedDetails := `[["Цвет","Чёрный \u0026 белый"],["Импеданс","32 Ом"]]`
	post(details)
	expect("Пришли изображение", "Пропустить")
	if list := catalog(""); len(list) != 0 {
		t.Fatalf("published unfinished draft: %+v", list)
	}
	post("", models.PhotoSize{FileID: "photo"})
	expectSaved("Наушники")
	post("/list")
	expect("Аудио — Наушники")
	list := catalog("")
	if len(list) != 1 || list[0].ProductURL != productURL || list[0].Description != description ||
		string(list[0].Details) != savedDetails || list[0].Image == "" ||
		list[0].PriceKopecks == nil || *list[0].PriceKopecks != 249050 {
		t.Fatalf("invalid saved gift: %+v", list)
	}
	photoName := list[0].Image
	photoPath := "/wishlist/photos/" + photoName
	if res := get(photoPath); res.Code != http.StatusOK || !bytes.Equal(res.Body.Bytes(), photo.Bytes()) {
		t.Fatalf("saved photo was not served: %d", res.Code)
	}

	post("/edit")
	press(expect("Выбери подарок", "Аудио · Наушники"), "Аудио · Наушники")
	press(expect("Что сделать", "Изменить", "Удалить"), "Изменить")
	category := expectCurrent("Аудио", "Оставить как есть")
	press(category, "Оставить как есть")
	expectCurrent("Наушники", "Оставить как есть")
	press(category, "Оставить как есть")
	post("Колонки")
	press(expectCurrent(productURL, "Оставить как есть", "Очистить"), "Очистить")
	press(expectCurrent("2490,50", "Оставить как есть", "Очистить"), "Очистить")
	fullDescription := "<code>" + html.EscapeString(description) + "</code>"
	if p := expect(fullDescription); p.text != fullDescription || p.parseMode != "HTML" {
		t.Fatalf("invalid long description formatting: %+v", p)
	}
	press(expect("Текущее значение выше.", "Оставить как есть", "Очистить"), "Очистить")
	expectCurrent(details, "Оставить как есть", "Очистить")
	post(details)
	press(expect("Пришли изображение", "Оставить как есть", "Очистить"), "Оставить как есть")
	expectSaved("Колонки")
	list = catalog("")
	if len(list) != 1 || list[0].Name != "Колонки" || list[0].Category != "Аудио" || list[0].ProductURL != "" ||
		list[0].Image != photoName || list[0].Description != "" || list[0].PriceKopecks != nil || string(list[0].Details) != savedDetails {
		t.Fatalf("invalid edited gift: %+v", list)
	}

	post("/edit")
	press(expect("Выбери подарок", "Аудио · Колонки"), "Аудио · Колонки")
	press(expect("Что сделать", "Изменить", "Удалить"), "Удалить")
	confirm := expect("Удалить «Колонки»", "Да, удалить", "Отмена")
	press(confirm, "Отмена")
	expect("Диалог отменён")
	press(confirm, "Да, удалить")
	if len(catalog("")) != 1 {
		t.Fatal("cancelled gift was deleted")
	}
	post("/edit")
	press(expect("Выбери подарок", "Аудио · Колонки"), "Аудио · Колонки")
	press(expect("Что сделать", "Изменить", "Удалить"), "Удалить")
	press(expect("Удалить «Колонки»", "Да, удалить", "Отмена"), "Да, удалить")
	expect("Подарок удалён")
	if len(catalog("")) != 0 || get(photoPath).Code != http.StatusNotFound {
		t.Fatal("deleted gift or photo is still public")
	}
	if _, err := os.Stat(filepath.Join(w.photos, photoName)); !os.IsNotExist(err) {
		t.Fatalf("photo was not removed from disk: %v", err)
	}
	if err := os.WriteFile(filepath.Join(w.photos, photoName), photo.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if get(photoPath).Code != http.StatusNotFound {
		t.Fatal("an unreferenced photo is public")
	}

	post("/add")
	expect("Введи группу")
	post("Книги")
	expect("Введи название")
	post("Книга")
	for _, step := range []string{"Пришли ссылку", "Укажи цену", "Введи описание", "Пришли характеристики", "Пришли изображение"} {
		press(expect(step, "Пропустить"), "Пропустить")
	}
	expectSaved("Книга")
	if list := catalog(""); len(list) != 1 || list[0].Number != 2 || list[0].ProductURL != "" || list[0].PriceKopecks != nil ||
		list[0].Description != "" || list[0].Image != "" || len(list[0].Details) != 0 {
		t.Fatalf("skipped fields were not empty: %+v", list)
	}
	labels := []string{"Книги · Книга"}
	for i := 1; i <= 8; i++ {
		name := "Том " + strconv.Itoa(i)
		if _, err := w.saveGift(ctx, ownerID, gift{Category: "Книги", Name: name, ProductURL: "https://example.com/book"}); err != nil {
			t.Fatal(err)
		}
		labels = append(labels, "Книги · "+name)
	}
	post("/edit")
	first := expect("1/2", append(labels[:8:8], "Дальше")...)
	press(first, "Дальше")
	last := expect("2/2", labels[8], "Назад")
	if first.id != last.id {
		t.Fatal("pagination sent a new message")
	}

	sender = friend
	post("Шахматы")
	for _, step := range []string{"Пришли ссылку", "Укажи цену", "Введи описание", "Пришли характеристики", "Пришли изображение"} {
		press(expect(step, "Пропустить"), "Пропустить")
	}
	expectSaved("Шахматы")
	post("/list")
	if got := expect("Игры — Шахматы").text; strings.Contains(got, "Книги") {
		t.Fatalf("another user's gifts in /list: %s", got)
	}
	theirs := catalog("/ChessFan")
	if len(theirs) != 1 || theirs[0].Number != 1 || theirs[0].Name != "Шахматы" || len(catalog("")) != 9 {
		t.Fatal("public catalogs mixed gifts")
	}
	post("/edit")
	picker := expect("Выбери подарок", "Игры · Шахматы")
	update(ctx, b, &models.Update{CallbackQuery: &models.CallbackQuery{
		ID: "other-gift", From: friend, Data: "pick:2",
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: picker.id, Chat: chat()}},
	}})
	expect("Подарок уже недоступен")
	press(expect("Выбери подарок", "Игры · Шахматы"), "Игры · Шахматы")
	expect("Что сделать с подарком «Шахматы»", "Изменить", "Удалить")
	var other gift
	if err := w.db.QueryRow("SELECT id FROM gifts WHERE user_id = (SELECT id FROM users WHERE telegram_id = ?) AND number = 1", friend.ID).Scan(&other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.saveGift(ctx, ownerID, other); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("updating another user's gift: %v", err)
	}
	if _, err := w.deleteGift(ctx, ownerID, other.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleting another user's gift: %v", err)
	}

	sender.Username = ""
	post("/link")
	fallback := strings.TrimPrefix(expect("https://a74k4.ru/wishlist/u-").text, "https://a74k4.ru/wishlist")
	post("/link")
	expect("https://a74k4.ru/wishlist" + fallback)
	if gifts := catalog(fallback); len(gifts) != 1 || gifts[0].Number != theirs[0].Number || gifts[0].Name != theirs[0].Name || get("/wishlist/ChessFan").Code != http.StatusNotFound {
		t.Fatal("losing a username lost or exposed gifts")
	}
	sender.Username = "NewName"
	post("/link")
	expect("https://a74k4.ru/wishlist/NewName")
	sender = models.User{ID: 303, Username: "newname"}
	post("/link")
	expect("https://a74k4.ru/wishlist/newname")
	if len(catalog("/NewName")) != 0 || len(catalog(fallback)) != 1 {
		t.Fatal("a reassigned username transferred gifts")
	}
	reopened, err := openWishlist(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	routes = reopened.routes()
	var firstName string
	if err := reopened.db.QueryRow("SELECT first_name FROM users WHERE telegram_id = ? AND username IS NULL", friend.ID).Scan(&firstName); err != nil || firstName != friend.FirstName {
		t.Fatalf("stored Telegram profile: %q, %v", firstName, err)
	}
	if after := catalog(fallback); len(after) != 1 || after[0].Number != theirs[0].Number || after[0].Name != theirs[0].Name || len(catalog("")) != 9 {
		t.Fatal("reopening the database changed wishlist ownership or links")
	}
}

func TestLegacyWishlistIDs(t *testing.T) {
	const legacy = `CREATE TABLE gifts (
		id INTEGER PRIMARY KEY AUTOINCREMENT, category TEXT NOT NULL, name TEXT NOT NULL,
		created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, product_url TEXT NOT NULL,
		image_path TEXT, description TEXT, specs TEXT CHECK (json_valid(specs)))`
	for _, schema := range []struct {
		name, sql string
		priced    bool
		lastID    int64
	}{
		{"before autoincrement", strings.Replace(legacy, " AUTOINCREMENT", "", 1), false, 42},
		{"before price", legacy, false, 99},
		{"with price", legacy + "; ALTER TABLE gifts ADD COLUMN price_kopecks INTEGER", true, 99},
	} {
		t.Run(schema.name, func(t *testing.T) { checkLegacyGift(t, schema.sql, schema.priced, schema.lastID) })
	}
}

func TestWishlistGiftNumbers(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "wishlist.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT COLLATE NOCASE UNIQUE, fallback_slug TEXT UNIQUE);
		INSERT INTO users (id, username) VALUES (1, 'Owner'), (2, 'Anna');` + giftTable + `;
		INSERT INTO gifts (id, user_id, category, name, product_url) VALUES
		(8, 1, '', 'Книга', ''), (12, 2, '', 'Anna </script>', ''), (16, 1, '', 'Часы', '');`)
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("seed multi-user database: %v %v", err, closeErr)
	}
	w, err := openWishlist(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.db.Close()
	routes := w.routes()
	for _, tc := range []struct {
		path, name string
		number     int64
	}{
		{"/wishlist/gifts/1", "Книга", 1},
		{"/wishlist/gifts/2", "Часы", 2},
		{"/wishlist/anna/gifts/1", "Anna </script>", 1},
	} {
		rw := httptest.NewRecorder()
		routes.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, tc.path, nil))
		_, data, found := strings.Cut(rw.Body.String(), `id="gift-data">`)
		payload, _, end := strings.Cut(data, "</script>")
		var got gift
		if rw.Code != 200 || !found || !end || json.Unmarshal([]byte(payload), &got) != nil || got.Name != tc.name || got.Number != tc.number {
			t.Fatalf("%s: HTTP %d, gift data %q", tc.path, rw.Code, payload)
		}
	}
	for _, path := range []string{"/wishlist/Anna/gifts/2", "/wishlist/Unknown/gifts/1", "/wishlist/gifts/0",
		"/wishlist/gifts/-1", "/wishlist/gifts/01", "/wishlist/gifts/abc", "/wishlist/?id=8", "/wishlist/Anna?id=12", "/wishlist/gift.html?id=8"} {
		rw := httptest.NewRecorder()
		routes.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, path, nil))
		if rw.Code != http.StatusNotFound {
			t.Fatalf("%s: got HTTP %d", path, rw.Code)
		}
	}

	ctx := context.Background()
	if _, err := w.deleteGift(ctx, 2, 12); err != nil {
		t.Fatal(err)
	}
	reopened, err := openWishlist(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if _, err := reopened.saveGift(ctx, 2, gift{Details: json.RawMessage("bad json")}); err == nil {
		t.Fatal("invalid gift was saved")
	}
	const writers = 4
	results := make(chan error, writers)
	for range writers {
		go func() {
			_, err := reopened.saveGift(ctx, 2, gift{Name: "Новый"})
			results <- err
		}()
	}
	for range writers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	gifts, err := reopened.gifts(ctx, 2, 0)
	if err != nil || len(gifts) != writers {
		t.Fatalf("saved gifts: %v %v", gifts, err)
	}
	for i, g := range gifts {
		if g.Number != int64(i+2) {
			t.Fatalf("gift number %d, want %d", g.Number, i+2)
		}
	}
}

func checkLegacyGift(t *testing.T, schema string, priced bool, lastID int64) {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "wishlist.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + `;
		INSERT INTO gifts(id, category, name, created_at, product_url, image_path, description, specs)
		VALUES (42, 'Аудио', 'Колонки', '2026-11-29 00:00:00', 'https://example.com', 'old.jpg', 'Старые', '[["Цвет","Чёрный"]]');
		INSERT INTO gifts(id, category, name, product_url) VALUES (99, '', '', '');
		DELETE FROM gifts WHERE id = 99`)
	if err == nil && priced {
		_, err = db.Exec("UPDATE gifts SET price_kopecks = 249050")
	}
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare legacy database: %v %v", err, closeErr)
	}
	w, err := openWishlist(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.db.Close()
	var date string
	if err := w.db.QueryRow("SELECT created_at FROM gifts WHERE id = 42").Scan(&date); err != nil || date != "2026-11-29 00:00:00" {
		t.Fatalf("migration lost row or date: %q %v", date, err)
	}
	ctx := context.Background()
	list, err := w.gifts(ctx, ownerID, 1)
	if err != nil || len(list) != 1 || list[0].ID != 42 || list[0].Number != 1 || list[0].Name != "Колонки" || list[0].Image != "old.jpg" ||
		list[0].Description != "Старые" || len(list[0].Details) == 0 || (list[0].PriceKopecks != nil) != priced ||
		priced && *list[0].PriceKopecks != 249050 {
		t.Fatalf("migration lost gift fields: %+v %v", list, err)
	}
	price := int64(0)
	g := list[0]
	g.PriceKopecks = &price
	if id, err := w.saveGift(ctx, ownerID, g); err != nil || id != g.ID {
		t.Fatalf("could not add price to existing gift: %d %v", id, err)
	}
	list, err = w.gifts(ctx, ownerID, 1)
	if err != nil || len(list) != 1 || list[0].PriceKopecks == nil || *list[0].PriceKopecks != 0 {
		t.Fatalf("zero price was not stored: %+v %v", list, err)
	}
	if _, err := w.deleteGift(ctx, ownerID, 42); err != nil {
		t.Fatal(err)
	}
	if id, err := w.saveGift(ctx, ownerID, gift{Category: "Книги", Name: "Книга", ProductURL: "https://example.com/book"}); err != nil || id <= lastID {
		t.Fatalf("new gift reused ID: %d %v", id, err)
	}
	if _, err := w.saveGift(ctx, 999, gift{Name: "Без владельца"}); err == nil {
		t.Fatal("foreign key accepted an unknown user")
	}
}
