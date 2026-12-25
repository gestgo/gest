// Package tools holds the file tools.
package tools

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/gestgo/gest/package/core/gest"
	gestmcp "github.com/gestgo/gest/package/extension/mcp"
)

// FileSystem offers tools limited to one directory. os.Root refuses paths that
// lead out of it, including through symbolic links.
type FileSystem struct {
	gest.Controller
	root *os.Root
}

// NewFileSystem opens the directory.
func NewFileSystem(dir string) (*FileSystem, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &FileSystem{root: root}, nil
}

// PathDTO selects a file or directory.
type PathDTO struct {
	Path string `json:"path" validate:"required" jsonschema:"Path relative to the served directory"`
}

// WriteDTO is a file to write.
type WriteDTO struct {
	PathDTO
	Content string `json:"content" jsonschema:"Content to write"`
}

// DeleteDTO selects what to delete.
type DeleteDTO struct {
	PathDTO
	Recursive bool `json:"recursive,omitempty" jsonschema:"Also delete the contents of a directory"`
}

// MoveDTO renames a file.
type MoveDTO struct {
	Source      string `json:"source" validate:"required"`
	Destination string `json:"destination" validate:"required"`
}

// Info describes a file.
type Info struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // file, dir, symlink or other
	Size        int64  `json:"size"`
	Permissions string `json:"permissions"`
	ModTime     string `json:"mod_time"`
}

func describe(i fs.FileInfo) Info {
	kind := "other"
	switch {
	case i.IsDir():
		kind = "dir"
	case i.Mode().IsRegular():
		kind = "file"
	case i.Mode()&fs.ModeSymlink != 0:
		kind = "symlink"
	}
	return Info{i.Name(), kind, i.Size(), i.Mode().String(), i.ModTime().Format(time.RFC3339)}
}

// check turns file errors, which the agent can act on, into client errors.
func check(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return gest.NotFound("%v", err)
	default:
		return gest.BadInput("%v", err)
	}
}

// ReadFile returns the contents of a file.
func (f *FileSystem) ReadFile() gest.Route {
	return gestmcp.Tool("read_file", "Read file contents", func(_ context.Context, in PathDTO) (string, error) {
		b, err := f.root.ReadFile(in.Path)
		return string(b), check(err)
	}, mcp.WithReadOnlyHintAnnotation(true))
}

// WriteFile creates or replaces a file.
func (f *FileSystem) WriteFile() gest.Route {
	return gestmcp.Tool("write_file", "Write content to a file (create or overwrite)", func(_ context.Context, in WriteDTO) (string, error) {
		if err := f.root.MkdirAll(filepath.Dir(in.Path), 0o755); err != nil {
			return "", check(err)
		}
		return "written " + in.Path, check(f.root.WriteFile(in.Path, []byte(in.Content), 0o644))
	})
}

// ListDirectory lists a directory.
func (f *FileSystem) ListDirectory() gest.Route {
	return gestmcp.Tool("list_directory", "List files and directories at the given path", func(_ context.Context, in PathDTO) ([]Info, error) {
		dir, err := f.root.Open(in.Path)
		if err != nil {
			return nil, check(err)
		}
		defer func() { _ = dir.Close() }()
		entries, err := dir.Readdir(-1)
		out := make([]Info, len(entries))
		for i, e := range entries {
			out[i] = describe(e)
		}
		return out, check(err)
	}, mcp.WithReadOnlyHintAnnotation(true))
}

// CreateDirectory creates a directory and its parents.
func (f *FileSystem) CreateDirectory() gest.Route {
	return gestmcp.Tool("create_directory", "Create a directory, including its parents", func(_ context.Context, in PathDTO) (string, error) {
		return "created " + in.Path, check(f.root.MkdirAll(in.Path, 0o755))
	})
}

// Delete deletes a file or directory.
func (f *FileSystem) Delete() gest.Route {
	return gestmcp.Tool("delete", "Delete a file or directory", func(_ context.Context, in DeleteDTO) (string, error) {
		if filepath.Clean(in.Path) == "." {
			return "", gest.Forbidden("the served directory itself cannot be deleted")
		}
		remove := f.root.Remove
		if in.Recursive {
			remove = f.root.RemoveAll
		}
		return "deleted " + in.Path, check(remove(in.Path))
	}, mcp.WithDestructiveHintAnnotation(true))
}

// Move renames a file or directory.
func (f *FileSystem) Move() gest.Route {
	return gestmcp.Tool("move", "Move or rename a file or directory", func(_ context.Context, in MoveDTO) (string, error) {
		if err := f.root.MkdirAll(filepath.Dir(in.Destination), 0o755); err != nil {
			return "", check(err)
		}
		return "moved to " + in.Destination, check(f.root.Rename(in.Source, in.Destination))
	})
}

// FileInfo describes a file.
func (f *FileSystem) FileInfo() gest.Route {
	return gestmcp.Tool("file_info", "Get metadata of a file or directory", func(_ context.Context, in PathDTO) (Info, error) {
		i, err := f.root.Stat(in.Path)
		if err != nil {
			return Info{}, check(err)
		}
		return describe(i), nil
	}, mcp.WithReadOnlyHintAnnotation(true))
}
