// Package stackfs reads and writes the files in a stack's folder.
//
// komposer runs as root and containers can write to folders bind-mounted from
// here, so nothing found on disk is trusted: a container may plant a symlink
// to /etc, or a FIFO that blocks whoever opens it. Every access goes through
// os.Root, which refuses to leave the folder, and only regular files are read.
package stackfs

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxFileBytes bounds a file's content.
	MaxFileBytes = 1 << 20
	maxEntries   = 1000
	maxDepth     = 16
	maxPath      = 512
	tmpPrefix    = ".komposer-tmp-"
)

// ErrRefused matches problems the caller can fix; its message is for people.
var ErrRefused = errors.New("refused")

type refusal string

func (r refusal) Error() string        { return string(r) }
func (r refusal) Is(target error) bool { return target == ErrRefused }

func refuse(format string, a ...any) error { return refusal(fmt.Sprintf(format, a...)) }

// Reserved names have their own editors, or are generated.
var reserved = []string{"compose.yaml", ".env", ".komposer.override.yaml"}

func isReserved(top string) bool {
	for _, r := range reserved {
		// Fold case: on a case-insensitive disk these are the same file.
		if strings.EqualFold(top, r) {
			return true
		}
	}
	return strings.HasPrefix(top, ".tmp-")
}

