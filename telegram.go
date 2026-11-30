package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

type giftStep int

const (
	idle giftStep = iota
	pickGift
	pickAction
	confirmDelete
	enterCategory
	enterName
	enterURL
	enterPrice
	enterDescription
	enterDetails
	enterPhoto
)

type telegramDialog struct {
	*wishlist
	adminID  int64
	step     giftStep
	promptID int
	gift     gift
}

func (w *wishlist) telegram(token, admin string) (*bot.Bot, error) {
	if token == "" && admin == "" {
		return nil, nil
	}
	adminID, err := strconv.ParseInt(admin, 10, 64)
	if strings.TrimSpace(token) == "" || err != nil || adminID <= 0 {
		return nil, errors.New("set TELEGRAM_BOT_TOKEN and a positive TELEGRAM_ADMIN_ID together")
	}
	dialog := &telegramDialog{wishlist: w, adminID: adminID}
	return bot.New(token,
		bot.WithSkipGetMe(), // Keep the public site available during Telegram outages.
		bot.WithAllowedUpdates(bot.AllowedUpdates{"message", "callback_query"}),
		bot.WithWorkers(1), bot.WithNotAsyncHandlers(),
		bot.WithErrorsHandler(func(err error) { log.Printf("telegram: %s", strings.ReplaceAll(err.Error(), token, "[redacted]")) }),
		bot.WithDefaultHandler(dialog.update),
	)
}

func (d *telegramDialog) update(ctx context.Context, b *bot.Bot, update *models.Update) {
	if q := update.CallbackQuery; q != nil {
		d.callback(ctx, b, q)
	}
	if msg := update.Message; msg != nil && msg.From != nil && msg.From.ID == d.adminID && d.privateChat(msg.Chat) {
		d.message(ctx, b, msg)
	}
}

func (d *telegramDialog) privateChat(chat models.Chat) bool {
	return chat.ID == d.adminID && chat.Type == models.ChatTypePrivate
}

func (d *telegramDialog) reset(step giftStep) {
	d.step, d.promptID, d.gift = step, 0, gift{}
}

func telegramError(b *bot.Bot, err error) {
	log.Printf("telegram: %s", strings.ReplaceAll(err.Error(), b.Token(), "[redacted]"))
}

func (d *telegramDialog) send(ctx context.Context, b *bot.Bot, text string, rows ...[]models.InlineKeyboardButton) int {
	params := &bot.SendMessageParams{
		ChatID: d.adminID, Text: text,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: bot.True()},
	}
	if len(rows) != 0 {
		params.ReplyMarkup = models.InlineKeyboardMarkup{InlineKeyboard: rows}
	}
	msg, err := b.SendMessage(ctx, params)
	if err != nil {
		telegramError(b, err)
		return 0
	}
	return msg.ID
}

func button(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: data}
}

func (d *telegramDialog) message(ctx context.Context, b *bot.Bot, msg *models.Message) {
	value := strings.TrimSpace(msg.Text)
	switch value {
	case "/start", "/help":
		d.send(ctx, b, "/add — добавить подарок\n/edit — изменить или удалить подарок\n/list — посмотреть список\n/cancel — остановить текущий диалог")
		return
	case "/cancel":
		d.reset(idle)
		d.send(ctx, b, "Диалог отменён.")
		return
	case "/list":
		d.list(ctx, b)
		return
	case "/edit":
		d.reset(pickGift)
		d.picker(ctx, b, 0)
		return
	case "/add":
		d.reset(enterCategory)
		d.askField(ctx, b)
		return
	}

	if d.step == idle {
		d.send(ctx, b, "Отправь /help, чтобы посмотреть команды.")
		return
	}
	if d.step < enterCategory {
		d.send(ctx, b, "Выбери действие кнопкой или отправь /cancel.")
		return
	}
	if d.promptID == 0 {
		d.askField(ctx, b)
		return
	}
	if msg.ID <= d.promptID {
		return
	}
	if d.step == enterPhoto {
		if len(msg.Photo) == 0 {
			d.send(ctx, b, "Пришли изображение как фото или воспользуйся кнопкой под вопросом.")
			return
		}
		photo, err := d.downloadPhoto(ctx, b, msg.Photo[len(msg.Photo)-1].FileID)
		if err != nil {
			telegramError(b, err)
			d.send(ctx, b, "Не удалось сохранить фото. Попробуй отправить JPEG до 5 МиБ ещё раз.")
			return
		}
		d.finish(ctx, b, photo)
		return
	}
	if value == "" {
		d.send(ctx, b, "Для этого поля нужно текстовое сообщение.")
		return
	}
	if err := d.setField(value); err != nil {
		d.send(ctx, b, err.Error())
		return
	}
	d.step++
	d.askField(ctx, b)
}

