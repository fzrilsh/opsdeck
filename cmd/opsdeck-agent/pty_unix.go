//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

type unixPTY struct {
	master *os.File
	cmd    *exec.Cmd
	shell  string

	waitOnce sync.Once
	exitCode int
	waitErr  error

	closeOnce sync.Once
}

func resolveUnixShell(requested string) string {
	if s := strings.TrimSpace(requested); s != "" {
		if resolved, err := exec.LookPath(s); err == nil {
			return resolved
		}
		return s
	}
	if envShell := strings.TrimSpace(os.Getenv("SHELL")); envShell != "" {
		if _, err := os.Stat(envShell); err == nil {
			return envShell
		}
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/usr/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "/bin/sh"
}

func openPlatformPTY(cols, rows int, requestedShell string) (ptySession, error) {
	master, slave, err := openUnixPTYPair()
	if err != nil {
		return nil, err
	}

	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{
		Row: uint16(rows),
		Col: uint16(cols),
	}); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, fmt.Errorf("set initial pty winsize: %w", err)
	}

	shellPath := resolveUnixShell(requestedShell)
	base := filepath.Base(shellPath)
	var args []string
	if base == "zsh" || base == "bash" {
		args = []string{"-l"}
	}

	cmd := exec.Command(shellPath, args...)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &unix.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		cmd.Dir = home
	}

	env := make([]string, 0, len(os.Environ())+3)
	hasTerm := false
	hasColorTerm := false
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TERM=") {
			hasTerm = true
		} else if strings.HasPrefix(kv, "COLORTERM=") {
			hasColorTerm = true
		}
		env = append(env, kv)
	}
	if !hasTerm {
		env = append(env, "TERM=xterm-256color")
	}
	if !hasColorTerm {
		env = append(env, "COLORTERM=truecolor")
	}
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, fmt.Errorf("start shell %q: %w", shellPath, err)
	}
	_ = slave.Close()

	return &unixPTY{
		master: master,
		cmd:    cmd,
		shell:  shellPath,
	}, nil
}

func (p *unixPTY) Read(buf []byte) (int, error) {
	return p.master.Read(buf)
}

func (p *unixPTY) Write(buf []byte) (int, error) {
	return p.master.Write(buf)
}

func (p *unixPTY) Resize(cols, rows int) error {
	return unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{
		Row: uint16(rows),
		Col: uint16(cols),
	})
}

func (p *unixPTY) Wait() (int, error) {
	p.waitOnce.Do(func() {
		err := p.cmd.Wait()
		p.waitErr = err
		if err == nil {
			p.exitCode = 0
		} else if exitErr, ok := err.(*exec.ExitError); ok {
			p.exitCode = exitErr.ExitCode()
		} else {
			p.exitCode = -1
		}
	})
	return p.exitCode, p.waitErr
}

func (p *unixPTY) Close() error {
	p.closeOnce.Do(func() {
		_ = p.master.Close()
		if p.cmd != nil && p.cmd.Process != nil {
			_ = unix.Kill(-p.cmd.Process.Pid, unix.SIGHUP)
			_ = p.cmd.Process.Kill()
		}
	})
	return nil
}

func (p *unixPTY) Shell() string {
	return p.shell
}
