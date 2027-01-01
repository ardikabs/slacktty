package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

const scrollback = 10000

// Session is one process on a PTY, plus an in-memory screen that plays the
// role tmux capture-pane would.
type Session struct {
	cmd    *exec.Cmd
	pty    *os.File
	input  chan []byte
	exited chan struct{} // closed once the process is gone
	done   chan struct{} // closed once its output is read too

	mu     sync.Mutex // guards everything below
	emu    *cvt.Emulator
	rows   int
	start  int // absolute line where the latest command was typed; -1 = show all
	rec    *os.File
	recAt  time.Time
	last   time.Time // last user input
	closed bool

	hideCursor bool
}

func StartSession(command []string, cols, rows int, recording, user string) (*Session, error) {
	rec, err := os.OpenFile(recording, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = childEnv()
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	if err != nil {
		rec.Close()
		return nil, err
	}
	if f, err = pollable(f); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		rec.Close()
		return nil, err
	}
	now := time.Now()
	s := &Session{
		cmd: cmd, pty: f, input: make(chan []byte, 64), exited: make(chan struct{}), done: make(chan struct{}),
		emu: cvt.NewEmulator(cols, rows), rows: rows, start: -1,
		rec: rec, recAt: now, last: now,
	}
	s.emu.SetScrollbackSize(scrollback)
	s.emu.SetCallbacks(cvt.Callbacks{CursorVisibility: func(visible bool) { s.hideCursor = !visible }})
	header, _ := json.Marshal(map[string]any{
		"version": 2, "width": cols, "height": rows, "timestamp": now.Unix(), "title": "slack user " + user,
	})
	fmt.Fprintf(rec, "%s\n", header)

	go s.wait()
	go s.readOutput()
	go s.forwardReplies()
	go s.writeInput()
	slog.Debug("PTY session started", "pid", cmd.Process.Pid, "command", command, "cols", cols, "rows", rows, "recording", recording, "user", user)
	return s, nil
}

// pollable reopens the PTY in non-blocking mode, so Close interrupts a pending Read.
func pollable(f *os.File) (*os.File, error) {
	defer f.Close()
	fd, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_DUPFD_CLOEXEC, 0)
	if e != 0 {
		return nil, e
	}
	if err := syscall.SetNonblock(int(fd), true); err != nil {
		syscall.Close(int(fd))
		return nil, err
	}
	return os.NewFile(fd, "pty"), nil
}

// wait ends the session when the shell exits. Background jobs can hold the
// terminal open, so the PTY is closed rather than read until end of file.
func (s *Session) wait() {
	err := s.cmd.Wait()
	slog.Debug("session process exited", "pid", s.cmd.Process.Pid, "err", err)
	close(s.exited)
	select {
	case <-s.done:
	case <-time.After(300 * time.Millisecond): // let the last output arrive
	}
	s.pty.Close()
}

// childEnv passes on only harmless variables, so Slack tokens never reach the shell.
func childEnv() []string {
	env := []string{"TERM=xterm-256color"}
	for _, k := range []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (s *Session) readOutput() {
	buf := make([]byte, 32*1024)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.emu.Write(buf[:n])
			s.record("o", string(buf[:n]))
			s.mu.Unlock()
		}
		if err != nil {
			slog.Debug("PTY read loop ended", "pid", s.cmd.Process.Pid, "err", err)
			break
		}
	}
	<-s.exited
	s.mu.Lock()
	s.closed = true
	s.rec.Close()
	s.mu.Unlock()
	close(s.done)
	s.emu.Close()
}

// forwardReplies returns the emulator's answers to terminal queries (such as
// "where is the cursor?"). It must always drain, or emu.Write would block.
func (s *Session) forwardReplies() {
	buf := make([]byte, 1024)
	for {
		n, err := s.emu.Read(buf)
		if n > 0 {
			select {
			case s.input <- bytes.Clone(buf[:n]):
			default:
				slog.Debug("dropped emulator reply, input buffer full", "pid", s.cmd.Process.Pid, "bytes", n)
			}
		}
		if err != nil {
			slog.Debug("emulator reply loop ended", "pid", s.cmd.Process.Pid, "err", err)
			return
		}
	}
}

func (s *Session) writeInput() {
	for {
		select {
		case b := <-s.input:
			if _, err := s.pty.Write(b); err != nil {
				slog.Debug("PTY write failed", "pid", s.cmd.Process.Pid, "err", err)
				return
			}
		case <-s.done:
			return
		}
	}
}

// Send types bytes into the terminal. newView makes later Views begin at this command.
func (s *Session) Send(data string, newView bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("session has ended")
	}
	select {
	case s.input <- []byte(data):
	default:
		return errors.New("terminal is not reading input, nothing was sent")
	}
	s.last = time.Now()
	s.record("i", data)
	if newView {
		s.start = s.emu.ScrollbackLen() + s.emu.CursorPosition().Y
	} else {
		s.start = -1
	}
	return nil
}

// Screen returns every row of the terminal, blank ones included, so its height
// never changes. The cursor is drawn when it sits after the text of its row.
func (s *Session) Screen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]string, s.rows)
	for i, line := range strings.Split(s.emu.String(), "\n") {
		if i < s.rows {
			rows[i] = strings.TrimRight(line, " \r")
		}
	}
	at := s.emu.CursorPosition()
	if !s.closed && !s.hideCursor && at.Y < s.rows {
		if gap := at.X - ansi.StringWidth(rows[at.Y]); gap >= 0 {
			rows[at.Y] += strings.Repeat(" ", gap) + "█"
		}
	}
	return rows
}

// View returns the visible screen, cut to the latest command where possible.
func (s *Session) View() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := strings.Split(s.emu.String(), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \r")
	}
	hidden := 0
	sb, y := s.emu.ScrollbackLen(), s.emu.CursorPosition().Y
	// Full-screen programs, a cleared screen or a full scrollback: show everything.
	if s.start >= 0 && !s.emu.IsAltScreen() && sb < scrollback && s.start <= sb+y {
		if s.start >= sb {
			lines = lines[min(s.start-sb, len(lines)):]
		} else {
			hidden = sb - s.start
		}
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out := strings.Join(lines, "\n")
	if hidden > 0 {
		out = fmt.Sprintf("[... %d earlier lines]\n%s", hidden, out)
	}
	return out
}

func (s *Session) Idle() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.last)
}

// Stop hangs up, like closing a terminal window, then kills what is left.
func (s *Session) Stop() {
	slog.Debug("stopping session", "pid", s.cmd.Process.Pid)
	s.signal(syscall.SIGHUP)
	select {
	case <-s.done:
		return
	case <-time.After(2 * time.Second):
	}
	slog.Debug("session did not exit after SIGHUP, sending SIGKILL", "pid", s.cmd.Process.Pid)
	s.signal(syscall.SIGKILL)
	s.pty.Close() // the kernel hangs up even on processes we may not signal
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		slog.Warn("session process did not exit after SIGKILL", "pid", s.cmd.Process.Pid)
	}
}

func (s *Session) signal(sig syscall.Signal) {
	select {
	case <-s.exited: // the pid may have been reused
	default:
		slog.Debug("sending signal to process group", "pgid", -s.cmd.Process.Pid, "signal", sig.String())
		syscall.Kill(-s.cmd.Process.Pid, sig)
	}
}

// record appends an asciicast v2 event; replay with `asciinema play FILE`.
func (s *Session) record(kind, data string) {
	if s.closed {
		return
	}
	line, _ := json.Marshal([]any{time.Since(s.recAt).Seconds(), kind, data})
	io.WriteString(s.rec, string(line)+"\n")
}