func (d *telegramDialog) list(ctx context.Context, b *bot.Bot) {
	gifts, err := d.gifts(ctx, 0)
	if err != nil {
		log.Printf("list gifts: %v", err)
		d.send(ctx, b, "Не удалось загрузить список. Попробуй ещё раз.")
		return
	}
	if len(gifts) == 0 {
		d.send(ctx, b, "Вишлист пока пуст.")
		return
	}
	var page strings.Builder
	for _, item := range gifts {
		line := item.Category + " — " + item.Name + "\n"
		if page.Len()+len(line) > 4000 {
			d.send(ctx, b, page.String())
			page.Reset()
		}
		page.WriteString(line)
	}
	d.send(ctx, b, page.String())
}

func (d *telegramDialog) picker(ctx context.Context, b *bot.Bot, page int) {
	gifts, err := d.gifts(ctx, 0)
	if err != nil {
		log.Printf("list gifts: %v", err)
		d.send(ctx, b, "Не удалось загрузить список. Попробуй ещё раз.")
		d.reset(idle)
		return
	}
	if len(gifts) == 0 {
		d.send(ctx, b, "Вишлист пока пуст.")
		d.reset(idle)
		return
	}
	const pageSize = 8
	pages := (len(gifts)-1)/pageSize + 1
	if page < 0 || page >= pages {
		return
	}
	var rows [][]models.InlineKeyboardButton
	for _, g := range gifts[page*pageSize : min((page+1)*pageSize, len(gifts))] {
		label := fmt.Sprintf("%s · %d", shorten(g.Name, 48), g.ID)
		rows = append(rows, []models.InlineKeyboardButton{button(label, "pick:"+strconv.FormatInt(g.ID, 10))})
	}
	var navigation []models.InlineKeyboardButton
	if page > 0 {
		navigation = append(navigation, button("Назад", "page:"+strconv.Itoa(page-1)))
	}
	if page+1 < pages {
		navigation = append(navigation, button("Дальше", "page:"+strconv.Itoa(page+1)))
	}
	if len(navigation) != 0 {
		rows = append(rows, navigation)
	}
	text := fmt.Sprintf("Выбери подарок · %d/%d", page+1, pages)
	if d.promptID == 0 {
		d.promptID = d.send(ctx, b, text, rows...)
		return
	}
	_, err = b.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID: d.adminID, MessageID: d.promptID, Text: text,
		ReplyMarkup: models.InlineKeyboardMarkup{InlineKeyboard: rows},
	})
	if err != nil {
		telegramError(b, err)
	}
}

