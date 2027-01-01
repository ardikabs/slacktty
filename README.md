# slacktty

A Slack bot for interactive host terminal sessions over Socket Mode (no inbound port). The bot posts a fixed-height terminal in the channel, and you type commands from the thread of your start message.

## Set up

1. At api.slack.com/apps, create an app **from a manifest** and paste `deploy/manifest.yaml`.
   Install it to get the bot token (`xoxb-`). Under Basic Information, create an
   app-level token with `connections:write` (`xapp-`).
2. Build for Linux:

       make build

   Or directly with Go:

       go mod tidy
       go test ./...
       CGO_ENABLED=0 go build -o bin/slacktty .

3. Install on the bastion:

       sudo useradd --create-home --shell /bin/bash slacktty
       sudo install -m 755 bin/slacktty /usr/local/bin/
       sudo install -m 600 deploy/slacktty.env.example /etc/slacktty.env
       sudo install -m 644 deploy/slacktty.service /etc/systemd/system/
       sudoedit /etc/slacktty.env
       sudo systemctl daemon-reload
       sudo systemctl enable --now slacktty
       journalctl -u slacktty -f      # expect "connected to Slack"

4. Invite the bot to a private channel in `ALLOWED_CHANNELS`, then post `@terminal start`.

Run only one instance: Slack splits events between connections of the same app.

## Use

| Post in the channel | Effect |
|---|---|
| `@terminal start` | terminal in the channel, `ROWS` high (default 25) |
| `@terminal start 40` | the same, 40 rows high (5 to 100) |
| `@terminal start thread` | everything in a thread, with a new message per command |

The channel terminal is one message that is edited in place. Output fills it from the top, then
scrolls. Rows that scroll off are gone from Slack but stay in the recording.
If a screen is too big for a Slack message, the oldest rows are hidden and the height stays the same.

| Reply in the thread of your start message | Effect |
|---|---|
| `kubectl get pods` | typed, then Enter |
| `!!looks healthy` | a comment, never sent to the terminal |
| `!help` | show the cheatsheet |
| `!q` or `!exit` | end the session |
| `!c` `!d` `!z` | Ctrl-C, Ctrl-D, Ctrl-Z |
| `!esc` `!tab` `!enter` `!space` `!up` `!down` `!left` `!right` `!pgup` `!pgdn` | that key |
| `!n text` | typed without Enter, e.g. `!n q` to quit `less` |

Wrap a command in backticks to send it exactly as written. Otherwise curly quotes become straight.

## Security

- The shell has every permission of the `slacktty` user, including any cloud role the
  bastion gives its processes. Grant that user only what Slack users should have.
- Anyone in the channel can read the output. Only the person who started a session can type.
- Access is as strong as the Slack accounts listed in `ALLOWED_USERS`.
- Never type passwords or tokens: Slack and the recording keep them.
- Sessions are recorded in `/var/lib/slacktty` (`asciinema play FILE`). The shell runs as the
  same user, so it can alter these files. Ship them elsewhere if you need a trusted audit log.
- A bot restart ends every session.
