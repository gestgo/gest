// Package module assembles the application.
package module

import (
	"mcp-filesystem/src/tools"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/mcp"
)

// App returns the root module, which serves the files below root.
func App(root string, cfg mcp.Config) *gest.Module {
	return gest.NewModule("app",
		gest.Imports(mcp.Module(cfg)),
		gest.Controllers(func() (*tools.FileSystem, error) { return tools.NewFileSystem(root) }),
	)
}
