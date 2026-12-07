package nativeport

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// A Claude Code session is more than its transcript: subagent transcripts,
// large tool results, its environment, uploads and plans lie in files of their
// own (FilesOf). They travel as one more payload file, SidecarsName, a tar of
// regular files under names that do not depend on the host:
//
//	session/…      projects/<slug>/<id>/…
//	session-env/…  session-env/<id>/…
//	uploads/…      uploads/<id>/…
//	plans/<name>   plans/<name>
//
// The archive comes from another host: every entry is checked before any file
// is written.

// SidecarsName is the payload file the sidecars travel in.
const SidecarsName = "sidecars.tar"

// maxSidecars bounds the files in one archive.
const maxSidecars = 20000

var errSidecars = errors.New("the native bundle's extra files are not ones this harness keeps for a session")

// AddSidecars adds the files s owns beside its transcript to p. A session with
// none gets an empty archive, so a payload without one is known to be partial.
// A harness that keeps a session in one file or in rows needs none.
func AddSidecars(p Payload, s Source) (Payload, error) {
	if p.Format != "jsonl-claude" {
		return p, nil
	}
	o, err := FilesOf(p.Format, s)
	if err != nil {
		return p, err
	}
	root, err := os.OpenRoot(o.Root)
	if err != nil {
		return p, err
	}
	defer root.Close()
	total := 0
	for _, f := range p.Files {
		total += len(f.Data)
	}
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	n := 0
	add := func(rel, name string) error {
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, MaxPayloadBytes+1))
		if err != nil {
			return err
		}
		n++
		if total += len(data); total > MaxPayloadBytes || n > maxSidecars {
			return errors.New("the session is larger than a teleport takes")
		}
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(data)), Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	for _, it := range o.Items[:len(o.Items)-1] { // the last is the transcript
		rel := filepath.ToSlash(it.Rel)
		if !it.Dir {
			if !strings.HasPrefix(rel, "plans/") {
				return p, errors.New("the session's store holds a file where a directory belongs")
			}
			if err := add(it.Rel, rel); err != nil {
				return p, err
			}
			continue
		}
		// <kind>/<id>, or projects/<slug>/<id> for the session's own directory.
		kind, _, _ := strings.Cut(rel, "/")
		if kind == "projects" {
			kind = "session"
		}
		err := fs.WalkDir(root.FS(), rel, func(f string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !d.Type().IsRegular() {
				return errors.New("the session's store holds a link or special file, which belai does not touch")
			}
			return add(filepath.FromSlash(f), kind+strings.TrimPrefix(f, rel))
		})
		if err != nil {
			return p, err
		}
	}
	if err := w.Close(); err != nil {
		return p, err
	}
	p.Files = append(append([]File(nil), p.Files...), newFile(SidecarsName, out.Bytes()))
	return p, nil
}

// sidecar is one checked file and where it goes.
type sidecar struct {
	path string
	data []byte
}

// readSidecars checks an archive for session id and places its files: slug is
// the session's project directory on this host. Nothing is written.
func readSidecars(data []byte, id, slug string) ([]sidecar, error) {
	if !uuidID.MatchString(id) {
		return nil, errors.New("the native session id has the wrong shape")
	}
	root := filepath.Dir(filepath.Dir(slug)) // <root>/projects/<slug>
	var out []sidecar
	seen := map[string]bool{}
	r := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("the native bundle's extra files are damaged")
		}
		kind, rest, ok := strings.Cut(h.Name, "/")
		if !ok || h.Typeflag != tar.TypeReg || !fs.ValidPath(h.Name) || path.Clean(h.Name) != h.Name ||
			strings.ContainsAny(h.Name, "\\\x00") || !filepath.IsLocal(filepath.FromSlash(rest)) || seen[h.Name] || len(out) >= maxSidecars {
			return nil, errSidecars
		}
		seen[h.Name] = true
		var dir string
		switch kind {
		case "session":
			dir = filepath.Join(slug, id)
		case "session-env":
			dir = filepath.Join(root, "session-env", id)
		case "uploads":
			dir = filepath.Join(root, "uploads", id)
		case "plans":
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") || !strings.Contains(rest, id) {
				return nil, errSidecars
			}
			dir = filepath.Join(root, "plans")
		default:
			return nil, errSidecars
		}
		// Cleaned as an absolute path, a name cannot climb out of dir even if
		// the checks above missed one.
		dst := filepath.Join(dir, filepath.Clean("/"+rest))
		// The archive's own length bounds what is read: a tar is not compressed.
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, errors.New("the native bundle's extra files are damaged")
		}
		out = append(out, sidecar{dst, b})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// writeAll writes files in order, and takes back the ones it made when one
// fails, so an import is whole or absent.
func writeAll(files []sidecar) error {
	var made []string
	for _, f := range files {
		_, had := os.Lstat(f.path)
		if err := writeNew(f.path, f.data); err != nil {
			for _, m := range made {
				_ = os.Remove(m)
			}
			return fmt.Errorf("%s: %w", filepath.Base(f.path), err)
		}
		if had != nil {
			made = append(made, f.path)
		}
	}
	return nil
}
