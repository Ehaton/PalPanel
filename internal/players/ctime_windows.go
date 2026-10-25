//go:build windows

package players

import (
	"os"
	"syscall"
	"time"
)

func creationTime(st os.FileInfo) time.Time {
	if d, ok := st.Sys().(*syscall.Win32FileAttributeData); ok {
		return time.Unix(0, d.CreationTime.Nanoseconds())
	}
	return st.ModTime()
}
