package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/slack-go/slack"
)

var keys = map[string]string{
	"!c": "\x03", "!d": "\x04", "!z": "\x1a", "!esc": "\x1b", "!tab": "\t", "!enter": "\r", "!space": " ",
	"!up": "\x1b[A", "!down": "\x1b[B", "!right": "\x1b[C", "!left": "\x1b[D",
	"!pgup": "\x1b[5~", "!pgdn": "\x1b[6~",
}

var (
	slackLink   = regexp.MustCompile(`<([^<>|]+)(?:\|([^<>]*))?>`)
	unescaper   = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	smartQuotes = strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'", "\u00a0", " ")
)

// fromSlack turns message text back into what the user typed. Text in
// backticks is literal: it is never read as a !key.
func fromSlack(text string) (cmd string, literal bool) {
	text = slackLink.ReplaceAllStringFunc(text, func(m string) string {
		p := slackLink.FindStringSubmatch(m)
		if p[2] != "" {
			return p[2]
		}
		return p[1]
	})
	text = strings.TrimSpace(unescaper.Replace(text))
	for _, fence := range []string{"```", "`"} {
		if len(text) > 2*len(fence) && strings.HasPrefix(text, fence) && strings.HasSuffix(text, fence) {
			inner := text[len(fence) : len(text)-len(fence)]
			if !strings.Contains(inner, fence) {
				return strings.Trim(inner, "\n"), true
			}
		}
	}
	return smartQuotes.Replace(text), false
}

// fit drops the oldest rows until the screen is at most limit characters long.
// With keepHeight, blank rows take their place.
func fit(rows []string, limit int, keepHeight bool) string {
	size, from := 0, len(rows)
	for from > 0 {
		size += utf8.RuneCountInString(rows[from-1]) + 1
		if size > limit {
			break
		}
		from--
	}
	out := strings.Join(rows[from:], "\n")
	if from > 0 {
		out = fmt.Sprintf("[%d rows above do not fit in a Slack message]\n%s", from, out)
		if keepHeight {
			out = strings.Repeat("\n", from-1) + out
		}
	}
	return out
}

// codeBlock shows text exactly: Slack does no formatting or linking inside it.
func codeBlock(text string) slack.MsgOption {
	return slack.MsgOptionBlocks(slack.NewRichTextBlock("", &slack.RichTextPreformatted{
		Type:     slack.RTEPreformatted,
		Elements: []slack.RichTextSectionElement{slack.NewRichTextSectionTextElement(text, nil)},
	}))
}
