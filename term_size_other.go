//go:build !linux && !android && !darwin && !freebsd && !openbsd && !netbsd

package snowman

import "os"

func queryTerminalSize(_ *os.File) (cols, lines int, ok bool) {
	return 0, 0, false
}
