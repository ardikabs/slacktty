package main

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
)

const usage = "Mention me with `start` for a terminal in the channel, controlled from its thread.\n" +
	"• `start 40` sets the height to 40 rows. `start thread` keeps everything in a thread, one message per command."

const help = "*Cheatsheet*\n" +
	"• `any text`: typed into the terminal, then Enter\n" +
	"• `!!any text`: a comment, never sent to the terminal\n" +
	"• `!help`: this cheatsheet\n" +
	"• `!q` or `!exit`: end the session\n" +
	"• `!c` `!d` `!z`: Ctrl-C, Ctrl-D, Ctrl-Z\n" +
	"• `!esc` `!tab` `!enter` `!space` `!up` `!down` `!left` `!right` `!pgup` `!pgdn`: that key\n" +
	"• `!n any text`: typed without Enter. To leave `less` or `top`, use `!n q`, not `!q`\n" +
	"• Wrap a command in backticks to send it exactly as written\n" +
	"Never type passwords or tokens here: Slack and the recording both keep them."

type Config struct {
	Users, Channels map[string]bool
	Command         []string
	RecordDir       string
	Cols            int
	Rows            int // height in the channel
	ThreadRows      int // height with "start thread"
	Idle, MaxAge    time.Duration
	MaxSessions     int
	Refresh         time.Duration
}

type Bot struct {
	api *slack.Client
	cfg Config

	mu       sync.Mutex
	sessions map[string]*thread // by control thread, and by terminal message
	open     int
	seen     map[string]time.Time // Slack can redeliver events; never run one twice
	stopping bool
	wg       sync.WaitGroup
}

type thread struct {
	channel, owner string
	ts             string // the message that started the session; commands go in its thread
	screen         string // the terminal message in the channel, if split
	split          bool   // terminal in the channel, commands in its thread
	msg, shown     string // terminal message and its current content
	limit          int    // characters that fit in one message
	s              *Session
	fresh          chan struct{} // next render goes in a new message
	stop           chan string   // reason
}

func NewBot(api *slack.Client, cfg Config) *Bot {
	return &Bot{api: api, cfg: cfg, sessions: map[string]*thread{}, seen: map[string]time.Time{}}
}

func (b *Bot) Handle(ev any) {
	switch e := ev.(type) {
	case *slackevents.AppMentionEvent:
		if e.ThreadTimeStamp != "" || e.BotID != "" {
			slog.Debug("ignoring app mention", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp, "thread_ts", e.ThreadTimeStamp, "bot_id", e.BotID)
			return
		}
		if !b.allowed(e.Channel, e.User) {
			slog.Debug("ignoring unauthorized app mention", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp)
			return
		}
		if !b.first("m" + e.Channel + e.TimeStamp) {
			slog.Debug("ignoring duplicate app mention", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp)
			return
		}
		slog.Debug("handling app mention", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp, "text", e.Text)
		b.mention(e)
	case *slackevents.MessageEvent:
		// A subtype means an edit, delete, join, upload...: never input.
		if e.ThreadTimeStamp == "" || e.SubType != "" || e.BotID != "" {
			return
		}
		if !b.allowed(e.Channel, e.User) {
			slog.Debug("ignoring unauthorized thread message", "channel", e.Channel, "user", e.User, "thread", e.ThreadTimeStamp)
			return
		}
		b.mu.Lock()
		t := b.sessions[e.Channel+e.ThreadTimeStamp]
		b.mu.Unlock()
		if t == nil {
			return
		}
		if t.owner != e.User {
			slog.Debug("ignoring non-owner thread reply", "channel", e.Channel, "user", e.User, "owner", t.owner, "thread", e.ThreadTimeStamp)
			return
		}
		if !b.first("r" + e.Channel + e.TimeStamp) {
			slog.Debug("ignoring duplicate thread reply", "channel", e.Channel, "user", e.User, "thread", e.ThreadTimeStamp, "ts", e.TimeStamp)
			return
		}
		if e.ThreadTimeStamp != t.ts {
			slog.Debug("redirecting reply from terminal thread", "channel", e.Channel, "user", e.User, "thread", e.ThreadTimeStamp, "control_thread", t.ts)
			b.post(e.Channel, e.ThreadTimeStamp, "Not sent. Type in the thread of the message that started this session.")
			return
		}
		b.reply(t, e.Text)
	}
}

func (b *Bot) allowed(channel, user string) bool {
	return user != "" && b.cfg.Users[user] && b.cfg.Channels[channel]
}

