package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/slack-go/slack"
)

// fakeSlack speaks enough Web API and Socket Mode to drive the real bot.
type fakeSlack struct {
	mu    sync.Mutex
	order []string
	msgs  map[string]string
	conn  chan *websocket.Conn
	ws    *websocket.Conn
	n     int

	maxLen  int
	heights map[string][]int
	threads map[string]string
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/ws":
		c, _ := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
		c.WriteJSON(map[string]any{"type": "hello"})
		f.conn <- c
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	case strings.HasSuffix(r.URL.Path, "apps.connections.open"):
		fmt.Fprintf(w, `{"ok":true,"url":"ws://%s/ws"}`, r.Host)
	default:
		r.ParseForm()
		f.mu.Lock()
		ts := r.Form.Get("ts")
		if strings.HasSuffix(r.URL.Path, "chat.postMessage") {
			f.n++
			ts = fmt.Sprintf("900.%d", f.n)
			f.order = append(f.order, ts)
		}
		text := r.Form.Get("text")
		if raw := r.Form.Get("blocks"); raw != "" {
			var b []struct {
				Elements []struct{ Elements []struct{ Text string } }
			}
			if err := json.Unmarshal([]byte(raw), &b); err != nil {
				panic(err)
			}
			text = b[0].Elements[0].Elements[0].Text
			if f.maxLen > 0 && len([]rune(text)) > f.maxLen {
				f.mu.Unlock()
				fmt.Fprint(w, `{"ok":false,"error":"msg_blocks_too_long"}`)
				return
			}
			f.heights[ts] = append(f.heights[ts], strings.Count(text, "\n")+1)
		}
		f.msgs[ts], f.threads[ts] = text, r.Form.Get("thread_ts")
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": "C1", "ts": ts})
	}
}

func (f *fakeSlack) send(ev map[string]any) {
	f.ws.WriteJSON(map[string]any{"type": "events_api", "envelope_id": fmt.Sprint(time.Now().UnixNano()),
		"payload": map[string]any{"type": "event_callback", "event": ev}})
}

func (f *fakeSlack) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) == 0 {
		return ""
	}
	return f.msgs[f.order[len(f.order)-1]]
}

func (f *fakeSlack) all() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, k := range f.order {
		b.WriteString(f.msgs[k] + "\n---\n")
	}
	return b.String()
}

