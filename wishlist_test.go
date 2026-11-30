package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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
		id   int
		text string
		models.InlineKeyboardMarkup
	}
	var messageID atomic.Int32
	prompts := make(chan prompt, 1)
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
			p := prompt{id: id, text: r.FormValue("text")}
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
	d := &telegramDialog{wishlist: w, adminID: 1}
	adminChat := models.Chat{ID: d.adminID, Type: models.ChatTypePrivate}
	post := func(text string, photos ...models.PhotoSize) {
		d.update(ctx, b, &models.Update{Message: &models.Message{
			ID: int(messageID.Add(1)), From: &models.User{ID: d.adminID}, Chat: adminChat, Text: text, Photo: photos,
		}})
	}
	expect := func(text string, buttons ...string) prompt {
		t.Helper()
		select {
		case p := <-prompts:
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
	press := func(p prompt, label string) {
		t.Helper()
		for _, row := range p.InlineKeyboard {
			for _, button := range row {
				if button.Text == label {
					d.update(ctx, b, &models.Update{CallbackQuery: &models.CallbackQuery{
						ID: "test", From: models.User{ID: d.adminID}, Data: button.CallbackData,
						Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: p.id, Chat: adminChat}},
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
	catalog := func() []gift {
		t.Helper()
		res := get("/wishlist/api/gifts")
		var list []gift
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &list) != nil || list == nil {
			t.Fatalf("invalid catalog response: %d %s", res.Code, res.Body)
		}
		return list
	}

	d.update(ctx, b, &models.Update{Message: &models.Message{From: &models.User{ID: 2}, Chat: adminChat, Text: "/add"}})
	post("/edit")
	expect("Вишлист пока пуст")
	post("/add")
	expect("Введи группу")
	post("Аудио")
	expect("Введи название")
	post("Наушники")
	expect("Пришли ссылку", "Пропустить")
	post("javascript:alert(1)")
	expect("http:// или https://")
	post("https://example.com/product")
	expect("Укажи цену", "Пропустить")
	post("2490,500")
	expect("с точностью до копейки")
	post("2490,50")
	expect("Введи описание", "Пропустить")
	post("Открытые\nДля дома")
	expect("Пришли характеристики", "Пропустить")
	post("Цвет: Чёрный\nИмпеданс: 32 Ом")
	expect("Пришли изображение", "Пропустить")
	if list := catalog(); len(list) != 0 {
		t.Fatalf("published unfinished draft: %+v", list)
	}
	post("", models.PhotoSize{FileID: "photo"})
	expect("сохранён. ID 1")
	post("/list")
	expect("Аудио — Наушники")
	list := catalog()
	if len(list) != 1 || list[0].ProductURL != "https://example.com/product" || list[0].Description != "Открытые\nДля дома" ||
		string(list[0].Details) != "[[\"Цвет\",\"Чёрный\"],[\"Импеданс\",\"32 Ом\"]]" || list[0].Image == "" ||
		list[0].PriceKopecks == nil || *list[0].PriceKopecks != 249050 {
		t.Fatalf("invalid saved gift: %+v", list)
	}
	photoName := list[0].Image
	photoPath := "/wishlist/photos/" + photoName
	if res := get(photoPath); res.Code != http.StatusOK || !bytes.Equal(res.Body.Bytes(), photo.Bytes()) {
		t.Fatalf("saved photo was not served: %d", res.Code)
	}

	post("/edit")
	press(expect("Выбери подарок", "Наушники · 1"), "Наушники · 1")
	press(expect("Что сделать", "Изменить", "Удалить"), "Изменить")
	category := expect("Сейчас: Аудио", "Оставить как есть")
	press(category, "Оставить как есть")
	expect("Сейчас: Наушники", "Оставить как есть")
	press(category, "Оставить как есть")
	post("Колонки")
	press(expect("Сейчас: https://example.com/product", "Оставить как есть", "Очистить"), "Очистить")
	press(expect("Сейчас: 2490,50 ₽", "Оставить как есть", "Очистить"), "Очистить")
	press(expect("Введи описание", "Оставить как есть", "Очистить"), "Очистить")
	press(expect("Пришли характеристики", "Оставить как есть", "Очистить"), "Оставить как есть")
	press(expect("Пришли изображение", "Оставить как есть", "Очистить"), "Оставить как есть")
	expect("Колонки» сохранён. ID 1")
	list = catalog()
	if len(list) != 1 || list[0].Name != "Колонки" || list[0].Category != "Аудио" || list[0].ProductURL != "" ||
		list[0].Image != photoName || list[0].Description != "" || list[0].PriceKopecks != nil {
		t.Fatalf("invalid edited gift: %+v", list)
	}

	post("/edit")
	press(expect("Выбери подарок", "Колонки · 1"), "Колонки · 1")
	press(expect("Что сделать", "Изменить", "Удалить"), "Удалить")
	confirm := expect("Удалить «Колонки»", "Да, удалить", "Отмена")
	press(confirm, "Отмена")
	expect("Диалог отменён")
	press(confirm, "Да, удалить")
	if len(catalog()) != 1 {
		t.Fatal("cancelled gift was deleted")
	}
	post("/edit")
	press(expect("Выбери подарок", "Колонки · 1"), "Колонки · 1")
	press(expect("Что сделать", "Изменить", "Удалить"), "Удалить")
	press(expect("Удалить «Колонки»", "Да, удалить", "Отмена"), "Да, удалить")
	expect("Подарок удалён")
	if len(catalog()) != 0 || get(photoPath).Code != http.StatusNotFound {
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
	expect("сохранён. ID 2")
	if list := catalog(); len(list) != 1 || list[0].ID != 2 || list[0].ProductURL != "" || list[0].PriceKopecks != nil ||
		list[0].Description != "" || list[0].Image != "" || len(list[0].Details) != 0 {
		t.Fatalf("skipped fields were not empty: %+v", list)
	}
	for i := 0; i < 8; i++ {
		if _, err := w.saveGift(ctx, gift{Category: "Книги", Name: "Книга", ProductURL: "https://example.com/book"}); err != nil {
			t.Fatal(err)
		}
	}
	post("/edit")
	first := expect("1/2", "Книга · 2", "Книга · 3", "Книга · 4", "Книга · 5", "Книга · 6", "Книга · 7", "Книга · 8", "Книга · 9", "Дальше")
	press(first, "Дальше")
	last := expect("2/2", "Книга · 10", "Назад")
	if first.id != last.id {
		t.Fatal("pagination sent a new message")
	}
}

func TestLegacyWishlistIDs(t *testing.T) {
	for _, schema := range []struct{ name, sql string }{
		{"before autoincrement", strings.Replace(giftTable, " AUTOINCREMENT", "", 1)},
		{"before price", giftTable},
	} {
		t.Run(schema.name, func(t *testing.T) { checkLegacyGift(t, schema.sql) })
	}
}

func checkLegacyGift(t *testing.T, schema string) {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "wishlist.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + `;
		INSERT INTO gifts(id, category, name, created_at, product_url, image_path, description, specs)
		VALUES (42, 'Аудио', 'Колонки', '2026-11-29 00:00:00', 'https://example.com', 'old.jpg', 'Старые', '[["Цвет","Чёрный"]]');`)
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
	list, err := w.gifts(ctx, 42)
	if err != nil || len(list) != 1 || list[0].Name != "Колонки" || list[0].Image != "old.jpg" ||
		list[0].Description != "Старые" || len(list[0].Details) == 0 || list[0].PriceKopecks != nil {
		t.Fatalf("migration lost gift fields: %+v %v", list, err)
	}
	price := int64(0)
	g := list[0]
	g.PriceKopecks = &price
	if id, err := w.saveGift(ctx, g); err != nil || id != g.ID {
		t.Fatalf("could not add price to existing gift: %d %v", id, err)
	}
	list, err = w.gifts(ctx, 42)
	if err != nil || len(list) != 1 || list[0].PriceKopecks == nil || *list[0].PriceKopecks != 0 {
		t.Fatalf("zero price was not stored: %+v %v", list, err)
	}
	if _, err := w.deleteGift(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if id, err := w.saveGift(ctx, gift{Category: "Книги", Name: "Книга", ProductURL: "https://example.com/book"}); err != nil || id <= 42 {
		t.Fatalf("new gift reused ID: %d %v", id, err)
	}
}