// Clean checks a path from a request and returns it without a leading "./".
func Clean(p string) (string, error) {
	p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
	switch {
	case p == "" || p == ".":
		return "", refuse("a path is required")
	case len(p) > maxPath || strings.Count(p, "/") >= maxDepth:
		return "", refuse("the path is too long")
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) || strings.Contains(p, `\`):
		return "", refuse("the path has characters that are not allowed")
	case path.Clean(p) != p || !filepath.IsLocal(p):
		return "", refuse("%q must be a relative path inside the stack's folder", p)
	}
	if top, _, _ := strings.Cut(p, "/"); isReserved(top) {
		return "", refuse("%s is managed by komposer; use its own tab", top)
	}
	return p, nil
}

// Entry is one file or folder.
type Entry struct {
	Path     string
	Kind     string // file, folder, link or other
	Size     int64
	Mode     string
	Owner    string // uid:gid
	Modified time.Time
}

func entry(p string, fi fs.FileInfo) Entry {
	kind := "other"
	switch m := fi.Mode(); {
	case m.IsRegular():
		kind = "file"
	case m.IsDir():
		kind = "folder"
	case m&fs.ModeSymlink != 0:
		kind = "link"
	}
	e := Entry{Path: p, Kind: kind, Size: fi.Size(), Mode: fmt.Sprintf("%04o", fi.Mode().Perm()), Modified: fi.ModTime()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		e.Owner = fmt.Sprintf("%d:%d", st.Uid, st.Gid)
	}
	return e
}

// List returns what is in dir. It goes breadth-first, so one huge data folder
// cannot hide its siblings when the list is cut short.
func List(dir string) (entries []Entry, truncated bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	entries = []Entry{}
	queue := []string{"."}
	for len(queue) > 0 && !truncated {
		d := queue[0]
		queue = queue[1:]
		f, err := openDir(root, d)
		if err != nil {
			if d == "." {
				return nil, false, err
			}
			continue // removed meanwhile, or unreadable
		}
		// Bounded read: the folder may hold millions of files.
		names, _ := f.Readdirnames(maxEntries + 10)
		f.Close()
		sort.Strings(names)
		for _, n := range names {
			p := path.Join(d, n)
			if (d == "." && isReserved(n)) || strings.HasPrefix(n, tmpPrefix) {
				continue
			}
			if len(entries) >= maxEntries {
				truncated = true
				break
			}
			fi, err := root.Lstat(p)
			if err != nil {
				continue
			}
			entries = append(entries, entry(p, fi))
			if fi.IsDir() {
				if strings.Count(p, "/") < maxDepth {
					queue = append(queue, p)
				} else {
					truncated = true
				}
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		// Compare by segment, so a folder's contents follow it directly.
		return strings.ReplaceAll(entries[i].Path, "/", "\x00") < strings.ReplaceAll(entries[j].Path, "/", "\x00")
	})
	return entries, truncated, nil
}

func openDir(root *os.Root, p string) (*os.File, error) {
	// O_DIRECTORY|O_NONBLOCK: never hang on a FIFO swapped in for the folder.
	return root.OpenFile(p, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
}

// readRegular reads a regular file of at most max bytes without ever blocking.
func readRegular(root *os.Root, p string, max int64) ([]byte, fs.FileInfo, error) {
	fi, err := root.Lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, refuse("%s is not a regular file", p)
	}
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	// Again on the open file: it may have been swapped since Lstat.
	if fi, err = f.Stat(); err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, refuse("%s is not a regular file", p)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > max {
		return nil, nil, refuse("%s is too large (over %d KiB)", p, max>>10)
	}
	return b, fi, nil
}

// Read returns a text file's content.
func Read(dir, p string) (string, Entry, error) {
	p, err := Clean(p)
	if err != nil {
		return "", Entry{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", Entry{}, err
	}
	defer root.Close()
	b, fi, err := readRegular(root, p, MaxFileBytes)
	if err != nil {
		return "", Entry{}, explain(p, err)
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return "", Entry{}, refuse("%s is not a text file", p)
	}
	return string(b), entry(p, fi), nil
}

// Options for Write and Mkdir. Zero values keep what an existing file has.
type Options struct {
	Mode   string // 0644 (default for new files), 0600 or 0755; files only
	Owner  string // uid:gid
	Create bool   // refuse if the path exists
}

var modes = map[string]fs.FileMode{"0644": 0o644, "0600": 0o600, "0755": 0o755}

func parseOwner(s string) (uid, gid int, err error) {
	u, g, ok := strings.Cut(s, ":")
	a, err1 := strconv.ParseUint(u, 10, 31)
	b, err2 := strconv.ParseUint(g, 10, 31)
	if !ok || err1 != nil || err2 != nil {
		return 0, 0, refuse("owner must be numeric uid:gid, such as 100:1000")
	}
	return int(a), int(b), nil
}

// Write creates or replaces a text file, and any missing parent folders.
func Write(dir, p, content string, o Options) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	if len(content) > MaxFileBytes {
		return refuse("%s is too large (over %d KiB)", p, MaxFileBytes>>10)
	}
	mode := fs.FileMode(0o644)
	uid, gid := -1, -1 // -1 leaves the owner alone
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	switch fi, err := root.Lstat(p); {
	case err == nil && fi.IsDir():
		return refuse("%s is a folder. If docker created it for a missing file mount, run Down, delete it, then create the file", p)
	case err == nil && !fi.Mode().IsRegular():
		return refuse("%s is not a regular file", p)
	case err == nil && o.Create:
		return refuse("%s already exists", p)
	case err == nil:
		mode = fi.Mode().Perm()
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return explain(p, err)
	}
	if o.Mode != "" {
		m, ok := modes[o.Mode]
		if !ok {
			return refuse("mode must be 0644, 0600 or 0755")
		}
		mode = m
	}
	if o.Owner != "" {
		if uid, gid, err = parseOwner(o.Owner); err != nil {
			return err
		}
	}
	if d := path.Dir(p); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return explain(d, err)
		}
	}

	// Write beside the target and rename, so readers never see half a file.
	tmp := path.Join(path.Dir(p), tmpPrefix+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return explain(p, err)
	}
	defer root.Remove(tmp)
	_, err = f.WriteString(content)
	// On the open file, not the path, which a container could swap. Chown
	// first: it can clear mode bits.
	if err == nil {
		err = chown(f, uid, gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, p)
	}
	return explain(p, err)
}

// chown skips a no-op, so komposer also works without root.
func chown(f *os.File, uid, gid int) error {
	if uid < 0 {
		return nil
	}
	if fi, err := f.Stat(); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid && int(st.Gid) == gid {
			return nil
		}
	}
	return f.Chown(uid, gid)
}

// Mkdir creates a folder and its parents, and sets the folder's owner.
func Mkdir(dir, p string, o Options) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if o.Owner != "" {
		if uid, gid, err = parseOwner(o.Owner); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Lstat(p); err == nil {
		if !fi.IsDir() || o.Create {
			return refuse("%s already exists", p)
		}
	}
	if err := root.MkdirAll(p, 0o755); err != nil {
		return explain(p, err)
	}
	if uid < 0 {
		return nil
	}
	f, err := openDir(root, p)
	if err != nil {
		return explain(p, err)
	}
	defer f.Close()
	return explain(p, chown(f, uid, gid))
}

// Remove deletes one file, link or empty folder.
func Remove(dir, p string) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return explain(p, root.Remove(p))
}

// explain turns expected filesystem errors into messages for people.
func explain(p string, err error) error {
	switch {
	case err == nil || errors.Is(err, ErrRefused) || errors.Is(err, fs.ErrNotExist):
		return err
	case errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST):
		return refuse("%s is not empty; delete what is in it first", p)
	case errors.Is(err, syscall.EBUSY):
		return refuse("%s is in use by a container; run Down first", p)
	case errors.Is(err, syscall.ENOTDIR):
		return refuse("part of %s is a file, not a folder", p)
	case errors.Is(err, fs.ErrPermission):
		return refuse("no permission for %s (komposer must run as root to set owners): %v", p, err)
	case strings.Contains(err.Error(), "escapes"): // os.Root's unexported error
		return refuse("%s leads outside the stack's folder", p)
	}
	return err
}

// Limits for Snapshot.
const (
	maxSnapshotFiles = 256
	maxSnapshotBytes = 4 << 20
)

// Snapshot calls add with every regular file at or below p, in order. It
// reports false if p is missing or too big to be configuration.
func Snapshot(dir, p string, add func(name string, data []byte)) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	type file struct {
		name string
		data []byte
	}
	var files []file
	total, visited := 0, 0
	var walk func(p string, depth int) bool
	walk = func(p string, depth int) bool {
		if visited++; visited > maxSnapshotFiles || depth > maxDepth {
			return false
		}
		fi, err := root.Lstat(p)
		if err != nil {
			return false
		}
		switch {
		case fi.IsDir():
			f, err := openDir(root, p)
			if err != nil {
				return false
			}
			names, _ := f.Readdirnames(maxSnapshotFiles + 1)
			f.Close()
			sort.Strings(names)
			for _, n := range names {
				if strings.HasPrefix(n, tmpPrefix) {
					continue
				}
				if !walk(path.Join(p, n), depth+1) {
					return false
				}
			}
		case fi.Mode().IsRegular():
			b, _, err := readRegular(root, p, int64(maxSnapshotBytes-total))
			if err != nil {
				return false
			}
			total += len(b)
			files = append(files, file{p, b})
		}
		return true
	}
	if !walk(p, 0) {
		return false
	}
	for _, f := range files {
		add(f.name, f.data)
	}
	return true
}
