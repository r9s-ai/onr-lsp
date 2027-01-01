package cli

import internalcli "github.com/r9s-ai/onr-lsp/internal/cli"

type BuildInfo = internalcli.BuildInfo
type Options = internalcli.Options

// Run executes onr-lsp with arguments excluding the executable name.
// When args is nil, Cobra reads os.Args[1:]. Nil streams and a nil runner select the
// process streams and the built-in language server.
func Run(args []string, opts Options) error {
	return internalcli.Run(args, opts)
}
