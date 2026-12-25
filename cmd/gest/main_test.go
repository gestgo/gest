package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The generated project must build, pass its own tests and vet cleanly.
func TestGeneratedProject(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "shop")
	if err := run([]string{"new", "example.com/me/shop", "--dir", dir, "--local", repo}, io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, args := range []string{"resource order-item", "resource Category --path /cats", "module billing", "controller billing", "service billing",
		"guard auth", "interceptor audit", "pipe trim", "filter problem"} {
		if err := run(append([]string{"g"}, strings.Fields(args)...), io.Discard); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, b)
		}
	}
	if b, err := exec.Command("gofmt", "-l", ".").Output(); err != nil || len(b) > 0 {
		t.Errorf("not formatted: %s %v", b, err)
	}
	app, _ := os.ReadFile("internal/app/module.go")
	for _, want := range []string{"orderitem.Module,", "category.Module,", "billing.Module,", `"example.com/me/shop/internal/orderitem"`} {
		if strings.Count(string(app), want) != 1 {
			t.Errorf("module.go misses %s:\n%s", want, app)
		}
	}
	c, _ := os.ReadFile("internal/category/controller.go")
	if !strings.Contains(string(c), "path:\"/cats\"") {
		t.Errorf("--path ignored:\n%s", c)
	}

	// Nothing is overwritten.
	for want, args := range map[string][]string{
		"already imports": {"g", "resource", "order-item"},
		"already exists":  {"g", "guard", "auth"},
		"not empty":       {"new", "x", "--dir", dir},
	} {
		if err := run(args, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v = %v, want %q", args, err, want)
		}
	}
}

func TestMistakes(t *testing.T) {
	t.Chdir(t.TempDir())
	for want, args := range map[string]string{
		"unknown command":     "make",
		"expected 1 argument": "new",
		"not a Go module":     "new ../x",
		"unknown kind":        "g thing x",
		"not a usable name":   "g guard ../../x",
		"package name":        "g guard type",
		"no go.mod":           "g guard x",
		"not a clone":         "new x --local .",
	} {
		if err := run(strings.Fields(args), io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v, want %q", args, err, want)
		}
	}
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Errorf("left behind %v", entries)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string][]string{
		"order-item": {"order", "item"}, "OrderItem": {"order", "item"}, "order_item": {"order", "item"}, "HTTPServer": {"http", "server"}, "user2": {"user2"},
	} {
		if got := split(in); !reflect.DeepEqual(got, want) {
			t.Errorf("split(%s) = %v", in, got)
		}
	}
	for in, want := range map[string]string{"order": "orders", "category": "categories", "day": "days", "box": "boxes", "status": "statuses", "users": "users"} {
		if got := plural(in); got != want {
			t.Errorf("plural(%s) = %s", in, got)
		}
	}
}

func TestRegisterWithoutImportBlock(t *testing.T) {
	src := "package app\n\nimport \"github.com/gestgo/gest/package/core/gest\"\n\nvar M = gest.NewModule(\"m\", gest.Imports())\n"
	got, err := register([]byte(src), "x/internal/a", "a")
	if err != nil || !strings.Contains(string(got), `import "x/internal/a"`) || !strings.Contains(string(got), "a.Module") {
		t.Errorf("%s %v", got, err)
	}
	if _, err := register([]byte("package app\n"), "x/internal/a", "a"); err == nil {
		t.Error("a file without gest.Imports must be reported")
	}
}