func (b *Bot) first(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, at := range b.seen {
		if time.Since(at) > time.Hour {
			delete(b.seen, k)
		}
	}
	if _, dup := b.seen[id]; dup {
		return false
	}
	b.seen[id] = time.Now()
	return true
}

func (b *Bot) mention(e *slackevents.AppMentionEvent) {
	t := &thread{channel: e.Channel, owner: e.User, ts: e.TimeStamp, split: true, limit: 12000,
		fresh: make(chan struct{}, 1), stop: make(chan string, 1)}
	words := strings.Fields(e.Text)
	if len(words) < 2 || words[1] != "start" {
		slog.Debug("sending usage for mention", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp)
		b.post(e.Channel, e.TimeStamp, usage)
		return
	}
	rows := 0
	for _, w := range words[2:] {
		n, err := strconv.Atoi(w)
		switch {
		case w == "thread":
			t.split = false
		case err == nil && n >= 5 && n <= 100:
			rows = n
		default:
			slog.Debug("rejecting invalid mention option", "channel", e.Channel, "user", e.User, "ts", e.TimeStamp, "option", w)
			b.post(e.Channel, e.TimeStamp, "I don't understand that option; the height can be 5 to 100 rows.\n"+usage)
			return
		}
	}
	if rows == 0 {
		if rows = b.cfg.Rows; !t.split {
			rows = b.cfg.ThreadRows
		}
	}
	if err := b.start(t, rows); err != nil {
		slog.Warn("failed to start session", "user", e.User, "channel", e.Channel, "thread", e.TimeStamp, "err", err)
		b.post(e.Channel, e.TimeStamp, "Could not start: "+err.Error())
		return
	}
	b.post(t.channel, t.ts, fmt.Sprintf("Terminal started for <@%s>. Reply in this thread to control it; only they can type. It ends after %s idle or %s in total.\n\n%s",
		t.owner, b.cfg.Idle, b.cfg.MaxAge, help))
	go b.run(t)
}

func (b *Bot) start(t *thread, rows int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopping {
		return errors.New("the bot is shutting down")
	}
	if b.open >= b.cfg.MaxSessions {
		return fmt.Errorf("%d sessions are already open", b.open)
	}
	file := filepath.Join(b.cfg.RecordDir, fmt.Sprintf("%s_%s_%s.cast", time.Now().UTC().Format("20060102T150405"), t.owner, t.ts))
	s, err := StartSession(b.cfg.Command, b.cfg.Cols, rows, file, t.owner)
	if err != nil {
		return err
	}
	t.s = s
	if t.split {
		if err := b.render(t, ""); err != nil {
			s.Stop()
			return err
		}
		t.screen = t.msg
		b.sessions[t.channel+t.screen] = t // to redirect replies made there
	}
	b.sessions[t.channel+t.ts] = t
	b.open++
	b.wg.Add(1)
	slog.Info("session started",
		"user", t.owner,
		"channel", t.channel,
		"thread", t.ts,
		"split", t.split,
		"rows", rows,
		"recording", file,
	)
	return nil
}

func (b *Bot) reply(t *thread, text string) {
	cmd, literal := fromSlack(text)
	data, newView := strings.ReplaceAll(cmd, "\n", "\r")+"\r", true
	if !literal && strings.HasPrefix(cmd, "!") {
		newView = false
		key, isKey := keys[cmd]
		rest, isRaw := strings.CutPrefix(cmd, "!n ")
		switch {
		case isKey:
			slog.Debug("sending special key", "channel", t.channel, "thread", t.ts, "key", cmd)
			data = key
		case isRaw:
			slog.Debug("sending raw input", "channel", t.channel, "thread", t.ts, "bytes", len(rest))
			data = rest
		case strings.HasPrefix(cmd, "!!"):
			slog.Debug("ignoring comment", "channel", t.channel, "thread", t.ts)
			return
		case cmd == "!help":
			slog.Debug("sending help", "channel", t.channel, "thread", t.ts)
			b.post(t.channel, t.ts, help)
			return
		case cmd == "!q", cmd == "!exit", cmd == "!stop":
			slog.Debug("stopping session by user command", "channel", t.channel, "thread", t.ts, "cmd", cmd)
			t.end("stopped")
			return
		default:
			slog.Debug("unknown bang command", "channel", t.channel, "thread", t.ts, "cmd", cmd)
			b.post(t.channel, t.ts, "Unknown command, nothing was sent. See `!help`, or wrap it in backticks to send it as written.")
			return
		}
	} else {
		slog.Debug("sending terminal input", "channel", t.channel, "thread", t.ts, "bytes", len(data), "literal", literal, "new_view", newView)
	}
	if err := t.s.Send(data, newView); err != nil {
		slog.Warn("failed to send terminal input", "channel", t.channel, "thread", t.ts, "err", err)
		b.post(t.channel, t.ts, "Not sent: "+err.Error())
		return
	}
	select {
	case t.fresh <- struct{}{}:
	default:
	}
}

