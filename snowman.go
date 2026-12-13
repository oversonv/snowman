package snowman

import (
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/cli"
)

// RunCLI executes the Snowman command-line interface and returns its process exit code.
func RunCLI(argv []string) int { return cli.RunCLI(argv) }

// ExecutionOptions is an alias for the app package execution options.
type ExecutionOptions = app.ExecutionOptions

// DownloadProgressItem is an alias for the app package download progress item.
type DownloadProgressItem = app.DownloadProgressItem
