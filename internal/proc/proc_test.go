package proc

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("PROC_TICK") != "" {
		for {
			fmt.Println("tick")
			time.Sleep(10 * time.Millisecond)
		}
	}
	os.Exit(m.Run())
}

func TestSuspendAndResume(t *testing.T) {
	cmd := Command(os.Args[0])
	cmd.Env = append(os.Environ(), "PROC_TICK=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	Tie(cmd.Process)
	var ticks atomic.Int64
	go func() {
		for sc := bufio.NewScanner(out); sc.Scan(); {
			ticks.Add(1)
		}
	}()
	grows := func(within time.Duration) bool {
		from := ticks.Load()
		for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if ticks.Load() > from {
				return true
			}
		}
		return false
	}
	if !grows(20 * time.Second) {
		t.Fatal("the process does not run")
	}
	if err := Suspend(cmd.Process); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // what is still in the pipe
	if grows(400 * time.Millisecond) {
		t.Error("the process still runs after Suspend")
	}
	if err := Resume(cmd.Process); err != nil {
		t.Fatal(err)
	}
	if !grows(20 * time.Second) {
		t.Error("the process does not run after Resume")
	}
}

func TestHidden(t *testing.T) {
	dir := t.TempDir()
	want := map[string]bool{".cache": true, "$RECYCLE.BIN": true, "System Volume Information": true, "$9.99 (2008)": false, "Films": false}
	if runtime.GOOS == "windows" {
		want["AppData"] = true
	}
	for n := range want {
		if err := os.Mkdir(filepath.Join(dir, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" {
		if err := Command("attrib", "+h", filepath.Join(dir, "AppData")).Run(); err != nil {
			t.Fatal(err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if got := Hidden(e); got != want[e.Name()] {
			t.Errorf("Hidden(%q) = %v", e.Name(), got)
		}
	}
}

func TestSpace(t *testing.T) {
	free, used, err := Space(t.TempDir())
	if err != nil || free <= 0 || used <= 0 {
		t.Errorf("free %d, used %d, err %v", free, used, err)
	}
	if _, _, err := Space("/no/such/folder"); err == nil {
		t.Error("a folder that does not exist has space")
	}
}
