package cli

import (
	"io"
	"os"

	"github.com/spf13/cobra"
)

type BuildInfo struct {
	Version   string
	Commit    string
	BuildDate string
}

type Options struct {
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	BuildInfo   BuildInfo
	ServeRunner ServeRunner
}

// Run executes one command. When args is nil, Cobra reads os.Args[1:].
// An empty slice runs the default server. Run normalizes opts once so the
// root command and subcommands share the same streams and runner.
func Run(args []string, opts Options) error {
	resolved := normalizeOptions(opts)
	root := newRootCmd(resolved)
	root.SetArgs(args)
	return root.Execute()
}

// normalizeOptions fills in nil fields of opts with their production defaults:
// Stdin → os.Stdin, Stdout → os.Stdout, Stderr → os.Stderr, ServeRunner → defaultServeRunner.
func normalizeOptions(opts Options) Options {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.ServeRunner == nil {
		opts.ServeRunner = defaultServeRunner
	}
	return opts
}

// newRootCmd binds the root and subcommands to the supplied options.
// Run supplies non-nil streams and a runner through normalizeOptions.
// Invoking the root without a subcommand uses the same runner as serve.
func newRootCmd(opts Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "onr-lsp",
		Short:         "ONR LSP server CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServeWithOptions(opts)
		},
	}
	cmd.SetIn(opts.Stdin)
	cmd.SetOut(opts.Stdout)
	cmd.SetErr(opts.Stderr)
	cmd.AddCommand(
		newServeCmd(opts),
		newFormatCmd(opts),
		newVersionCmd(opts),
	)
	return cmd
}
