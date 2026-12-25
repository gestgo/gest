package main

import (
	"os"
	"path/filepath"
	"testing"

	"mcp-filesystem/src/module"
	"mcp-filesystem/src/tools"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/mcp"
)

func TestTools(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	app := gesttest.New(t, module.App(root, mcp.Config{Name: "t", Version: "1"}))
	call := func(name string, in any) (string, gest.Code) {
		out, err := gesttest.Call[string](app, "FileSystem."+name, in)
		if err != nil {
			return "", gest.AsError(err).Code
		}
		return out, ""
	}
	p := func(s string) tools.PathDTO { return tools.PathDTO{Path: s} }

	if _, code := call("WriteFile", tools.WriteDTO{PathDTO: p("a/b.txt"), Content: "hi"}); code != "" {
		t.Error(code)
	}
	if _, code := call("Move", tools.MoveDTO{Source: "a/b.txt", Destination: "c/d.txt"}); code != "" {
		t.Error(code)
	}
	if out, code := call("ReadFile", p("c/d.txt")); out != "hi" {
		t.Error(out, code)
	}
	if list, err := gesttest.Call[[]tools.Info](app, "FileSystem.ListDirectory", p("c")); err != nil || len(list) != 1 || list[0].Type != "file" {
		t.Error(list, err)
	}
	for _, path := range []string{"../secret", "link/secret", filepath.Join(base, "secret")} {
		if out, code := call("ReadFile", p(path)); code != gest.CodeBadInput {
			t.Errorf("%s = %q %s", path, out, code)
		}
	}
	if _, code := call("ReadFile", p("nope")); code != gest.CodeNotFound {
		t.Error(code)
	}
	if _, code := call("Delete", tools.DeleteDTO{PathDTO: p("."), Recursive: true}); code != gest.CodeForbidden {
		t.Error(code)
	}
	if _, code := call("Delete", tools.DeleteDTO{PathDTO: p("c"), Recursive: true}); code != "" {
		t.Error(code)
	}
}
