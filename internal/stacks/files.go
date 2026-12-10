package stacks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/DragonSecurity/komposer/internal/stackfs"
)

// fileErr maps stackfs errors onto this package's.
func fileErr(path string, err error) error {
	switch {
	case errors.Is(err, stackfs.ErrRefused):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%q: %w", path, ErrNotFound)
	}
	return err
}

// Files lists a stack's files and folders, other than the ones komposer
// manages. truncated reports that there are more than it lists.
func (s *Service) Files(ctx context.Context, name string) (entries []stackfs.Entry, truncated bool, err error) {
	if _, err := s.row(ctx, name); err != nil {
		return nil, false, err
	}
	entries, truncated, err = stackfs.List(s.dir(name))
	return entries, truncated, fileErr(name, err)
}

// ReadFile returns a text file from a stack's folder.
func (s *Service) ReadFile(ctx context.Context, name, path string) (string, stackfs.Entry, error) {
	if _, err := s.row(ctx, name); err != nil {
		return "", stackfs.Entry{}, err
	}
	c, e, err := stackfs.Read(s.dir(name), path)
	return c, e, fileErr(path, err)
}

// WriteFile creates or replaces a text file in a stack's folder.
func (s *Service) WriteFile(ctx context.Context, name, path, content string, o stackfs.Options) error {
	if _, err := s.row(ctx, name); err != nil {
		return err
	}
	return fileErr(path, stackfs.Write(s.dir(name), path, content, o))
}

// CreateFolder creates a folder in a stack's folder.
func (s *Service) CreateFolder(ctx context.Context, name, path string, o stackfs.Options) error {
	if _, err := s.row(ctx, name); err != nil {
		return err
	}
	return fileErr(path, stackfs.Mkdir(s.dir(name), path, o))
}

// DeleteFile deletes a file or empty folder from a stack's folder.
func (s *Service) DeleteFile(ctx context.Context, name, path string) error {
	if _, err := s.row(ctx, name); err != nil {
		return err
	}
	return fileErr(path, stackfs.Remove(s.dir(name), path))
}
