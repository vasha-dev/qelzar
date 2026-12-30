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
	"path/filepath"
	"runtime"
	"strconv"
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

// options are the settings a person can change from outside.
type options struct {
	data, bind, ui, client, ffmpeg, ffprobe string
	port                                    int
	// How many ports after the wanted one may be tried if it is taken.
	spare int
	// Keeps the computer from going to sleep while busy says so.
	awake func(ctx context.Context, busy func() bool)
}

func (o *options) define() error {
	port, err := strconv.Atoi(env("QELZAR_PORT", "8096"))
	if err != nil {
		return fmt.Errorf("QELZAR_PORT: %w", err)
	}
	flag.StringVar(&o.data, "data", env("QELZAR_DATA", defaultData()), "folder for the database and cache")
	flag.StringVar(&o.bind, "bind", env("QELZAR_BIND", ""), "address to listen on (default: all)")
	flag.IntVar(&o.port, "port", port, "port to listen on")
	flag.StringVar(&o.ui, "ui", os.Getenv("QELZAR_UI"), "folder with a customised copy of the web UI")
	flag.StringVar(&o.client, "jellyfin-web", env("QELZAR_JELLYFIN_WEB", bundled("jellyfin-web")), "folder with the official Jellyfin web client, served at /web/")
	flag.StringVar(&o.ffmpeg, "ffmpeg", env("QELZAR_FFMPEG", program("ffmpeg")), "ffmpeg program")
	flag.StringVar(&o.ffprobe, "ffprobe", env("QELZAR_FFPROBE", program("ffprobe")), "ffprobe program")
	return nil
}

// bundled returns the path of something installed next to this program, or "".
func bundled(name string) string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	p := filepath.Join(filepath.Dir(exe), name)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func program(name string) string {
	if runtime.GOOS == "windows" {
		if p := bundled(filepath.Join("ffmpeg", name+".exe")); p != "" {
			return p
		}
	}
	return name
}

func listen(o *options) (net.Listener, error) {
	var first error
	for p := o.port; p <= o.port+o.spare; p++ {
		var err error
		if o.bind == "" {
			err = taken(p)
		}
		if err == nil {
			var ln net.Listener
			if ln, err = net.Listen("tcp", net.JoinHostPort(o.bind, strconv.Itoa(p))); err == nil {
				o.port = p
				return ln, nil
			}
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// serve runs the server until ctx ends. ready is called with its address once
// it can be used, restart when an administrator asks for one.
func serve(ctx context.Context, o options, ready func(url string), restart func()) error {
	for _, p := range []string{o.ffmpeg, o.ffprobe} {
		if _, err := exec.LookPath(p); err != nil {
			return fmt.Errorf("%s is needed but was not found; %s", p, ffmpegHint)
		}
	}
	ln, err := listen(&o)
	if err != nil {
		return err
	}
	defer ln.Close()
	st, err := store.Open(o.data)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer st.Close()
	cache := filepath.Join(o.data, "cache")

	meta := &library.Metadata{Client: &http.Client{Timeout: 30 * time.Second}, Key: func() string { return st.Setting("tmdb_key") }}
	lib := &library.Library{Store: st, Meta: meta, FFmpeg: o.ffmpeg, FFprobe: o.ffprobe, CacheDir: cache}
	jf := &jellyfin.Server{Store: st, Lib: lib, Log: slog.Default(), CacheDir: cache, Port: o.port, Restart: restart}
	if err := jf.Init(ctx); err != nil {
		return err
	}
	lib.OnChange = jf.LibraryChanged

	a := &app.App{Store: st, Lib: lib, JF: jf, Version: version, UIDir: o.ui, WebClientDir: o.client}
	if err := a.Init(ctx); err != nil {
		return err
	}
	defer a.Close()

	srv := &http.Server{Handler: jf.Handler(a.Handler()), ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute}
	go lib.Run(ctx, time.Hour)
	if o.awake != nil {
		go o.awake(ctx, a.Busy)
	}
	if o.bind == "" {
		go func() {
			if err := jf.Discover(ctx, o.port); err != nil && ctx.Err() == nil {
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
	slog.Info("qelzar is running", "version", version, "address", ln.Addr().String(), "data", o.data)
	if ready != nil {
		ready(fmt.Sprintf("http://localhost:%d", o.port))
	}
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
