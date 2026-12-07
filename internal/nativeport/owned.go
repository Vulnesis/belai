package nativeport

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Owned is everything on disk that belongs to one native session and to no
// other, found from the store path the host's own scan listed. Deleting a
// session and teleporting it whole both start here, so what one removes is
// what the other carries.
type Owned struct {
	// Root is the harness's directory every item lies under.
	Root string
	// Items are in removal order: the transcript is last, so a removal that
	// fails part way leaves a session that is still listed and can be retried.
	Items []OwnedItem
	// Notes say what stays behind.
	Notes []string
}

// OwnedItem is one file, or one directory taken whole.
type OwnedItem struct {
	// Rel is the path under Root.
	Rel string
	Dir bool
	// Files and Size count the regular files in it.
	Files int
	Size  int64
	// SHA256 is the file's sum, or for a directory the sum over each file's
	// relative path and sum.
	SHA256 string
}

// ErrOwnedChanged is a session whose files are not the ones planned.
var ErrOwnedChanged = errors.New("the session's files changed since they were listed")

// uuidID is the id shape Claude Code and pi name a session's files with. Only
// a full UUID is matched inside another file's name (a plan file), so a short
// id can never claim a neighbour's file.
var uuidID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// FilesOf lists the files s owns in a store that keeps one file per session.
// Nothing is followed out of the store: a symlink anywhere in it is refused.
func FilesOf(format string, s Source) (Owned, error) {
	if !uuidID.MatchString(s.NativeID) {
		return Owned{}, errors.New("the native session id has the wrong shape")
	}
	if !filepath.IsAbs(s.Path) {
		return Owned{}, errors.New("the session's store is not an absolute path")
	}
	path := filepath.Clean(s.Path)
	switch format {
	case "jsonl-claude":
		return claudeOwned(path, s.NativeID)
	case "jsonl-pi":
		if m := piName.FindStringSubmatch(filepath.Base(path)); m == nil || m[1] != s.NativeID {
			return Owned{}, errors.New("the pi session file is not named after its session")
		}
		dir := filepath.Dir(path)
		o := Owned{Root: filepath.Dir(dir)}
		return o.collect([]string{filepath.Join(filepath.Base(dir), filepath.Base(path))})
	}
	return Owned{}, errors.New("this harness does not keep its sessions as files of their own")
}

func claudeOwned(path, id string) (Owned, error) {
	slug := filepath.Dir(path)
	projects := filepath.Dir(slug)
	if filepath.Base(path) != id+".jsonl" || filepath.Base(projects) != "projects" {
		return Owned{}, errors.New("the Claude Code transcript is not named after its session")
	}
	o := Owned{Root: filepath.Dir(projects),
		Notes: []string{"prompts typed in this session stay in Claude Code's shared history.jsonl"}}
	inSlug := filepath.Join("projects", filepath.Base(slug))
	rels := []string{filepath.Join(inSlug, id), filepath.Join("session-env", id), filepath.Join("uploads", id)}
	plans, err := os.ReadDir(filepath.Join(o.Root, "plans"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Owned{}, err
	}
	for _, p := range plans {
		if strings.HasSuffix(p.Name(), ".md") && strings.Contains(p.Name(), id) {
			rels = append(rels, filepath.Join("plans", p.Name()))
		}
	}
	return o.collect(append(rels, filepath.Join(inSlug, id+".jsonl")))
}

// collect sums each of rels that exists. The last one, the transcript, must.
func (o Owned) collect(rels []string) (Owned, error) {
	root, err := os.OpenRoot(o.Root)
	if err != nil {
		return Owned{}, err
	}
	defer root.Close()
	for i, rel := range rels {
		it, err := sumItem(root, rel)
		if errors.Is(err, fs.ErrNotExist) && i < len(rels)-1 {
			continue
		}
		if err != nil {
			return Owned{}, err
		}
		o.Items = append(o.Items, it)
	}
	return o, nil
}

// OwnedUnder are those of rels that exist under root, for a store belai keeps
// itself.
func OwnedUnder(root string, rels ...string) (Owned, error) {
	o := Owned{Root: root}
	r, err := os.OpenRoot(root)
	if err != nil {
		return Owned{}, err
	}
	defer r.Close()
	for _, rel := range rels {
		it, err := sumItem(r, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Owned{}, err
		}
		o.Items = append(o.Items, it)
	}
	return o, nil
}

// noLinks refuses rel when it, or a directory on the way to it, is a symlink.
func noLinks(root *os.Root, rel string) (fs.FileInfo, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	var fi fs.FileInfo
	for i := range parts {
		var err error
		if fi, err = root.Lstat(filepath.Join(parts[:i+1]...)); err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, errors.New("the session's store holds a symbolic link, which belai does not follow")
		}
	}
	return fi, nil
}

func sumFile(root *os.Root, rel string) (string, int64, error) {
	f, err := root.Open(rel)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func sumItem(root *os.Root, rel string) (OwnedItem, error) {
	fi, err := noLinks(root, rel)
	if err != nil {
		return OwnedItem{}, err
	}
	it := OwnedItem{Rel: rel, Dir: fi.IsDir()}
	if !it.Dir {
		if !fi.Mode().IsRegular() {
			return OwnedItem{}, errors.New("the session's store holds something that is not a regular file")
		}
		it.Files = 1
		it.SHA256, it.Size, err = sumFile(root, rel)
		return it, err
	}
	var lines []string
	err = fs.WalkDir(root.FS(), filepath.ToSlash(rel), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return errors.New("the session's store holds a link or special file, which belai does not touch")
		}
		sum, n, err := sumFile(root, filepath.FromSlash(p))
		if err != nil {
			return err
		}
		it.Files++
		it.Size += n
		lines = append(lines, fmt.Sprintf("%q %s\n", p, sum))
		return nil
	})
	if err != nil {
		return OwnedItem{}, err
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	it.SHA256 = hex.EncodeToString(sum[:])
	return it, nil
}

// Remove deletes the items for good. Every one is summed again first, and
// nothing is removed unless all are as they were listed. It returns the bytes
// freed, also when it fails part way.
func (o Owned) Remove() (int64, error) {
	root, err := os.OpenRoot(o.Root)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	for _, it := range o.Items {
		now, err := sumItem(root, it.Rel)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && now != it) {
			return 0, ErrOwnedChanged
		}
		if err != nil {
			return 0, err
		}
	}
	var freed int64
	for _, it := range o.Items {
		rm := root.Remove
		if it.Dir {
			rm = root.RemoveAll
		}
		if err := rm(it.Rel); err != nil {
			return freed, err
		}
		freed += it.Size
	}
	return freed, nil
}
