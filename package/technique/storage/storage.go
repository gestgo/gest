// Package storage saves files on disk or in S3.
package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
)

// Storage saves named files. Names use forward slashes. Open returns an error
// matching fs.ErrNotExist when the file is missing; deleting a missing file is
// not an error.
type Storage interface {
	Save(ctx context.Context, name string, r io.Reader) error
	Open(ctx context.Context, name string) (io.ReadCloser, error)
	Delete(ctx context.Context, name string) error
}

// Local stores files in a directory. Names cannot lead out of it, not even
// through symbolic links.
type Local struct{ root *os.Root }

// NewLocal creates the directory if needed.
func NewLocal(dir string) (*Local, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Local{root}, nil
}

// Close releases the directory.
func (l *Local) Close() error { return l.root.Close() }

// Save implements Storage. The file appears only once it is complete.
func (l *Local) Save(ctx context.Context, name string, r io.Reader) (err error) {
	if !fs.ValidPath(name) || name == "." {
		return &fs.PathError{Op: "save", Path: name, Err: fs.ErrInvalid}
	}
	if err := l.root.MkdirAll(path.Dir(name), 0o750); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), "."+path.Base(name)+"."+rand.Text())
	f, err := l.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, reader{ctx, r})
	if err = errors.Join(err, f.Close()); err == nil {
		err = l.root.Rename(tmp, name)
	}
	if err != nil {
		err = errors.Join(err, l.root.Remove(tmp))
	}
	return err
}

type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// Open implements Storage.
func (l *Local) Open(_ context.Context, name string) (io.ReadCloser, error) {
	f, err := l.root.Open(name)
	if err != nil {
		return nil, err // not f, which would be a non-nil interface
	}
	return f, nil
}

// Delete implements Storage.
func (l *Local) Delete(_ context.Context, name string) error {
	if err := l.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
