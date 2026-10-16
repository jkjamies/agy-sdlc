package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unsafe"
)

// maxToken bounds a token read from standard input.
const maxToken = 64 << 10

// readToken reads a secret: from the terminal without echoing it, when in
// is one, or else from in itself, as from a pipe, where nothing echoes.
func readToken(in *os.File, out io.Writer, prompt string) (string, error) {
	old, isTerm := termios(in.Fd())
	if !isTerm {
		b, err := io.ReadAll(io.LimitReader(in, maxToken))
		return strings.TrimSpace(string(b)), err
	}
	quiet := old
	quiet.Lflag &^= syscall.ECHO
	if err := setTermios(in.Fd(), &quiet); err != nil {
		return "", err
	}
	// Echo comes back however this ends, an interrupt too.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-stop:
			_ = setTermios(in.Fd(), &old)
			fmt.Fprintln(out)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		signal.Stop(stop)
		_ = setTermios(in.Fd(), &old)
		fmt.Fprintln(out)
	}()
	fmt.Fprint(out, prompt)
	line, err := bufio.NewReader(io.LimitReader(in, maxToken)).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// termios is the terminal's settings, and whether fd is a terminal.
func termios(fd uintptr) (syscall.Termios, bool) {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlGetTermios, uintptr(unsafe.Pointer(&t)))
	return t, errno == 0
}

func setTermios(fd uintptr, t *syscall.Termios) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlSetTermios, uintptr(unsafe.Pointer(t))); errno != 0 {
		return errno
	}
	return nil
}
