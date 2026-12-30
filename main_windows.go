package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// On Windows qelzar is an ordinary program of the signed-in user, with an icon
// next to the clock instead of a window.

//go:embed packaging/windows/qelzar.ico
var trayIcon []byte

const ffmpegHint = "run the qelzar setup again to restore it"

const (
	mutexName = `Local\qelzar-running`
	quitName  = `Local\qelzar-quit`
	runKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
)

func defaultData() string {
	d, err := os.UserCacheDir() // %LocalAppData%
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "qelzar")
}

func utf16(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

func complain(text string) {
	windows.MessageBox(0, utf16(text), utf16("qelzar"), windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

func open(target string) {
	if err := windows.ShellExecute(0, utf16("open"), utf16(target), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		slog.Warn("cannot open", "target", target, "err", err)
	}
}

// claim makes sure only one qelzar runs per user, waiting for an earlier one
// that is on its way out.
func claim(wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		h, err := windows.CreateMutex(nil, false, utf16(mutexName))
		if err == nil {
			return true // kept until the program ends
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// stopRunning asks a running qelzar to end and waits until it has.
func stopRunning() bool {
	if h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, utf16(quitName)); err == nil {
		windows.SetEvent(h)
		windows.CloseHandle(h)
	}
	return claim(40 * time.Second)
}

// taken reports whether another program uses a port. Windows would let us listen
// on all addresses even so, but the other one would get part of the connections.
func taken(port int) error {
	for _, a := range [][2]string{{"tcp4", "0.0.0.0"}, {"tcp4", "127.0.0.1"}, {"tcp6", "::1"}} {
		ln, err := net.Listen(a[0], net.JoinHostPort(a[1], strconv.Itoa(port)))
		if err == nil {
			ln.Close()
		} else if errors.Is(err, windows.WSAEADDRINUSE) || errors.Is(err, windows.WSAEACCES) {
			return err
		}
	}
	return nil
}

func startsWithWindows() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("qelzar")
	return err == nil
}

func setStartsWithWindows(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		return k.DeleteValue("qelzar")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("qelzar", `"`+exe+`" -background`)
}

// stayAwake keeps the PC from going to sleep while qelzar is busy. The request
// belongs to the thread that makes it.
func stayAwake(ctx context.Context, busy func() bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const continuous, system = 0x80000000, 1
	state := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	defer state.Call(continuous)
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		if busy() {
			state.Call(continuous | system)
		} else {
			state.Call(continuous)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// logTo sends the log, and the last words of a crash, to a file.
func logTo(path string) error {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 5<<20 {
		os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(f, nil)))
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

func main() {
	var o options
	err := o.define()
	o.spare = 9 // Jellyfin itself, or qelzar in WSL, may already use the port
	o.awake = stayAwake
	background := flag.Bool("background", false, "do not open the browser")
	stopIt := flag.Bool("stop", false, "stop the qelzar that is running")
	again := flag.Bool("restarted", false, "wait for an earlier qelzar to end")
	flag.Parse()
	if *stopIt {
		if !stopRunning() {
			os.Exit(1)
		}
		return
	}
	if err != nil {
		complain(err.Error())
		os.Exit(1)
	}
	if err := os.MkdirAll(o.data, 0o700); err != nil {
		complain("The folder for settings cannot be created:\n" + err.Error())
		os.Exit(1)
	}
	addressFile := filepath.Join(o.data, "address.txt")
	wait := time.Duration(0)
	if *again {
		wait = 40 * time.Second
	}
	if !claim(wait) {
		// Starting it a second time means: show it to me.
		if b, err := os.ReadFile(addressFile); err == nil && !*background {
			open(strings.TrimSpace(string(b)))
		}
		return
	}
	logFile := filepath.Join(o.data, "qelzar.log")
	if err := logTo(logFile); err != nil {
		complain("The log file cannot be written:\n" + err.Error())
	}

	ctx, stop := context.WithCancel(context.Background())
	var restart atomic.Bool
	finished := make(chan struct{})
	quit, err := windows.CreateEvent(nil, 1, 0, utf16(quitName))
	if err == nil || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.ResetEvent(quit)
		go func() {
			windows.WaitForSingleObject(quit, windows.INFINITE)
			stop()
		}()
	}

	var address atomic.Value
	address.Store("")
	show := func() {
		if a := address.Load().(string); a != "" {
			open(a)
		}
	}
	begin := func() {
		systray.SetIcon(trayIcon)
		systray.SetTooltip("qelzar is starting")
		systray.SetOnTapped(show)
		openItem := systray.AddMenuItem("Open qelzar", "")
		startItem := systray.AddMenuItemCheckbox("Start with Windows", "", startsWithWindows())
		logItem := systray.AddMenuItem("Show log", "")
		systray.AddSeparator()
		quitItem := systray.AddMenuItem("Quit", "")
		go func() {
			for {
				select {
				case <-openItem.ClickedCh:
					show()
				case <-startItem.ClickedCh:
					on := !startItem.Checked()
					if err := setStartsWithWindows(on); err != nil {
						slog.Warn("cannot change the start setting", "err", err)
					} else if on {
						startItem.Check()
					} else {
						startItem.Uncheck()
					}
				case <-logItem.ClickedCh:
					open(logFile)
				case <-quitItem.ClickedCh:
					systray.SetTooltip("qelzar is stopping")
					stop()
				case <-finished:
					return
				}
			}
		}()
		go func() {
			err := serve(ctx, o, func(url string) {
				address.Store(url)
				os.WriteFile(addressFile, []byte(url), 0o600)
				systray.SetTooltip("qelzar is running at " + strings.TrimPrefix(url, "http://"))
				if !*background && !*again {
					show()
				}
			}, func() { restart.Store(true); stop() })
			close(finished)
			os.Remove(addressFile)
			if err != nil {
				slog.Error("qelzar stopped", "err", err)
				complain("qelzar had to stop:\n\n" + err.Error() + "\n\nThe log is in " + logFile)
			} else {
				slog.Info("qelzar has stopped")
			}
			systray.Quit()
		}()
	}
	systray.Run(begin, func() {
		// Also reached when the user signs out: leave the data in order.
		stop()
		select {
		case <-finished:
		case <-time.After(20 * time.Second):
		}
	})
	if restart.Load() {
		if exe, err := os.Executable(); err == nil {
			exec.Command(exe, append([]string{"-restarted"}, os.Args[1:]...)...).Start()
		}
	}
}
