//go:build darwin || freebsd || openbsd || netbsd

package snowman

import (
	"os"
	"syscall"
	"unsafe"
)

const ioctlTIOCGWINSZ = 0x40087468

func queryTerminalSize(file *os.File) (cols, lines int, ok bool) {
	if file == nil {
		return 0, 0, false
	}
	var ws struct {
		Row    uint16
		Col    uint16
		Xpixel uint16
		Ypixel uint16
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), uintptr(ioctlTIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Col == 0 || ws.Row == 0 {
		return 0, 0, false
	}
	return int(ws.Col), int(ws.Row), true
}
