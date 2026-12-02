package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed dist
var static embed.FS

var giftPage = template.Must(template.ParseFS(static, "dist/wishlist/gift.html"))

func (w *wishlist) publicUser(rw http.ResponseWriter, r *http.Request) (int64, bool) {
	slug := r.PathValue("username")
	if slug == "" {
		return ownerID, true
	}
	var id int64
	err := w.db.QueryRowContext(r.Context(), `SELECT id FROM users WHERE username = ? OR fallback_slug = ?`, slug, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(rw, r)
		return 0, false
	}
	if err != nil {
		log.Printf("look up wishlist: %v", err)
		http.Error(rw, "Could not load wishlist", http.StatusInternalServerError)
		return 0, false
	}
	return id, true
}

func (w *wishlist) routes() http.Handler {
	mux := http.NewServeMux()
	dist, err := fs.Sub(static, "dist")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(dist)
	mux.Handle("GET /", files)

	page := func(rw http.ResponseWriter, r *http.Request) {
		username := r.PathValue("username")
		if username == "gift.html" || r.URL.Query().Has("id") {
			http.NotFound(rw, r)
			return
		}
		if strings.Contains(username, ".") {
			files.ServeHTTP(rw, r)
			return
		}
		if _, ok := w.publicUser(rw, r); !ok {
			return
		}
		http.ServeFileFS(rw, r, dist, "wishlist/index.html")
	}
	mux.HandleFunc("GET /wishlist/{$}", page)
	mux.HandleFunc("GET /wishlist/{username}", page)
	mux.HandleFunc("GET /wishlist/{username}/{$}", page)
	mux.HandleFunc("GET /wishlist/gifts/{number}", w.serveGift)
	mux.HandleFunc("GET /wishlist/{username}/gifts/{number}", w.serveGift)
	list := func(rw http.ResponseWriter, r *http.Request) {
		userID, ok := w.publicUser(rw, r)
		if !ok {
			return
		}
		gifts, err := w.gifts(r.Context(), userID, 0)
		if err != nil {
			log.Printf("list gifts: %v", err)
			http.Error(rw, "Could not load wishlist", http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		rw.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(rw).Encode(gifts); err != nil {
			log.Printf("send gifts: %v", err)
		}
	}
	mux.HandleFunc("GET /wishlist/api/gifts", list)
	mux.HandleFunc("GET /wishlist/{username}/api/gifts", list)
	mux.HandleFunc("GET /wishlist/photos/{name}", func(rw http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !validPhotoName(name) {
			http.NotFound(rw, r)
			return
		}
		exists, err := w.hasPhoto(r.Context(), name)
		if err != nil {
			log.Printf("look up photo: %v", err)
			http.Error(rw, "Could not load photo", http.StatusInternalServerError)
			return
		}
		if !exists {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Cache-Control", "no-cache")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeFile(rw, r, filepath.Join(w.photos, name))
	})
	return mux
}

func (w *wishlist) serveGift(rw http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("number")
	number, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || number < 1 || strconv.FormatInt(number, 10) != raw {
		http.NotFound(rw, r)
		return
	}
	userID, ok := w.publicUser(rw, r)
	if !ok {
		return
	}
	gifts, err := w.gifts(r.Context(), userID, number)
	if err != nil {
		log.Printf("load gift: %v", err)
		http.Error(rw, "Could not load gift", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	var item *gift
	if len(gifts) == 0 {
		rw.WriteHeader(http.StatusNotFound)
	} else {
		item = &gifts[0]
	}
	if err := giftPage.Execute(rw, item); err != nil {
		log.Printf("render gift: %v", err)
	}
}

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dir := os.Getenv("WISHLIST_DATA_DIR")
	if dir == "" {
		dir = "data"
	}
	w, err := openWishlist(dir)
	if err != nil {
		return err
	}
	defer w.db.Close()

	b, err := w.telegram(os.Getenv("TELEGRAM_BOT_TOKEN"), os.Getenv("TELEGRAM_ADMIN_ID"))
	if err != nil {
		return err
	}
	addr := os.Getenv("WISHLIST_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if b != nil {
		botDone := make(chan struct{})
		go func() {
			defer close(botDone)
			b.Start(ctx)
		}()
		defer func() {
			cancel()
			<-botDone
		}()
	}

	server := &http.Server{
		Handler: w.routes(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second,
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	log.Printf("wishlist listening on %s", listener.Addr())
	select {
	case err := <-serveDone:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := server.Shutdown(shutdown); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
