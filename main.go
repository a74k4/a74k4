package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed dist
var static embed.FS

func (w *wishlist) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /wishlist/api/gifts", func(rw http.ResponseWriter, r *http.Request) {
		gifts, err := w.gifts(r.Context(), 0)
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
	})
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
	dist, err := fs.Sub(static, "dist")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(dist))
	return mux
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
