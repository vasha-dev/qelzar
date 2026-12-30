// Package proc hides what differs between operating systems when running other
// programs and looking at disks.
package proc

import (
	"context"
	"io/fs"
	"os/exec"
	"strings"
)

// Hidden reports whether something in a folder is not meant for people, such as
// the recycle bin of a disk.
func Hidden(e fs.DirEntry) bool {
	n := e.Name()
	return strings.HasPrefix(n, ".") || strings.EqualFold(n, "$RECYCLE.BIN") || n == "System Volume Information" || n == "lost+found" || markedHidden(e)
}

// Command is exec.Command without a console window popping up on Windows.
func Command(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	quiet(c)
	return c
}

// CommandContext is exec.CommandContext without a console window.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	quiet(c)
	return c
}
