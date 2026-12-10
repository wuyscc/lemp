package ui

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

func (p *Prompter) selectTerminal(question string, options []Option, cursor int, multiple, confirm bool) ([]string, bool, error) {
	file, ok := p.In.(*os.File)
	if !p.Keyboard || !p.UI.o.TTY || !ok || p.yes() || os.Getenv("TERM") == "dumb" || len(options) == 0 {
		return nil, false, nil
	}
	fd := int(file.Fd())
	original, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return nil, false, nil
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	mode := *original
	mode.Lflag &^= unix.ECHO | unix.ICANON | unix.ISIG | unix.IEXTEN
	mode.Iflag &^= unix.IXON
	mode.Cc[unix.VMIN], mode.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &mode); err != nil {
		return nil, false, nil
	}
	defer unix.IoctlSetTermios(fd, ioctlWriteTermios, original)

	// Share the reader with line prompts so characters already buffered for a
	// subsequent question survive the terminal mode change.
	if p.br == nil {
		p.br = bufio.NewReader(file)
	}
	input := terminalMenuInput{fd: fd, signals: signals, reader: p.br}
	menu := newSelectionMenu(options, cursor, multiple, confirm)
	values, err := menu.run(p.UI.Stdout(), question, input.readKey)
	return values, true, err
}

type terminalMenuInput struct {
	fd      int
	signals <-chan os.Signal
	reader  *bufio.Reader
}

const (
	promptPollMillis = 100
	escapePollMillis = 40
)

func (t terminalMenuInput) readByte(timeout int) (byte, error) {
	fds := []unix.PollFd{{Fd: int32(t.fd), Events: unix.POLLIN}}
	for {
		select {
		case <-t.signals:
			return 0, ErrPromptCancelled
		default:
		}
		if t.reader.Buffered() > 0 {
			return t.reader.ReadByte()
		}
		n, err := unix.Poll(fds, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n > 0 {
			return t.reader.ReadByte()
		}
		if timeout == escapePollMillis {
			return 0, nil
		}
	}
}

func (t terminalMenuInput) readKey() (menuKey, error) {
	key, err := t.readByte(promptPollMillis)
	if err != nil {
		return menuUnknown, err
	}
	switch key {
	case '\x03', '\x04':
		return menuUnknown, ErrPromptCancelled
	case '\x1b':
		prefix, err := t.readByte(escapePollMillis)
		if err != nil {
			return menuUnknown, err
		}
		if prefix != '[' && prefix != 'O' {
			return menuUnknown, ErrPromptCancelled
		}
		arrow, err := t.readByte(escapePollMillis)
		if err != nil {
			return menuUnknown, err
		}
		switch arrow {
		case 'A':
			return menuUp, nil
		case 'B':
			return menuDown, nil
		}
	case ' ':
		return menuToggle, nil
	case 'y', 'Y':
		return menuYes, nil
	case 'n', 'N':
		return menuNo, nil
	case '\r', '\n':
		return menuAccept, nil
	}
	return menuUnknown, nil
}

// readTerminalLine keeps canonical editing and restores echo after cancellation.
func (p *Prompter) readTerminalLine(file *os.File, secret bool) (string, error) {
	fd := int(file.Fd())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if secret {
		original, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
		if err != nil {
			return "", err
		}
		mode := *original
		mode.Lflag &^= unix.ECHO
		mode.Lflag |= unix.ICANON | unix.ISIG
		mode.Iflag |= unix.ICRNL
		if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &mode); err != nil {
			return "", err
		}
		defer func() {
			_ = unix.IoctlSetTermios(fd, ioctlWriteTermios, original)
			fmt.Fprintln(p.UI.Stdout())
		}()
	}
	if p.br == nil {
		p.br = bufio.NewReader(file)
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		select {
		case <-signals:
			return "", ErrPromptCancelled
		default:
		}
		if p.br.Buffered() > 0 {
			return p.readBufferedLine()
		}
		n, err := unix.Poll(fds, promptPollMillis)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return "", err
		}
		if n > 0 {
			select {
			case <-signals:
				return "", ErrPromptCancelled
			default:
				return p.readBufferedLine()
			}
		}
	}
}
