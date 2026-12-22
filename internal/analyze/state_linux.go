package analyze

import (
	"os"
	"syscall"
)

// changeTime returns the time of the last change of a file's content or
// metadata, which the owner of the file cannot set.
func changeTime(info os.FileInfo) syscall.Timespec {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim
	}

	return syscall.Timespec{}
}
