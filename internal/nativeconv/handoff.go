package nativeconv

import (
	"strings"
)

// A summary handoff starts a fresh session whose first prompt says what the
// old one did. The summary is a model's (rolemanager.SummariseSession) or,
// without one, the first request and the latest messages.

// MaxHandoff bounds the text a handoff puts before the person's own prompt
// (a prompt is cut at 32 KiB).
const MaxHandoff = 20 << 10

// excerptGap stands for the messages between the first and the latest.
const excerptGap = "[… earlier messages left out …]"

// Excerpt is the first request and as many of the latest messages as fit in
// max bytes, each labelled with who said it. Tool results are cut short.
func (c Conversation) Excerpt(max int) string {
	if len(c.turns) == 0 {
		return ""
	}
	say := func(t turn, max int) string {
		who := "User: "
		if t.role == "assistant" {
			who = "Assistant: "
		}
		bs := append([]block(nil), t.blocks...)
		for i := range bs {
			if bs[i].kind == blockResult {
				bs[i].text = clip(bs[i].text, 400)
			}
		}
		return who + clipMiddle(turn{blocks: bs}.render(), max)
	}
	first := say(c.turns[0], max/4)
	left := max - len(first) - len(excerptGap) - 4
	var tail []string
	i := len(c.turns) - 1
	for ; i > 0; i-- {
		s := say(c.turns[i], max/4)
		if len(s)+2 > left {
			break
		}
		left -= len(s) + 2
		tail = append([]string{s}, tail...)
	}
	parts := []string{first}
	if i > 0 {
		parts = append(parts, excerptGap)
	}
	return strings.Join(append(parts, tail...), "\n\n")
}

// clipMiddle keeps the start and the end of s: an agent's last words say where
// it stopped.
func clipMiddle(s string, max int) string {
	const gap = "\n[…]\n"
	if len(s) <= max {
		return s
	}
	half := (max - len(gap)) / 2
	head, tail := s[:half], s[len(s)-half:]
	return strings.ToValidUTF8(head, "") + gap + strings.ToValidUTF8(tail, "")
}

// Handoff is a fresh session's first prompt: what the session in from did,
// then what the person asks now. An empty summary is the excerpt.
func (c Conversation) Handoff(from, summary, prompt string) string {
	what := "This is a summary of it, as background"
	if summary = strings.TrimSpace(summary); summary == "" {
		what = "These are its first request and its latest messages, as background"
		summary = c.Excerpt(MaxHandoff)
	}
	if prompt = strings.TrimSpace(prompt); prompt == "" {
		prompt = "Read this, check the current state of the files it names, say in a few lines where the work stands, and wait for my next message."
	}
	return "This continues work from a session in " + from + ". " + what + ":\n\n" + clipMiddle(summary, MaxHandoff) + "\n\n---\n\n" + prompt
}
