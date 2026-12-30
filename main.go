// qelzar is a media server for Jellyfin clients with a built-in downloader.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/vasha-dev/qelzar/internal/app"
	"github.com/vasha-dev/qelzar/internal/jellyfin"
	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/store"
)

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
		slog.Error("qelzar stopped", "err", err)
		os.Exit(1)
	}
}

func defaultData() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "qelzar")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "qelzar")
}

func run() error {
	envPort, err := strconv.Atoi(env("QELZAR_PORT", "8096"))
	if err != nil {
		return fmt.Errorf("QELZAR_PORT: %w", err)
	}
	var (
		data    = flag.String("data", env("QELZAR_DATA", defaultData()), "folder for the database and cache")
		bind    = flag.String("bind", env("QELZAR_BIND", ""), "address to listen on (default: all)")
		port    = flag.Int("port", envPort, "port to listen on")
		ui      = flag.String("ui", os.Getenv("QELZAR_UI"), "folder with a customised copy of the web UI")
		client  = flag.String("jellyfin-web", os.Getenv("QELZAR_JELLYFIN_WEB"), "folder with the official Jellyfin web client, served at /web/")
		ffmpeg  = flag.String("ffmpeg", env("QELZAR_FFMPEG", "ffmpeg"), "ffmpeg program")
		ffprobe = flag.String("ffprobe", env("QELZAR_FFPROBE", "ffprobe"), "ffprobe program")
		show    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *show {
		fmt.Println("qelzar", version, "(Jellyfin API", jellyfin.APIVersion+")")
		return nil
	}
	for _, p := range []string{*ffmpeg, *ffprobe} {
		if _, err := exec.LookPath(p); err != nil {
			return fmt.Errorf("%s is needed but was not found; on Debian or Ubuntu run: sudo apt install ffmpeg", p)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := store.Open(*data)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer st.Close()
	cache := filepath.Join(*data, "cache")

	meta := &library.Metadata{Client: &http.Client{Timeout: 30 * time.Second}, Key: func() string { return st.Setting("tmdb_key") }}
	lib := &library.Library{Store: st, Meta: meta, FFmpeg: *ffmpeg, FFprobe: *ffprobe, CacheDir: cache}
	jf := &jellyfin.Server{Store: st, Lib: lib, Log: slog.Default(), CacheDir: cache, Port: *port, Restart: stop}
	if err := jf.Init(ctx); err != nil {
		return err
	}
	lib.OnChange = jf.LibraryChanged

	a := &app.App{Store: st, Lib: lib, JF: jf, Version: version, UIDir: *ui, WebClientDir: *client}
	if err := a.Init(ctx); err != nil {
		return err
	}
	defer a.Close()

	ln, err := net.Listen("tcp", net.JoinHostPort(*bind, strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: jf.Handler(a.Handler()), ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute}
	go lib.Run(ctx, time.Hour)
	if *bind == "" {
		go func() {
			if err := jf.Discover(ctx, *port); err != nil && ctx.Err() == nil {
				slog.Warn("apps will not find this server automatically", "err", err)
			}
		}()
	}
	go func() {
		<-ctx.Done()
		sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		srv.Shutdown(sctx)
	}()
	slog.Info("qelzar is running", "version", version, "address", ln.Addr().String(), "data", *data)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
