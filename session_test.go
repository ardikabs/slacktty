package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func startShell(t *testing.T) *Session {
	t.Helper()
	s, err := StartSession([]string{"/bin/bash", "--norc", "-i"}, 80, 24, t.TempDir()+"/r.cast", "U1")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A background job keeps the terminal open after the shell exits.
func TestExitWithBackgroundJob(t *testing.T) {
	s := startShell(t)
	s.Send("sleep 20 & disown; exit\r", true)
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end")
	}
}

// A root-owned foreground process cannot be signalled by an ordinary user.
func TestStopDuringSudo(t *testing.T) {
	if os.Getenv("TEST_SUDO") == "" {
		t.Skip("set TEST_SUDO=1 where passwordless sudo works")
	}
	s := startShell(t)
	s.Send("exec sudo -n bash --norc -c 'echo up=$(id -u); sleep 4242'\r", true)
	for end := time.Now().Add(5 * time.Second); !strings.Contains(s.View(), "\nup=0"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(s.View())
		}
	}
	at := time.Now()
	s.Stop()
	select {
	case <-s.done:
	default:
		t.Fatal("still running")
	}
	if time.Since(at) > 6*time.Second {
		t.Fatal("slow stop")
	}
}
