//go:build !linux

package analyze

import (
	"os"
	"syscall"
)

// changeTime is unknown outside Linux, where lean-media runs in its image.
func changeTime(os.FileInfo) syscall.Timespec {
	return syscall.Timespec{}
}
