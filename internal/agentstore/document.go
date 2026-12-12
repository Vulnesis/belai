package agentstore

import (
	"context"
	"os"
	"regexp"
	"strings"
)

// docAdapter reads the one-document dialects: a Gemini CLI chat file (JSON
// rewritten each turn) and an aider chat history (append-only Markdown). The
// parsing is GeminiRecords and AiderRecords, which harnesstail follows too.
type docAdapter struct{ format Format }

// docRecords reads a document's records.
func docRecords(f Format, path string) (string, []Record, error) {
	fi, err := os.Stat(path) // nosec GOSEC-G304 -- a harness session file discovered in that harness's own data dir
	if err != nil {
		return "", nil, err
	}
	if fi.Size() > maxDocBytes {
		return "", nil, errDocTooLarge
	}
	data, err := os.ReadFile(path) // nosec GOSEC-G304 -- a harness session file discovered in that harness's own data dir
	if err != nil {
		return "", nil, err
	}
	switch f {
	case FormatJSONGemini:
		recs, err := GeminiRecords(data)
		if err != nil {
			return "", nil, err
		}
		id := ""
		if len(recs) > 0 {
			id = recs[0].SessionID
		}
		return id, recs, nil
	case FormatMarkdownAider:
		return aiderSessionID, AiderRecords(string(data)), nil
	}
	return "", nil, errUnknownFormat
}

// aiderSessionID names an aider history: one file per project, which aider
// restores whole, so it has no session id of its own.
const aiderSessionID = "chat-history"

func (d docAdapter) Sources(path string) ([]Source, error) {
	fi, err := os.Stat(path) // nosec GOSEC-G304 -- a harness session file discovered in that harness's own data dir
	if err != nil {
		return nil, err
	}
	agent := "gemini"
	if d.format == FormatMarkdownAider {
		agent = "aider"
	}
	src := Source{Agent: agent, Format: d.format, Path: path, ModTime: fi.ModTime()}
	if id, _, err := docRecords(d.format, path); err == nil {
		src.SessionID = id
	}
	return []Source{src}, nil
}

// docTurns maps records onto turns: the person's prompts and the answers.
func docTurns(recs []Record) []Turn {
	var out []Turn
	for _, r := range recs {
		if (r.Role == "user" || r.Role == "assistant") && strings.TrimSpace(r.Text) != "" {
			out = append(out, Turn{Index: len(out), Role: r.Role, Text: r.Text, Model: r.Model, At: r.At})
		}
	}
	return out
}

func (d docAdapter) Turns(src Source, from, to int) ([]Turn, error) {
	_, recs, err := docRecords(d.format, src.Path)
	if err != nil {
		return nil, err
	}
	turns := docTurns(recs)
	if from > 0 {
		turns = turns[min(from, len(turns)):]
	}
	if to > 0 && to < len(turns) {
		turns = turns[:to]
	}
	return turns, nil
}

func (d docAdapter) Scan(ctx context.Context, src Source, re *regexp.Regexp, caps Caps) ([]Hit, error) {
	turns, err := d.Turns(src, 0, 0)
	if err != nil {
		return nil, err
	}
	hits, _, err := scanTurns(ctx, src, re, caps, func(fn func(Turn) bool) error {
		for _, t := range turns {
			if !fn(t) {
				return errStopScan
			}
		}
		return nil
	})
	return hits, err
}
