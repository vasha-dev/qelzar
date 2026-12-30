//go:build !windows

package proc

import (
	"io/fs"
	"os"
	"os/exec"
	"syscall"
)

func quiet(*exec.Cmd) {}

func markedHidden(fs.DirEntry) bool { return false }

// Suspend pauses a process until Resume is called.
func Suspend(p *os.Process) error { return p.Signal(syscall.SIGSTOP) }
func Resume(p *os.Process) error  { return p.Signal(syscall.SIGCONT) }

// Tie makes a process end when this one does, however that happens. Service
// managers take care of that here.
func Tie(*os.Process) {}

// Space returns the free and used bytes of the disk that holds a path.
func Space(path string) (free, used int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := int64(st.Bsize)
	return int64(st.Bavail) * bs, int64(st.Blocks-st.Bfree) * bs, nil
}

// Drives lists the starting points for browsing folders.
func Drives() []string { return []string{"/"} }
