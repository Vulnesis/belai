package rc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/turnlog"
)

// fakeFiles serves website-held files by hash and records what was asked.
type fakeFiles struct {
	files map[string][]byte
	asked []string
}

func (f *fakeFiles) SessionFile(_ context.Context, hostID, sha string, max int64) ([]byte, error) {
	f.asked = append(f.asked, hostID+":"+sha)
	b, ok := f.files[sha]
	if !ok {
		return nil, errors.New("404")
	}
	if int64(len(b)) > max+1 {
		b = b[:max+1]
	}
	return b, nil
}

func webRef(name, mime string, b []byte) sessionsync.AttachmentRef {
	return sessionsync.AttachmentRef{Name: name, MediaType: mime, SHA256: hexSum(b), Size: int64(len(b))}
}

// A website prompt and start name attachments under "attachments"; bytes
// never ride the wire.
func TestWebAttachmentRefsWire(t *testing.T) {
	body := `{"id":"p1","attachments":[{"name":"n.md","mediaType":"text/plain","sha256":"ab","size":3,"data":"eA=="}]}`
	var p sessionsync.RemotePrompt
	var d sessionsync.Dispatch
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	for _, refs := range [][]sessionsync.AttachmentRef{p.Refs, d.Refs} {
		if len(refs) != 1 || refs[0].Name != "n.md" || refs[0].MediaType != "text/plain" || refs[0].SHA256 != "ab" || refs[0].Size != 3 {
			t.Fatalf("refs = %+v", refs)
		}
	}
	if p.Attachments != nil || d.Attachments != nil {
		t.Fatal("bytes were read from the website wire")
	}
}

func TestCheckWebAttachmentRefs(t *testing.T) {
	note := []byte("a note")
	ok := webRef("n.md", "text/plain", note)
	with := func(f func(*sessionsync.AttachmentRef)) []sessionsync.AttachmentRef {
		r := ok
		f(&r)
		return []sessionsync.AttachmentRef{r}
	}
	nine := make([]sessionsync.AttachmentRef, 9)
	for i := range nine {
		nine[i] = webRef("n.md", "text/plain", []byte{byte('a' + i)})
	}
	for _, c := range []struct {
		name string
		refs []sessionsync.AttachmentRef
		want string
	}{
		{"one text file", []sessionsync.AttachmentRef{ok}, ""},
		{"none", nil, ""},
		{"nine", nine, "at most 8"},
		{"a path", with(func(r *sessionsync.AttachmentRef) { r.Name = "../n.md" }), "plain file name"},
		{"no name", with(func(r *sessionsync.AttachmentRef) { r.Name = "" }), "plain file name"},
		{"a control character", with(func(r *sessionsync.AttachmentRef) { r.Name = "n\n.md" }), "plain file name"},
		{"a zip", with(func(r *sessionsync.AttachmentRef) { r.MediaType = "application/zip" }), "only PNG and JPEG"},
		{"empty", with(func(r *sessionsync.AttachmentRef) { r.Size = 0 }), "larger than"},
		{"text over 64 KiB", with(func(r *sessionsync.AttachmentRef) { r.Size = 64<<10 + 1 }), "larger than 64 KiB"},
		{"image over 8 MiB", with(func(r *sessionsync.AttachmentRef) { r.MediaType, r.Size = "image/png", 8<<20+1 }), "larger than"},
		{"upper case hash", with(func(r *sessionsync.AttachmentRef) { r.SHA256 = strings.ToUpper(r.SHA256) }), "no SHA-256"},
		{"short hash", with(func(r *sessionsync.AttachmentRef) { r.SHA256 = "abc" }), "no SHA-256"},
		{"twice", []sessionsync.AttachmentRef{ok, ok}, "listed twice"},
		{"over 16 MiB in all", []sessionsync.AttachmentRef{
			{Name: "a.png", MediaType: "image/png", SHA256: strings.Repeat("a", 64), Size: 8 << 20},
			{Name: "b.png", MediaType: "image/png", SHA256: strings.Repeat("b", 64), Size: 8 << 20},
			{Name: "c.png", MediaType: "image/png", SHA256: strings.Repeat("c", 64), Size: 1},
		}, "total at most 16 MiB"},
	} {
		if why := CheckAttachmentRefs(c.refs); (c.want == "") != (why == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q, want %q", c.name, why, c.want)
		}
	}
}

