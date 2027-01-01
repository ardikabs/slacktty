// slacktty: a Slack thread is a terminal session on this host.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

func main() {
	level := setupLogger()
	if err := hardenProcess(); err != nil {
		fatal("process hardening failed", "err", err)
	}
	cfg := Config{
		Users:       set(must("ALLOWED_USERS")),
		Channels:    set(must("ALLOWED_CHANNELS")),
		Command:     strings.Fields(env("SHELL_CMD", "/bin/bash -l")),
		RecordDir:   env("RECORD_DIR", "/var/lib/slacktty"),
		Cols:        100,
		Rows:        rows(),
		ThreadRows:  30,
		MaxSessions: 5,
		Refresh:     1200 * time.Millisecond,
		Idle:        duration("IDLE_TIMEOUT", "15m"), MaxAge: duration("MAX_AGE", "2h"),
	}
	if len(cfg.Command) == 0 {
		fatal("SHELL_CMD is empty")
	}
	if err := os.MkdirAll(cfg.RecordDir, 0o700); err != nil {
		fatal("failed to create record directory", "dir", cfg.RecordDir, "err", err)
	}
	slog.Info("starting slacktty",
		"log_level", level.String(),
		"record_dir", cfg.RecordDir,
		"command", cfg.Command,
		"rows", cfg.Rows,
		"thread_rows", cfg.ThreadRows,
		"max_sessions", cfg.MaxSessions,
		"idle_timeout", cfg.Idle,
		"max_age", cfg.MaxAge,
		"allowed_users", len(cfg.Users),
		"allowed_channels", len(cfg.Channels),
	)
	api := slack.New(must("SLACK_BOT_TOKEN"), slack.OptionAppLevelToken(must("SLACK_APP_TOKEN")))
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	bot := NewBot(api, cfg)
	err := serve(ctx, api, bot)
	if ctx.Err() != nil {
		slog.Info("shutdown signal received")
	}
	bot.Shutdown()
	if ctx.Err() == nil {
		fatal("socket mode exited unexpectedly", "err", err)
	}
	slog.Info("shutdown complete")
}

func setupLogger() slog.Level {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	var level slog.Level
	rawLevel := env("LOG_LEVEL", "info")
	if err := level.UnmarshalText([]byte(strings.TrimSpace(rawLevel))); err != nil {
		fatal("invalid LOG_LEVEL", "value", rawLevel, "err", err)
	}
	opts := &slog.HandlerOptions{Level: level}
	rawFormat := strings.ToLower(strings.TrimSpace(env("LOG_FORMAT", "json")))
	var handler slog.Handler
	switch rawFormat {
	case "json":
		handler = slog.NewJSONHandler(os.Stderr, opts)
	case "text":
		handler = slog.NewTextHandler(os.Stderr, opts)
	default:
		fatal("invalid LOG_FORMAT", "value", rawFormat)
	}
	slog.SetDefault(slog.New(handler))
	return level
}

func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

func serve(ctx context.Context, api *slack.Client, bot *Bot) error {
	sm := socketmode.New(api)
	go func() {
		for ev := range sm.Events {
			switch ev.Type {
			case socketmode.EventTypeConnecting:
				slog.Debug("connecting to Slack")
			case socketmode.EventTypeConnected:
				slog.Info("connected to Slack")
			case socketmode.EventTypeConnectionError:
				slog.Warn("Slack connection error", "data", ev.Data)
			case socketmode.EventTypeDisconnect:
				slog.Warn("disconnected from Slack")
			case socketmode.EventTypeInvalidAuth:
				slog.Error("invalid Slack authentication")
			default:
				slog.Debug("socket mode event", "type", ev.Type)
			}
			if ev.Request != nil && ev.Type != socketmode.EventTypeHello {
				sm.Ack(*ev.Request)
			}
			if api, ok := ev.Data.(slackevents.EventsAPIEvent); ok {
				slog.Debug("handling Events API event", "type", api.Type, "inner_type", api.InnerEvent.Type)
				bot.Handle(api.InnerEvent.Data) // in order, so commands are never swapped
			}
		}
	}()
	return sm.RunContext(ctx)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func rows() int {
	raw := env("ROWS", "25")
	n, err := strconv.Atoi(raw)
	if err != nil || n < 5 || n > 100 {
		fatal("ROWS must be 5 to 100", "value", raw)
	}
	return n
}

func must(k string) string {
	v := os.Getenv(k)
	if strings.Trim(v, " ,") == "" {
		fatal("required environment variable missing", "key", k)
	}
	return v
}

func duration(k, def string) time.Duration {
	raw := env(k, def)
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		fatal("environment variable must be a positive duration", "key", k, "value", raw)
	}
	return d
}

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			m[v] = true
		}
	}
	return m
}
