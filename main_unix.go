//go:build !windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/vasha-dev/qelzar/internal/jellyfin"
)

const ffmpegHint = "on Debian or Ubuntu run: sudo apt install ffmpeg"

func taken(int) error { return nil } // listening itself fails then

func defaultData() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "qelzar")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "qelzar")
}

func main() {
	var o options
	err := o.define()
	show := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *show {
		fmt.Println("qelzar", version, "(Jellyfin API", jellyfin.APIVersion+")")
		return
	}
	if err == nil {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		// The service manager starts qelzar again after it has stopped.
		err = serve(ctx, o, nil, stop)
		stop()
	}
	if err != nil {
		slog.Error("qelzar stopped", "err", err)
		os.Exit(1)
	}
}
