//go:build !windows

package players

import (
	"os"
	"time"
)

// Most Linux filesystems don't expose creation time through os.FileInfo;
// the modification time is the closest stand-in.
func creationTime(st os.FileInfo) time.Time { return st.ModTime() }