func (t *thread) end(reason string) {
	select {
	case t.stop <- reason:
	default:
	}
}

// render brings Slack up to date with the screen. In the channel it is always
// the same message at the same height; in a thread each command gets its own.
func (b *Bot) render(t *thread, ended string) error {
	var text string
	to := []slack.MsgOption{slack.MsgOptionText("Terminal", false)} // for notifications
	if t.split {
		foot := "── running ──"
		if ended != "" {
			foot = "── ended: " + ended + " ──"
		}
		// The borders keep Slack from trimming blank rows at the top and bottom.
		text = "── terminal ──\n" + fit(t.s.Screen(), t.limit, true) + "\n" + foot
	} else {
		select {
		case <-t.fresh:
			t.msg, t.shown = "", ""
		default:
		}
		if text = fit(strings.Split(t.s.View(), "\n"), t.limit, false); strings.TrimSpace(text) == "" {
			text = "(blank screen)"
		}
		to = append(to, slack.MsgOptionTS(t.ts))
	}
	if text == t.shown {
		return nil
	}
	to = append(to, codeBlock(text))
	ts, err := t.msg, error(nil)
	action := "post"
	if t.msg == "" {
		_, ts, err = b.api.PostMessage(t.channel, to...)
	} else {
		action = "update"
		_, _, _, err = b.api.UpdateMessage(t.channel, t.msg, to...)
	}
	if err == nil {
		t.msg, t.shown = ts, text
		slog.Debug("rendered terminal screen", "channel", t.channel, "thread", t.ts, "msg_ts", ts, "action", action, "chars", len(text), "ended", ended)
	}
	return err
}

// refresh renders and copes with Slack's limits; the next tick tries again.
func (b *Bot) refresh(t *thread, ended string) {
	err := b.render(t, ended)
	var limited *slack.RateLimitedError
	switch {
	case err == nil:
	case errors.As(err, &limited):
		wait := min(limited.RetryAfter, 30*time.Second)
		slog.Warn("rate limited by Slack", "channel", t.channel, "thread", t.ts, "retry_after", wait)
		time.Sleep(wait)
	case strings.Contains(err.Error(), "too_long") && t.limit > 1000:
		t.limit = t.limit * 3 / 4
		slog.Warn("message too long, reducing limit", "channel", t.channel, "thread", t.ts, "limit", t.limit)
	default:
		slog.Error("render failed", "channel", t.channel, "thread", t.ts, "err", err)
	}
}

func (b *Bot) run(t *thread) {
	defer b.wg.Done()
	tick := time.NewTicker(b.cfg.Refresh)
	defer tick.Stop()
	expire := time.NewTimer(b.cfg.MaxAge)
	defer expire.Stop()

	reason := ""
	for reason == "" {
		select {
		case <-tick.C:
			b.refresh(t, "")
			if t.s.Idle() > b.cfg.Idle {
				reason = "idle for " + b.cfg.Idle.String()
			}
		case <-expire.C:
			reason = "reached the " + b.cfg.MaxAge.String() + " limit"
		case reason = <-t.stop:
		case <-t.s.done:
			reason = "the shell exited"
		}
	}
	b.mu.Lock()
	delete(b.sessions, t.channel+t.screen)
	delete(b.sessions, t.channel+t.ts)
	b.open--
	b.mu.Unlock()
	t.s.Stop()
	for range 5 { // the last screen matters, so retry it
		b.refresh(t, reason)
		if t.split && strings.Contains(t.shown, "── ended: ") || !t.split {
			break
		}
	}
	b.post(t.channel, t.ts, "Session ended: "+reason+".")
	slog.Info("session ended", "user", t.owner, "channel", t.channel, "thread", t.ts, "reason", reason)
}

func (b *Bot) Shutdown() {
	b.mu.Lock()
	b.stopping = true
	active := b.open
	for _, t := range b.sessions {
		t.end("the bot is restarting")
	}
	b.mu.Unlock()
	slog.Info("shutting down bot", "active_sessions", active)
	b.wg.Wait()
}

func (b *Bot) post(channel, ts, text string) {
	if _, _, err := b.api.PostMessage(channel, slack.MsgOptionText(text, false), slack.MsgOptionTS(ts)); err != nil {
		slog.Error("post message failed", "channel", channel, "thread", ts, "err", err)
	}
}
