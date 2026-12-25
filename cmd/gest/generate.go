package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type generator struct {
	out  io.Writer
	root string
	path string
}

var singles = []string{"module", "controller", "service", "guard", "interceptor", "pipe", "filter"}

var (
	validName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*([-_][A-Za-z0-9]+)*$`)
	validURL  = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
	moduleRow = regexp.MustCompile(`(?m)^module\s+(\S+)`)
)

func (g *generator) generate(kind, name string) error {
	if kind != "resource" && !slices.Contains(singles, kind) {
		return fmt.Errorf("unknown kind %q; use resource, %s", kind, strings.Join(singles, ", "))
	}
	if !validName.MatchString(name) {
		return fmt.Errorf("%q is not a usable name; use letters, digits and dashes, such as order-item", name)
	}
	words := split(name)
	pkg := strings.Join(words, "")
	if token.IsKeyword(pkg) || slices.Contains([]string{"app", "main", "gest", "context", "strconv", "sync"}, pkg) {
		return fmt.Errorf("%q cannot be used as a package name", pkg)
	}
	gomod, err := os.ReadFile(filepath.Join(g.root, "go.mod"))
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("no go.mod here; run this in the root of a project")
	}
	if err != nil {
		return err
	}
	m := moduleRow.FindSubmatch(gomod)
	if m == nil {
		return errors.New("go.mod has no module line")
	}
	if g.path == "" {
		g.path = "/" + plural(strings.Join(words, "-"))
	}
	if !validURL.MatchString(g.path) {
		return fmt.Errorf("--path: %q must look like /orders", g.path)
	}
	module := strings.Trim(string(m[1]), `"`)
	data := map[string]string{"Module": module, "Package": pkg, "Type": pascal(words), "Path": g.path, "Label": strings.Join(words, " ")}

	dir := "templates/resource"
	if kind != "resource" {
		dir = "templates/single/" + kind
	}
	files, err := render(dir, data)
	if err != nil {
		return err
	}
	// Prepare the change of the application module first, so that a file it
	// cannot be made in does not leave half of the work behind.
	var app []byte
	appFile := filepath.Join(g.root, "internal", "app", "module.go")
	if kind == "resource" || kind == "module" {
		src, err := os.ReadFile(appFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if app, err = register(src, module+"/internal/"+pkg, pkg); err != nil {
				return fmt.Errorf("%s: %w", appFile, err)
			}
		}
	}
	for i := range files {
		files[i].name = filepath.Join("internal", pkg, files[i].name)
		if files[i].content, err = format.Source(files[i].content); err != nil {
			return fmt.Errorf("%s: %w", files[i].name, err)
		}
	}
	if err := write(g.root, files, g.out); err != nil {
		return err
	}
	switch {
	case app != nil:
		if err := os.WriteFile(appFile, app, 0o644); err != nil {
			return err
		}
		_, err = fmt.Fprintln(g.out, "update", appFile)
	case kind == "resource" || kind == "module":
		_, err = fmt.Fprintf(g.out, "\nThere is no %s. Add %s.Module to gest.Imports of your root module.\n", appFile, pkg)
	default:
		_, err = fmt.Fprintf(g.out, "\n%s\n", hint(kind, pkg, data["Type"]))
	}
	return err
}

func hint(kind, pkg, typ string) string {
	switch kind {
	case "controller":
		return fmt.Sprintf("Add New%sController to gest.Controllers of the %s module.", typ, pkg)
	case "service":
		return fmt.Sprintf("Add New%sService to gest.Providers of the %s module.", typ, pkg)
	}
	return fmt.Sprintf("Use it with .%ss(%s.New%s%s()) on a route, or for every route with gest.WithGlobal.",
		strings.ToUpper(kind[:1])+kind[1:], pkg, typ, strings.ToUpper(kind[:1])+kind[1:])
}

// register adds pkg.Module to the first gest.Imports(...) call of src.
func register(src []byte, importPath, pkg string) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	for _, s := range f.Imports {
		if p, _ := strconv.Unquote(s.Path.Value); p == importPath {
			return nil, fmt.Errorf("already imports %s", importPath)
		}
	}
	at := -1
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || at >= 0 {
			return at < 0
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Imports" {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok && x.Name == "gest" {
			at = fset.Position(call.Lparen).Offset + 1
		}
		return true
	})
	if at < 0 {
		return nil, fmt.Errorf("found no gest.Imports(...) to add %s.Module to", pkg)
	}
	var b bytes.Buffer
	insertImport := fset.Position(f.Name.End()).Offset
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT && g.Lparen.IsValid() {
			insertImport = fset.Position(g.Lparen).Offset + 1
			fmt.Fprintf(&b, "%s\n\t%q\n", src[:insertImport], importPath)
			break
		}
	}
	if b.Len() == 0 {
		fmt.Fprintf(&b, "%s\n\nimport %q\n", src[:insertImport], importPath)
	}
	fmt.Fprintf(&b, "%s\n%s.Module,", src[insertImport:at], pkg)
	b.Write(src[at:])
	return format.Source(b.Bytes())
}

// split breaks OrderItem, order-item and order_item into order and item.
func split(name string) (words []string) {
	runes := []rune(name)
	start := 0
	flush := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(string(runes[start:end])))
		}
	}
	for i, r := range runes {
		switch {
		case r == '-' || r == '_':
			flush(i)
			start = i + 1
		case unicode.IsUpper(r) && i > start && (!unicode.IsUpper(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])):
			flush(i)
			start = i
		}
	}
	flush(len(runes))
	return words
}

func pascal(words []string) string {
	var b strings.Builder
	for _, w := range words {
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	return b.String()
}

func plural(s string) string {
	hasSuffix := func(list ...string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return strings.HasSuffix(s, x) })
	}
	switch {
	case hasSuffix("ay", "ey", "oy", "uy"):
		return s + "s"
	case hasSuffix("y"):
		return s[:len(s)-1] + "ies"
	case hasSuffix("ss", "x", "z", "ch", "sh", "us"):
		return s + "es"
	case hasSuffix("s"):
		return s // already plural
	}
	return s + "s"
}
