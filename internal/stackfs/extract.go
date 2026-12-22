package stackfs

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Extract unpacks a tar made by Archive into dir, which should be empty.
//
// The archive comes from a backup and is not trusted: every write goes through
// os.Root, and only folders and regular files are accepted. An entry that is
// anything else, or whose path would leave dir, stops the extraction. Modes keep
// their permission bits only, so nothing comes back setuid. Owners and times
// are kept; owners only when running as root.
func Extract(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	asRoot := os.Geteuid() == 0
	type folder struct {
		name string
		h    *tar.Header
	}
	// Folder modes and times are set last: a read-only folder would refuse
	// its own files, and writing a file changes its folder's time.
	var folders []folder
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		name, err := entryName(h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if name == "." {
				continue
			}
			if err := root.MkdirAll(name, 0o700); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			folders = append(folders, folder{name, h})
		case tar.TypeReg:
			if d := path.Dir(name); d != "." {
				if err := root.MkdirAll(d, 0o700); err != nil {
					return fmt.Errorf("%s: %w", d, err)
				}
			}
			if err := extractFile(root, name, h, tr, asRoot); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		default:
			return refuse("%s: only files and folders are restored, not type %q", name, h.Typeflag)
		}
	}
	for _, f := range slices.Backward(folders) {
		if asRoot {
			if err := root.Lchown(f.name, f.h.Uid, f.h.Gid); err != nil {
				return fmt.Errorf("%s: %w", f.name, err)
			}
		}
		if err := root.Chmod(f.name, f.h.FileInfo().Mode().Perm()); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		if err := root.Chtimes(f.name, f.h.ModTime, f.h.ModTime); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return nil
}

// entryName checks an archive path and returns it without a trailing slash.
func entryName(raw string) (string, error) {
	name := strings.TrimSuffix(raw, "/")
	switch {
	case name == "" || name == ".":
		return ".", nil
	case len(name) > 4096 || strings.ContainsAny(name, "\\\x00"):
		return "", refuse("archive entry %q has a name that is not allowed", raw)
	case path.Clean(name) != name || !filepath.IsLocal(name):
		return "", refuse("archive entry %q is outside the stack's folder", raw)
	}
	return name, nil
}

func extractFile(root *os.Root, name string, h *tar.Header, r io.Reader, asRoot bool) error {
	// O_EXCL: an archive cannot write the same file twice, or through
	// anything already there.
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return refuse("it is in the archive twice")
		}
		return err
	}
	_, err = io.Copy(f, r)
	// On the open file. Chown first: it can clear mode bits.
	if err == nil && asRoot {
		err = f.Chown(h.Uid, h.Gid)
	}
	if err == nil {
		err = f.Chmod(h.FileInfo().Mode().Perm())
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Chtimes(name, h.ModTime, h.ModTime)
	}
	return err
}
