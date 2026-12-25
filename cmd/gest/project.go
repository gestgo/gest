package main

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

//go:embed all:templates
var templates embed.FS

type project struct {
	out      io.Writer
	module   string
	dir      string
	local    string
	skipTidy bool
}

var modulePath = regexp.MustCompile(`^[A-Za-z0-9][\w.~-]*(/[A-Za-z0-9][\w.~-]*)*$`)

// used lists the gest modules of a new project.
var used = []string{"core/gest", "extension/echo", "extension/openapi"}

func (p *project) create() error {
	if !modulePath.MatchString(p.module) {
		return fmt.Errorf("%q is not a Go module path; use something like github.com/me/shop", p.module)
	}
	if p.dir == "" {
		p.dir = path.Base(p.module)
	}
	if entries, err := os.ReadDir(p.dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s already exists and is not empty", p.dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data := map[string]any{"Module": p.module, "Name": path.Base(p.module), "Used": used, "Local": ""}
	if p.local != "" {
		local, err := filepath.Abs(p.local)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(local, "package/core/gest/go.mod")); err != nil {
			return fmt.Errorf("--local: %s is not a clone of the gest repository", p.local)
		}
		data["Local"] = filepath.ToSlash(local)
	}
	files, err := render("templates/project", data)
	if err != nil {
		return err
	}
	if err := write(p.dir, files, p.out); err != nil {
		return err
	}
	if !p.skipTidy {
		cmd := exec.Command("go", "mod", "tidy")
		cmd.Dir = p.dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("the project was created, but \"go mod tidy\" failed: %w\n%s", err, b)
		}
	}
	_, err = fmt.Fprintf(p.out, "\nNext:\n  cd %s\n  go run .\n  open http://localhost:8080/docs\n", p.dir)
	return err
}

type file struct {
	name    string
	content []byte
}

// render executes every template below dir. File names are templates too.
func render(dir string, data any) (files []file, err error) {
	err = fs.WalkDir(templates, dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := templates.ReadFile(name)
		if err != nil {
			return err
		}
		var parts [2]strings.Builder
		for i, text := range []string{strings.TrimSuffix(strings.TrimPrefix(name, dir+"/"), ".tmpl"), string(b)} {
			t, err := template.New(name).Option("missingkey=error").Parse(text)
			if err != nil {
				return err
			}
			if err := t.Execute(&parts[i], data); err != nil {
				return err
			}
		}
		files = append(files, file{parts[0].String(), []byte(parts[1].String())})
		return nil
	})
	return files, err
}

// write creates the files, or none of them when one already exists.
func write(root string, files []file, out io.Writer) error {
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(root, f.name)); err == nil {
			return fmt.Errorf("%s already exists", filepath.Join(root, f.name))
		}
	}
	for _, f := range files {
		name := filepath.Join(root, f.name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(name, f.content, 0o644); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, "create", name); err != nil {
			return err
		}
	}
	return nil
}
