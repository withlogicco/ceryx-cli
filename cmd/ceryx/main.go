// Command ceryx runs and manages a Ceryx gateway: its server, config, database,
// routes and certificates.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var version = "dev"

// Exit codes are part of the CLI contract; agents branch on them.
const (
	exitError       = 1 // unexpected error
	exitUsage       = 2 // bad flags or arguments
	exitNotFound    = 3 // not found or not running
	exitConflict    = 4 // wrong state
	exitUnavailable = 5 // can't connect to the API or open the database
	exitInvalid     = 6 // input rejected
)

type usageError struct{ error }

// exitErr carries the exit code for an error that has no other type to map from.
type exitErr struct {
	code int
	err  error
}

func (e exitErr) Error() string { return e.err.Error() }
func (e exitErr) Unwrap() error { return e.err }

// quietErr sets the exit code without printing an error, for commands whose output
// already explains it.
type quietErr struct{ error }

func (e quietErr) Unwrap() error { return e.error }

// cli holds what every command shares: streams and global options.
type cli struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	output         string
	apiURL         string

	templatesDir, configRoot, nginx string
	db, pidFile                     string
}

// stdinIsTerminal reports whether the user can answer a confirmation prompt.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	c := &cli{stdin: os.Stdin, stdout: stdout, stderr: stderr}
	root := newRoot(c)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.Execute()
	if err == nil {
		return 0
	}
	code := exitCode(err)
	if validOutput(c.output) != nil {
		c.output = outputText
	}
	if !errors.As(err, new(quietErr)) {
		c.printError(err, code)
	}
	return code
}

// exitCode maps an error to the exit code table in the root command's help.
func exitCode(err error) int {
	var ee exitErr
	var ue usageError
	var ae *apiError
	var urlErr *url.Error
	var ne net.Error
	switch {
	case errors.As(err, &ee):
		return ee.code
	case errors.As(err, &ue):
		return exitUsage
	case errors.As(err, &ae):
		switch ae.Status {
		case 404:
			return exitNotFound
		case 409:
			return exitConflict
		case 400, 422:
			return exitInvalid
		}
	case errors.As(err, &urlErr), errors.As(err, &ne):
		return exitUnavailable
	}
	return exitError
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func newRoot(c *cli) *cobra.Command {
	c.output = env("CERYX_OUTPUT")
	root := &cobra.Command{
		Use:   "ceryx",
		Short: "Run and manage Ceryx: server, config, database, routes and certificates",
		Long: `Run and manage a Ceryx gateway: its server, config, database, routes and certificates.

Data goes to stdout; errors and progress messages go to stderr. Use -o json for
machine-readable output; errors are then {"error":"...","code":N} on stderr.

Exit codes:
  0  success
  1  unexpected error
  2  usage error (bad flags or arguments, missing --yes without a terminal, unknown setting)
  3  not found or not running (API 404, missing database or backup file, server not running)
  4  wrong state (API 409, server already running, database newer than this CLI, redis backend for db)
  5  can't connect to the API or open the database
  6  input rejected (API 400 or 422, nginx -t failure, failed integrity check)`,
		Example: `  ceryx routes set app.example.com app:8000 --enforce-https
  ceryx routes patch app.example.com --mode redirect --target https://example.com
  ceryx certs set example.com --cert cert.pem --key key.pem
  CERYX_API_URL=ceryx:8080 ceryx routes list -o json`,
		Version:       version,
		Args:          cobra.ArbitraryArgs, // let group report unknown commands as usage errors
		RunE:          group,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			return validOutput(c.output)
		},
	}
	root.PersistentFlags().StringVarP(&c.output, "output", "o", c.output, "output format: text or json (env CERYX_OUTPUT)")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(serverCmd(c), configCmd(c), dbCmd(c), routesCmd(c), certificatesCmd(c))
	return root
}

// apiFlag adds --api-url to an API command group.
func (c *cli) apiFlag(cmd *cobra.Command) {
	c.apiURL = env("CERYX_API_URL")
	cmd.PersistentFlags().StringVar(&c.apiURL, "api-url", c.apiURL, "Ceryx API URL (env CERYX_API_URL)")
}

func (c *cli) api(method, path string, body any) ([]byte, error) {
	return newClient(c.apiURL).do(method, path, body)
}

// group runs command groups. Without it cobra prints help and exits 0 on unknown
// subcommands, hiding typos from agents.
func group(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())}
	}
	return cmd.Help()
}

func nargs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

// show calls the API and prints the response; cols lay out lists in text mode.
func (c *cli) show(method, path string, body any, cols []column) error {
	data, err := c.api(method, path, body)
	if err != nil {
		return err
	}
	return c.printAPI(data, cols)
}

func listCmd(c *cli, path string, cols []column) *cobra.Command {
	return &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "List all", Args: nargs(0),
		RunE: func(*cobra.Command, []string) error { return c.show("GET", path, nil, cols) },
	}
}

func getCmd(c *cli, kind, arg string) *cobra.Command {
	return &cobra.Command{
		Use: "get <" + arg + ">", Short: "Show one", Args: nargs(1),
		RunE: func(_ *cobra.Command, a []string) error { return c.show("GET", resource(kind, a[0]), nil, nil) },
	}
}

func deleteCmd(c *cli, kind, arg string) *cobra.Command {
	return &cobra.Command{
		Use: "delete <" + arg + ">", Aliases: []string{"rm"}, Short: "Delete (succeeds if missing)", Args: nargs(1),
		RunE: func(_ *cobra.Command, a []string) error {
			data, err := c.api("DELETE", resource(kind, a[0]), nil)
			if err != nil {
				return err
			}
			if c.jsonOutput() {
				return c.printAPI(data, nil)
			}
			_, err = fmt.Fprintln(c.stdout, "deleted", a[0])
			return err
		},
	}
}
