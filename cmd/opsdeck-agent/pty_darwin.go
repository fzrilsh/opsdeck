//go:build darwin

package main

import (
	"bytes"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openUnixPTYPair() (*os.File, *os.File, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}

	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(masterFD), unix.TIOCPTYGRANT, 0); errno != 0 {
		_ = unix.Close(masterFD)
		return nil, nil, fmt.Errorf("ioctl TIOCPTYGRANT: %w", errno)
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(masterFD), unix.TIOCPTYUNLK, 0); errno != 0 {
		_ = unix.Close(masterFD)
		return nil, nil, fmt.Errorf("ioctl TIOCPTYUNLK: %w", errno)
	}

	var nameBuf [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(masterFD), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
		_ = unix.Close(masterFD)
		return nil, nil, fmt.Errorf("ioctl TIOCPTYGNAME: %w", errno)
	}
	nul := bytes.IndexByte(nameBuf[:], 0)
	if nul <= 0 {
		_ = unix.Close(masterFD)
		return nil, nil, fmt.Errorf("invalid slave pty name")
	}
	slavePath := string(nameBuf[:nul])

	slaveFD, err := unix.Open(slavePath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(masterFD)
		return nil, nil, fmt.Errorf("open slave pty %s: %w", slavePath, err)
	}

	return os.NewFile(uintptr(masterFD), "/dev/ptmx"), os.NewFile(uintptr(slaveFD), slavePath), nil
}