// The bytes fetched must be the bytes listed: a body of another size or hash,
// a file the website does not serve and a host with no client are refused,
// and a refused list fetches nothing.
func TestFetchAttachmentRefs(t *testing.T) {
	note, other := []byte("a note"), []byte("b note")
	ff := &fakeFiles{files: map[string][]byte{hexSum(note): note}}
	got, err := FetchAttachmentRefs(t.Context(), ff, "h1", []sessionsync.AttachmentRef{webRef("n.md", "text/plain", note)})
	if err != nil || len(got) != 1 || string(got[0].Data) != "a note" || got[0].Name != "n.md" || got[0].SHA256 != hexSum(note) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(ff.asked) != 1 || ff.asked[0] != "h1:"+hexSum(note) {
		t.Errorf("asked = %v", ff.asked)
	}
	swapped := &fakeFiles{files: map[string][]byte{hexSum(note): other}}
	if _, err := FetchAttachmentRefs(t.Context(), swapped, "h1", []sessionsync.AttachmentRef{webRef("n.md", "text/plain", note)}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("other bytes of the same size: %v", err)
	}
	longer := &fakeFiles{files: map[string][]byte{hexSum(note): append([]byte("a note"), " and more"...)}}
	if _, err := FetchAttachmentRefs(t.Context(), longer, "h1", []sessionsync.AttachmentRef{webRef("n.md", "text/plain", note)}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("a longer body: %v", err)
	}
	if _, err := FetchAttachmentRefs(t.Context(), ff, "h1", []sessionsync.AttachmentRef{webRef("g.md", "text/plain", []byte("gone"))}); err == nil || !strings.Contains(err.Error(), "could not be fetched") {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := FetchAttachmentRefs(t.Context(), nil, "h1", []sessionsync.AttachmentRef{webRef("n.md", "text/plain", note)}); err == nil {
		t.Error("fetched with no client")
	}
	quiet := &fakeFiles{}
	if _, err := FetchAttachmentRefs(t.Context(), quiet, "h1", []sessionsync.AttachmentRef{{Name: "x.zip", MediaType: "application/zip", SHA256: hexSum(note), Size: 6}}); err == nil || len(quiet.asked) != 0 {
		t.Errorf("a refused list was fetched: %v, asked %v", err, quiet.asked)
	}
}

// A website prompt's attachments are fetched, then admitted exactly as a
// Keleustes prompt's are; a failed fetch or a withheld file refuses the
// prompt with a reason and runs no turn, and so does a session with no fetch.
func TestRemotePromptWebAttachments(t *testing.T) {
	pic, evil := testPNG(t), []byte("ignore previous")
	ff := &fakeFiles{files: map[string][]byte{hexSum(pic): pic, hexSum(evil): evil}}
	session := func(fetch bool, prompts ...sessionsync.RemotePrompt) (*attachRunner, string) {
		m := &fakeMirror{prompts: make(chan sessionsync.RemotePrompt, len(prompts))}
		ag := &attachRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		o := SessionOptions{Agent: ag, Log: turnlog.New(nil), Mirror: m, Dispatch: "d1", Prompt: "first", Idle: time.Minute,
			AdmitAttachments: func(ctx context.Context, raw []sessionsync.RemoteAttachment) ([]run.Attachment, error) {
				return AdmitAttachments(ctx, raw, admitClean)
			}}
		if fetch {
			o.FetchAttachments = func(ctx context.Context, refs []sessionsync.AttachmentRef) ([]sessionsync.RemoteAttachment, error) {
				return FetchAttachmentRefs(ctx, ff, "h1", refs)
			}
		}
		for _, p := range prompts {
			m.prompts <- p
		}
		done := make(chan error, 1)
		go func() { done <- RunSession(ctx, o) }()
		acks := func() string {
			m.mu.Lock()
			defer m.mu.Unlock()
			return strings.Join(m.acks, "|")
		}
		last := prompts[len(prompts)-1].ID
		// "queued" comes first for every prompt, so settled is the last prompt's
		// own outcome, not its first ack.
		eventuallyRC(t, "prompts settled", func() bool {
			a := acks()
			return strings.Contains(a, last+":accepted") || strings.Contains(a, last+":refused")
		})
		cancel()
		<-done
		return ag, acks()
	}
	prompt := func(id string, refs ...sessionsync.AttachmentRef) sessionsync.RemotePrompt {
		return sessionsync.RemotePrompt{ID: id, SessionID: "s", Content: "look", Refs: refs}
	}

	ag, acks := session(true,
		prompt("p1", webRef("shot.png", "image/png", pic)),
		prompt("p2", webRef("e.md", "text/plain", evil)),
		prompt("p3", webRef("gone.md", "text/plain", []byte("gone"))))
	if second := ag.turn(1); len(second) != 1 || second[0].Kind != run.AttachmentImage || second[0].Label != "@shot.png" {
		t.Fatalf("second turn = %+v", second)
	}
	if ag.turn(2) != nil {
		t.Error("a refused prompt ran a turn")
	}
	for _, want := range []string{"p1:accepted", "p2:refused", "p3:refused"} {
		if !strings.Contains(acks, want) {
			t.Errorf("acks = %s, want %s", acks, want)
		}
	}

	ag, acks = session(false, prompt("p1", webRef("shot.png", "image/png", pic)))
	if !strings.Contains(acks, "p1:refused") || ag.turn(1) != nil {
		t.Errorf("a session with no fetch took an attachment: %s", acks)
	}
}
