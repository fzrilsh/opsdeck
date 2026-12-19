//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modKernel32ConPTY            = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsoleCheck = modKernel32ConPTY.NewProc("CreatePseudoConsole")
	procUpdateProcThreadAttrRaw  = modKernel32ConPTY.NewProc("UpdateProcThreadAttribute")
)

type windowsConPTY struct {
	hPC     windows.Handle
	inFile  *os.File
	outFile *os.File
	proc    windows.Handle
	thread  windows.Handle
	shell   string

	waitOnce sync.Once
	exitCode int
	waitErr  error

	closeOnce sync.Once
}

func resolveWindowsShell(requested string) string {
	if s := strings.TrimSpace(requested); s != "" {
		if resolved, err := exec.LookPath(s); err == nil {
			return resolved
		}
		return s
	}
	for _, candidate := range []string{"pwsh.exe", "powershell.exe", "cmd.exe"} {
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved
		}
	}
	return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
}

func openPlatformPTY(cols, rows int, requestedShell string) (ptySession, error) {
	if err := procCreatePseudoConsoleCheck.Find(); err != nil {
		return nil, errors.New("Windows ConPTY is not supported on this Windows build (requires Windows 10 1809 / Server 2019 or later)")
	}

	var inRead, inWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("create ConPTY input pipe: %w", err)
	}
	var outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, fmt.Errorf("create ConPTY output pipe: %w", err)
	}

	var hPC windows.Handle
	coord := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.CreatePseudoConsole(coord, inRead, outWrite, 0, &hPC); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		_ = windows.CloseHandle(outWrite)
		return nil, fmt.Errorf("CreatePseudoConsole failed: %w", err)
	}

	// ConPTY duplicates the pipe ends it needs; close our copies so EOF propagates cleanly on shutdown.
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(hPC)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("NewProcThreadAttributeList: %w", err)
	}
	defer attrList.Delete()

	// PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE expects the HPCON handle value itself as lpValue.
	r1, _, callErr := procUpdateProcThreadAttrRaw.Call(
		uintptr(unsafe.Pointer(attrList.List())),
		0,
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		uintptr(hPC),
		unsafe.Sizeof(hPC),
		0,
		0,
	)
	if r1 == 0 {
		windows.ClosePseudoConsole(hPC)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("UpdateProcThreadAttribute: %w", callErr)
	}

	shellPath := resolveWindowsShell(requestedShell)
	cmdLine := windows.ComposeCommandLine([]string{shellPath})
	cmdLineUTF16, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		windows.ClosePseudoConsole(hPC)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, err
	}

	var curDirPtr *uint16
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		curDirPtr, _ = windows.UTF16PtrFromString(home)
	}

	si := &windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
		},
		ProcThreadAttributeList: attrList.List(),
	}
	pi := new(windows.ProcessInformation)

	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(
		nil,
		cmdLineUTF16,
		nil,
		nil,
		false,
		flags,
		nil,
		curDirPtr,
		&si.StartupInfo,
		pi,
	); err != nil {
		windows.ClosePseudoConsole(hPC)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("CreateProcess(%s): %w", shellPath, err)
	}

	return &windowsConPTY{
		hPC:     hPC,
		inFile:  os.NewFile(uintptr(inWrite), "conpty-in"),
		outFile: os.NewFile(uintptr(outRead), "conpty-out"),
		proc:    pi.Process,
		thread:  pi.Thread,
		shell:   shellPath,
	}, nil
}

func (w *windowsConPTY) Read(p []byte) (int, error) {
	return w.outFile.Read(p)
}

func (w *windowsConPTY) Write(p []byte) (int, error) {
	return w.inFile.Write(p)
}

func (w *windowsConPTY) Resize(cols, rows int) error {
	return windows.ResizePseudoConsole(w.hPC, windows.Coord{X: int16(cols), Y: int16(rows)})
}

func (w *windowsConPTY) Wait() (int, error) {
	w.waitOnce.Do(func() {
		_, err := windows.WaitForSingleObject(w.proc, windows.INFINITE)
		if err != nil {
			w.exitCode = -1
			w.waitErr = err
			return
		}
		var code uint32
		if gerr := windows.GetExitCodeProcess(w.proc, &code); gerr != nil {
			w.exitCode = -1
			w.waitErr = gerr
			return
		}
		w.exitCode = int(code)
	})
	return w.exitCode, w.waitErr
}

func (w *windowsConPTY) Close() error {
	w.closeOnce.Do(func() {
		if w.hPC != 0 {
			windows.ClosePseudoConsole(w.hPC)
			w.hPC = 0
		}
		if w.inFile != nil {
			_ = w.inFile.Close()
		}
		if w.outFile != nil {
			_ = w.outFile.Close()
		}
		if w.proc != 0 {
			_ = windows.TerminateProcess(w.proc, 1)
			_ = windows.CloseHandle(w.proc)
			w.proc = 0
		}
		if w.thread != 0 {
			_ = windows.CloseHandle(w.thread)
			w.thread = 0
		}
	})
	return nil
}

func (w *windowsConPTY) Shell() string {
	return w.shell
}