func setup(t *testing.T, max int) (*fakeSlack, *Bot, string) {
	f := &fakeSlack{msgs: map[string]string{}, heights: map[string][]int{}, threads: map[string]string{}, conn: make(chan *websocket.Conn, 1)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-secret")
	dir := t.TempDir()
	api := slack.New("xoxb-x", slack.OptionAppLevelToken("xapp-x"), slack.OptionAPIURL(srv.URL+"/"))
	bot := NewBot(api, Config{Users: set("U1,U2"), Channels: set("C1"), Command: []string{"/bin/bash", "--norc", "-i"},
		RecordDir: dir, Cols: 80, Rows: 100, ThreadRows: 24, Idle: time.Minute, MaxAge: time.Minute, MaxSessions: max, Refresh: 100 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go serve(ctx, api, bot)
	f.ws = <-f.conn
	return f, bot, dir
}

func TestSplit(t *testing.T) {
	f, bot, _ := setup(t, 2)
	n := 0
	say := func(thread, text string) {
		n++
		f.send(map[string]any{"type": "message", "channel": "C1", "user": "U1", "text": text, "ts": fmt.Sprintf("5.%d", n), "thread_ts": thread})
	}
	get := func(ts string) string { f.mu.Lock(); defer f.mu.Unlock(); return f.msgs[ts] }
	wait := func(want string) {
		t.Helper()
		for end := time.Now().Add(6 * time.Second); !strings.Contains(get("900.1"), want); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("want %q, terminal:\n%s", want, get("900.1"))
			}
		}
	}
	f.send(map[string]any{"type": "app_mention", "channel": "C1", "user": "U1", "text": "<@B> start", "ts": "1.1"})
	wait(" █")
	say("1.1", "echo one")
	wait("\none\n")
	say("900.1", "echo wrong-thread")
	say("1.1", "!!echo a comment")
	say("1.1", "!help")
	say("1.1", "echo two")
	wait("\ntwo\n")
	if s := get("900.1"); strings.Contains(s, "wrong-thread") || strings.Contains(s, "comment") {
		t.Fatal(s)
	}
	f.mu.Lock()
	where := map[string]string{}
	sheets := 0
	for _, ts := range f.order {
		where[strings.SplitN(f.msgs[ts], ".", 2)[0]] = f.threads[ts]
		if strings.Contains(f.msgs[ts], "*Cheatsheet*") && f.threads[ts] == "1.1" {
			sheets++
		}
	}
	f.mu.Unlock()
	if where["Terminal started for <@U1>"] != "1.1" || where["Not sent"] != "900.1" || sheets != 2 {
		t.Fatal(sheets, where)
	}
	say("1.1", "seq 1 98")
	wait("\n98\n")
	if strings.Contains(get("900.1"), "echo one") {
		t.Fatal("did not scroll")
	}
	if os.Getenv("SHOW") != "" {
		fmt.Println(get("900.1"))
	}
	f.mu.Lock()
	f.maxLen = 5000
	f.mu.Unlock()
	say("1.1", "for i in $(seq 200); do printf '%079d\\n' $i; done; echo full")
	wait("do not fit in a Slack message")
	wait("\nfull\n")
	f.mu.Lock()
	f.maxLen = 0
	f.mu.Unlock()
	say("1.1", "clear")
	wait("running")
	say("1.1", "!q")
	wait("── ended: stopped ──")
	bot.Shutdown()

	f.mu.Lock()
	defer f.mu.Unlock()
	top := 0
	for _, ts := range f.order {
		if f.threads[ts] == "" {
			top++
		}
	}
	if top != 1 {
		t.Fatalf("%d messages in the channel, want 1", top)
	}
	fixed := 0
	for _, h := range f.heights["900.1"] {
		if h == 102 {
			fixed++
		}
	}
	t.Logf("heights %v", f.heights["900.1"])
	if fixed != len(f.heights["900.1"]) {
		t.Fatal("height changed")
	}
}

func TestEndToEnd(t *testing.T) {
	f, bot, dir := setup(t, 1)
	n := 100
	say := func(user, text string, extra ...string) map[string]any {
		n++
		ev := map[string]any{"type": "message", "channel": "C1", "user": user, "text": text, "ts": fmt.Sprintf("%d.1", n), "thread_ts": "1.1"}
		for i := 0; i+1 < len(extra); i += 2 {
			ev[extra[i]] = extra[i+1]
		}
		f.send(ev)
		return ev
	}
	waitFor := func(want string) {
		t.Helper()
		for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if strings.Contains(f.last(), want) {
				return
			}
		}
		t.Fatalf("want %q, last message:\n%s", want, f.last())
	}
	mention := func(user, ts string) {
		f.send(map[string]any{"type": "app_mention", "channel": "C1", "user": user, "text": "<@B> start thread", "ts": ts})
	}

	mention("U9", "0.1") // not on the allowlist
	mention("U1", "1.1")
	waitFor("bash-")
	mention("U2", "2.1")
	waitFor("already open")

	say("U1", "echo a&amp;&amp;echo “x  y” &gt;&amp;2")
	waitFor("\nx  y")
	say("U1", "echo <http://example.com|example.com>")
	waitFor("\nexample.com")
	say("U1", "env | grep -c SLACK")
	waitFor("\n0\n")

	dup := say("U1", "echo run &gt;&gt; "+dir+"/count; wc -l "+dir+"/count")
	waitFor("1 " + dir)
	f.send(dup)                         // Slack redelivery
	say("U2", "touch "+dir+"/intruder") // allowed user, not the owner
	say("U9", "touch "+dir+"/intruder") // unknown user
	say("U1", "touch "+dir+"/intruder", "subtype", "message_changed")
	say("U1", "touch "+dir+"/intruder", "channel", "C2")
	say("U1", "sleep 100")
	waitFor("sleep 100")
	say("U1", "!c")
	waitFor("^C")
	say("U1", "wc -l "+dir+"/count")
	waitFor("\n1 " + dir)
	if _, err := os.Stat(dir + "/intruder"); err == nil {
		t.Fatal("unauthorised input ran")
	}

	say("U1", `printf '10%%\r99%%\n'`)
	waitFor("\n99%\n")
	say("U1", "seq 200")
	waitFor("earlier lines]")
	say("U1", `printf '\033[6n'; read -rsd R p; echo got=${#p}`) // cursor query gets an answer
	waitFor("\ngot=")
	say("U1", "top -d 1")
	waitFor("PID")
	say("U1", "!n q")
	waitFor("bash-")
	say("U1", "!bogus")
	waitFor("Unknown command")
	say("U1", "`echo “literal”`")
	waitFor("\n“literal”")
	say("U1", `printf 'f\140\140\140g\n'`)
	waitFor("\nf```g")
	say("U1", "exit")
	waitFor("the shell exited")

	mention("U2", "3.0")
	waitFor("bash-")
	say("U2", "!exit", "thread_ts", "3.0")
	waitFor("Session ended: stopped")

	mention("U2", "3.1")
	waitFor("bash-")
	bot.Shutdown()
	if !strings.Contains(f.last(), "restarting") {
		t.Fatal(f.last())
	}
	if strings.Contains(f.all(), "xoxb-secret") {
		t.Fatal("token leaked")
	}
	casts, _ := filepath.Glob(dir + "/*.cast")
	if len(casts) != 3 {
		t.Fatal(casts)
	}
	if os.Getenv("SHOW") != "" {
		fmt.Println(f.all())
	}
}