func (d *telegramDialog) callback(ctx context.Context, b *bot.Bot, q *models.CallbackQuery) {
	if q.From.ID != d.adminID {
		return
	}
	msg := q.Message.Message
	active := msg != nil && d.privateChat(msg.Chat) && d.promptID != 0 && msg.ID == d.promptID
	answer := &bot.AnswerCallbackQueryParams{CallbackQueryID: q.ID}
	if !active {
		answer.Text = "Эта кнопка уже не действует."
	}
	if _, err := b.AnswerCallbackQuery(ctx, answer); err != nil {
		telegramError(b, err)
	}
	if !active {
		return
	}
	action, arg, _ := strings.Cut(q.Data, ":")
	switch {
	case action == "cancel":
		d.reset(idle)
		d.send(ctx, b, "Диалог отменён.")
	case d.step == pickGift && action == "page":
		if page, err := strconv.Atoi(arg); err == nil {
			d.picker(ctx, b, page)
		}
	case d.step == pickGift && action == "pick":
		d.selectGift(ctx, b, arg)
	case d.step == pickAction && action == "edit":
		d.step = enterCategory
		d.askField(ctx, b)
	case d.step == pickAction && action == "delete":
		d.step = confirmDelete
		d.promptID = d.send(ctx, b, fmt.Sprintf("Удалить «%s» из вишлиста?", d.gift.Name),
			[]models.InlineKeyboardButton{button("Да, удалить", "confirm"), button("Отмена", "cancel")})
	case d.step == confirmDelete && action == "confirm":
		photo, err := d.deleteGift(ctx, d.gift.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			log.Printf("delete gift: %v", err)
			d.send(ctx, b, "Не удалось удалить подарок. Попробуй ещё раз.")
			return
		}
		d.removePhoto(photo)
		d.reset(idle)
		d.send(ctx, b, "Подарок удалён.")
	case d.step >= enterCategory && action == "skip" && (d.gift.ID != 0 || d.step >= enterURL):
		if d.step == enterPhoto {
			d.finish(ctx, b, d.gift.Image)
			return
		}
		d.step++
		d.askField(ctx, b)
	case d.step >= enterURL && action == "clear" && d.gift.ID != 0:
		switch d.step {
		case enterURL:
			d.gift.ProductURL = ""
		case enterPrice:
			d.gift.PriceKopecks = nil
		case enterDescription:
			d.gift.Description = ""
		case enterDetails:
			d.gift.Details = nil
		case enterPhoto:
			d.finish(ctx, b, "")
			return
		}
		d.step++
		d.askField(ctx, b)
	}
}

func (d *telegramDialog) selectGift(ctx context.Context, b *bot.Bot, arg string) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || id <= 0 {
		return
	}
	gifts, err := d.gifts(ctx, id)
	if err != nil {
		log.Printf("find gift: %v", err)
		d.send(ctx, b, "Не удалось загрузить подарок. Попробуй ещё раз.")
		return
	}
	if len(gifts) == 0 {
		d.send(ctx, b, "Подарок уже недоступен.")
		d.picker(ctx, b, 0)
		return
	}
	d.step, d.gift = pickAction, gifts[0]
	d.promptID = d.send(ctx, b, fmt.Sprintf("Что сделать с подарком «%s»?", d.gift.Name),
		[]models.InlineKeyboardButton{button("Изменить", "edit"), button("Удалить", "delete")})
}

func shorten(value string, limit int) string {
	if runes := []rune(value); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return value
}

func (d *telegramDialog) askField(ctx context.Context, b *bot.Bot) {
	var prompt, current string
	switch d.step {
	case enterCategory:
		prompt, current = "Введи группу, например «Аудио».", d.gift.Category
	case enterName:
		prompt, current = "Введи название подарка.", d.gift.Name
	case enterURL:
		prompt, current = "Пришли ссылку на покупку.", d.gift.ProductURL
	case enterPrice:
		prompt = "Укажи цену в рублях, например 2490 или 2490,50."
		if d.gift.PriceKopecks != nil {
			price := *d.gift.PriceKopecks
			current = fmt.Sprintf("%d ₽", price/100)
			if price%100 != 0 {
				current = fmt.Sprintf("%d,%02d ₽", price/100, price%100)
			}
		}
	case enterDescription:
		prompt, current = "Введи описание.", d.gift.Description
	case enterDetails:
		prompt, current = "Пришли характеристики одним сообщением, по одной на строку. Например:\nЦвет: Чёрный\nИмпеданс: 32 Ом", string(d.gift.Details)
	case enterPhoto:
		prompt = "Пришли изображение как фото."
		if d.gift.Image != "" {
			current = "Фото прикреплено."
		}
	}
	var row []models.InlineKeyboardButton
	switch {
	case d.gift.ID != 0:
		row = append(row, button("Оставить как есть", "skip"))
		if current != "" && d.step >= enterURL {
			row = append(row, button("Очистить", "clear"))
		}
		if current != "" {
			prompt += "\n\nСейчас: " + shorten(current, 200)
		}
	case d.step >= enterURL:
		row = append(row, button("Пропустить", "skip"))
	}
	if len(row) == 0 {
		d.promptID = d.send(ctx, b, prompt)
	} else {
		d.promptID = d.send(ctx, b, prompt, row)
	}
}

