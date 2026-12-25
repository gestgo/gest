// Command mcp-filesystem gives an AI agent access to the files below the
// current directory, over stdin and stdout.
package main

import (
	"mcp-filesystem/src/module"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/mcp"
)

func main() {
	gest.New(module.App(".", mcp.Config{Name: "filesystem", Version: "1.0.0"})).MustRun()
}
