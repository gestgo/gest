// Command gest creates gest projects and generates code in them.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const usage = `gest creates gest projects and generates code in them.

Usage:
  gest new <module-path> [--dir DIR] [--local DIR] [--skip-tidy]
  gest generate <kind> <name> [--path URL]     (short: gest g)

Kinds:
  resource      module, controller, service, DTOs and tests for a CRUD API
  module        an empty module
  controller, service, guard, interceptor, pipe, filter
                one file in the module called <name>

"generate" works in the current project. New modules are added to
internal/app/module.go.

Options:
  --dir DIR     where to create the project (default: last part of the path)
  --local DIR   use the gest modules in this clone of the gest repository
                instead of the published ones
  --skip-tidy   do not run "go mod tidy"
  --path URL    URL of the resource (default: plural of the name)

Examples:
  gest new github.com/me/shop
  gest g resource order
`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "gest:", err)
		}
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || slices.Contains([]string{"help", "-h", "--help"}, args[0]) {
		_, err := fmt.Fprint(out, usage)
		return err
	}
	switch args[0] {
	case "new", "n":
		p := project{out: out}
		f := flags()
		f.StringVar(&p.dir, "dir", "", "")
		f.StringVar(&p.local, "local", "", "")
		f.BoolVar(&p.skipTidy, "skip-tidy", false, "")
		names, err := parse(f, args[1:], 1)
		if err != nil {
			return fmt.Errorf("%w\nusage: gest new <module-path> [--dir DIR] [--local DIR] [--skip-tidy]", err)
		}
		p.module = names[0]
		return p.create()
	case "generate", "g":
		g := generator{out: out, root: "."}
		f := flags()
		f.StringVar(&g.path, "path", "", "")
		names, err := parse(f, args[1:], 2)
		if err != nil {
			return fmt.Errorf("%w\nusage: gest generate <kind> <name> [--path URL]", err)
		}
		return g.generate(names[0], names[1])
	}
	return fmt.Errorf("unknown command %q; run \"gest help\"", args[0])
}

func flags() *flag.FlagSet {
	f := flag.NewFlagSet("gest", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

// parse accepts flags before, between and after n names.
func parse(f *flag.FlagSet, args []string, n int) (names []string, err error) {
	for {
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		if f.NArg() == 0 {
			break
		}
		names, args = append(names, f.Arg(0)), f.Args()[1:]
	}
	if len(names) != n {
		return nil, fmt.Errorf("expected %d argument(s), got %d: %s", n, len(names), strings.Join(names, " "))
	}
	return names, nil
}