func (d *telegramDialog) setField(value string) error {
	switch d.step {
	case enterCategory, enterName:
		if utf8.RuneCountInString(value) > 120 {
			return errors.New("Максимум 120 символов. Попробуй ещё раз.")
		}
		if d.step == enterCategory {
			d.gift.Category = value
		} else {
			d.gift.Name = value
		}
	case enterURL:
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.Contains(value, "\\") {
			return errors.New("Укажи полную ссылку на покупку с http:// или https://.")
		}
		d.gift.ProductURL = value
	case enterPrice:
		rubles, kopecks, hasFraction := strings.Cut(strings.ReplaceAll(value, ",", "."), ".")
		invalid := errors.New("Укажи сумму в рублях с точностью до копейки, например 2490,50.")
		if rubles == "" || len(kopecks) > 2 || (hasFraction && kopecks == "") {
			return invalid
		}
		price, err := strconv.ParseUint(rubles+kopecks+strings.Repeat("0", 2-len(kopecks)), 10, 52)
		if err != nil {
			return invalid
		}
		amount := int64(price)
		d.gift.PriceKopecks = &amount
	case enterDescription:
		d.gift.Description = value
	case enterDetails:
		var pairs [][2]string
		for line := range strings.SplitSeq(value, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			label, val, _ := strings.Cut(line, ":")
			label, val = strings.TrimSpace(label), strings.TrimSpace(val)
			if label == "" || val == "" {
				return errors.New("Для каждой характеристики используй формат «Название: значение». Попробуй ещё раз.")
			}
			pairs = append(pairs, [2]string{label, val})
		}
		data, err := json.Marshal(pairs)
		if err != nil {
			return err
		}
		d.gift.Details = data
	}
	return nil
}

func (d *telegramDialog) finish(ctx context.Context, b *bot.Bot, photo string) {
	g := d.gift
	g.Image = photo
	id, err := d.saveGift(ctx, g)
	if err != nil {
		if photo != d.gift.Image {
			d.removePhoto(photo)
		}
		if errors.Is(err, sql.ErrNoRows) {
			d.reset(idle)
			d.send(ctx, b, "Подарок уже недоступен.")
			return
		}
		log.Printf("save gift: %v", err)
		d.send(ctx, b, "Не удалось сохранить подарок. Попробуй ещё раз.")
		return
	}
	if photo != d.gift.Image {
		d.removePhoto(d.gift.Image)
	}
	d.reset(idle)
	d.send(ctx, b, fmt.Sprintf("Подарок «%s» сохранён. ID %d.", g.Name, id))
}

func (w *wishlist) downloadPhoto(ctx context.Context, b *bot.Bot, fileID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	file, err := b.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		return "", err
	}
	const maxSize = 5 << 20
	if file.FilePath == "" || file.FileSize > maxSize {
		return "", errors.New("photo unavailable or too large")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.FileDownloadLink(file), nil)
	if err != nil {
		return "", err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download photo: HTTP %d", res.StatusCode)
	}
	return w.savePhoto(res.Body, maxSize)
}

func (w *wishlist) savePhoto(src io.Reader, maxSize int64) (string, error) {
	tmp, err := os.CreateTemp(w.photos, ".upload-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, io.LimitReader(src, maxSize+1))
	if err != nil {
		return "", err
	}
	if size > maxSize {
		return "", errors.New("photo too large")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if _, err := jpeg.DecodeConfig(tmp); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	name := rand.Text() + ".jpg"
	return name, os.Rename(tmp.Name(), filepath.Join(w.photos, name))
}

func (w *wishlist) removePhoto(name string) {
	if !validPhotoName(name) {
		return
	}
	if err := os.Remove(filepath.Join(w.photos, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("remove photo: %v", err)
	}
}

func validPhotoName(name string) bool {
	return strings.HasSuffix(name, ".jpg") && !strings.ContainsAny(name, `/\`) && filepath.IsLocal(name)
}
