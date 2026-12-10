package stackfs

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
)

// Archive writes the folder to w as a tar, keeping owners and modes.
//
// Paths in skip are containers' live data, which cannot be copied safely: the
// folder itself is kept (its owner matters on restore), its contents are not.
// The files komposer manages are always included. Links and special files are
// left out.
func Archive(dir string, skip []string, w io.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tw := tar.NewWriter(w)
	skipped := func(p string) bool {
		if isReserved(p) {
			return false
		}
		for _, s := range skip {
			if s == "." || p == s || strings.HasPrefix(p, s+"/") {
				return true
			}
		}
		return false
	}
	var walk func(d string) error
	walk = func(d string) error {
		f, err := openDir(root, d)
		if err != nil {
			return err
		}
		names, err := f.Readdirnames(-1)
		f.Close()
		if err != nil {
			return err
		}
		sort.Strings(names)
		for _, n := range names {
			p := path.Join(d, n)
			if strings.HasPrefix(n, tmpPrefix) || (d == "." && strings.HasPrefix(n, ".tmp-")) {
				continue
			}
			fi, err := root.Lstat(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			switch {
			case fi.IsDir():
				if err := header(tw, p+"/", fi); err != nil {
					return err
				}
				if skipped(p) {
					continue
				}
				err = walk(p)
			case fi.Mode().IsRegular() && !skipped(p):
				err = archiveFile(tw, root, p)
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return err
	}
	return tw.Close()
}

func header(tw *tar.Writer, name string, fi fs.FileInfo) error {
	h, err := tar.FileInfoHeader(fi, "")
	if err != nil {
		return err
	}
	h.Name, h.Uname, h.Gname = name, "", ""
	return tw.WriteHeader(h)
}

func archiveFile(tw *tar.Writer, root *os.Root, p string) error {
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// On the open file: it may have been swapped since Lstat.
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	if err := header(tw, p, fi); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, fi.Size())
	return err
}
