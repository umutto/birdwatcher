// Package main is the Birdwatcher catalog CLI for inspecting and managing crawls.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/umutto/birdwatcher/services/catalog/internal/cli"
)

// Build-time metadata and default base URL injected via -ldflags.
var (
	version    = "dev"
	defaultURL = "http://localhost:5173"
)

// Standard CLI process exit codes and command defaults.
const (
	exitOK           = 0
	exitError        = 1
	exitUsage        = 2
	defaultListLimit = 20
	maxTokenBytes    = 4 * 1024
)

// usageTemplate formats the top-level CLI help text.
const usageTemplate = `birdwatcher - inspect and manage Birdwatcher catalog crawls

Usage:
  birdwatcher [flags]                   Launch interactive terminal UI
  birdwatcher [flags] ls [subflags]     List crawls as a plain table
  birdwatcher [flags] new <url>         Start a new crawl job
  birdwatcher [flags] rm <id>           Delete a finished crawl job (admin)
  birdwatcher [flags] token set         Save admin token for the catalog URL
  birdwatcher [flags] token clear       Remove saved admin token

Global flags (must appear before the subcommand):
  --url <url>        Birdwatcher base URL (env: BIRDWATCHER_URL, default: %s)
  --version          Print CLI version and exit
  -h, --help         Show this help message

Environment:
  ADMIN_API_KEY      Admin token (overrides saved credentials.json)
  NO_COLOR           Disable terminal colors
`

// appConfig holds the resolved base URL and I/O streams for a CLI invocation.
type appConfig struct {
	baseURL string
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run parses global flags, dispatches the subcommand, and returns a process exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("birdwatcher", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { printUsage(stderr) }

	urlFlag := fs.String("url", "", "Birdwatcher base URL (overrides BIRDWATCHER_URL)")
	showVersion := fs.Bool("version", false, "print CLI version and exit")

	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "birdwatcher %s\n", version)
		return exitOK
	}

	rest := fs.Args()
	if len(rest) > 0 && rest[0] == "help" {
		printUsage(stdout)
		return exitOK
	}

	baseURL, err := cli.NormalizeURL(cmp.Or(
		strings.TrimSpace(*urlFlag),
		strings.TrimSpace(os.Getenv("BIRDWATCHER_URL")),
		strings.TrimSpace(defaultURL),
	))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: invalid url: %v\n", err)
		return exitUsage
	}

	cfg := appConfig{
		baseURL: baseURL,
		stdin:   stdin,
		stdout:  stdout,
		stderr:  stderr,
	}

	if len(rest) == 0 {
		return runUI(ctx, cfg)
	}

	switch rest[0] {
	case "ls":
		return runList(ctx, cfg, rest[1:])
	case "new":
		return runNew(ctx, cfg, rest[1:])
	case "rm":
		return runRemove(ctx, cfg, rest[1:])
	case "token":
		return runToken(cfg, rest[1:])
	default:
		_, _ = fmt.Fprintf(stderr, "error: unknown command %q\n\n", rest[0])
		printUsage(stderr)
		return exitUsage
	}
}

// runUI launches the interactive Bubble Tea crawl browser when attached to a terminal.
func runUI(ctx context.Context, cfg appConfig) int {
	if !isTerminal(cfg.stdin) || !isTerminal(cfg.stdout) {
		_, _ = fmt.Fprintln(cfg.stderr, "error: interactive UI requires a terminal (use 'birdwatcher ls', 'new', or 'rm')")
		return exitUsage
	}

	client, err := newAuthClient(cfg.baseURL)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	err = cli.RunUI(ctx, cli.UIOptions{
		Client:     client,
		Input:      cfg.stdin,
		Output:     cfg.stdout,
		Hyperlinks: true,
	})
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	return exitOK
}

// runList fetches a page of crawls and prints them as an aligned table with full UUIDs.
func runList(ctx context.Context, cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher ls", "usage: birdwatcher ls [--limit N] [--offset N]", cfg.stderr)
	limit := fs.Int("limit", defaultListLimit, "maximum number of crawls to list")
	offset := fs.Int("offset", 0, "number of crawls to skip")

	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitUsage
	}
	if *limit <= 0 {
		_, _ = fmt.Fprintln(cfg.stderr, "error: --limit must be greater than 0")
		return exitUsage
	}
	if *offset < 0 {
		_, _ = fmt.Fprintln(cfg.stderr, "error: --offset cannot be negative")
		return exitUsage
	}

	client, err := cli.NewClient(cfg.baseURL, "", version)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	crawls, err := client.ListCrawls(ctx, *limit, *offset)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	if len(crawls) == 0 {
		_, _ = fmt.Fprintln(cfg.stdout, "no crawls found")
		return exitOK
	}

	tw := tabwriter.NewWriter(cfg.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATE\tPAGES\tSPECIES\tURL")
	for _, c := range crawls {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\n", c.ID, c.State, c.PagesCrawledCount, c.UniqueSpeciesCount, c.TargetURL)
	}
	if err := tw.Flush(); err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: write output: %v\n", err)
		return exitError
	}

	return exitOK
}

// runNew starts a new crawl job for the given URL and prints its web dashboard link.
func runNew(ctx context.Context, cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher new", "usage: birdwatcher new <url>", cfg.stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return exitUsage
	}

	client, err := cli.NewClient(cfg.baseURL, "", version)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	crawl, err := client.CreateCrawl(ctx, fs.Arg(0))
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	_, _ = fmt.Fprintln(cfg.stdout, cli.CrawlWebURL(cfg.baseURL, crawl.ID))

	return exitOK
}

// runRemove deletes a terminal crawl job by its full UUID using the configured admin token.
func runRemove(ctx context.Context, cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher rm", "usage: birdwatcher rm <id>", cfg.stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return exitUsage
	}

	client, err := newAuthClient(cfg.baseURL)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}
	if !client.HasAdminKey() {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", cli.ErrMissingAdminToken)
		return exitError
	}

	id := strings.TrimSpace(fs.Arg(0))
	if err := client.DeleteCrawl(ctx, id); err != nil {
		if errors.Is(err, cli.ErrUnauthorized) {
			_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", cli.ErrMissingAdminToken)
			return exitError
		}
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	_, _ = fmt.Fprintf(cfg.stdout, "deleted %s\n", id)

	return exitOK
}

// runToken dispatches token management subcommands (set, clear).
func runToken(cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher token", "usage: birdwatcher token <set|clear>", cfg.stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return exitUsage
	}

	switch rest[0] {
	case "set":
		return runTokenSet(cfg, rest[1:])
	case "clear":
		return runTokenClear(cfg, rest[1:])
	default:
		_, _ = fmt.Fprintf(cfg.stderr, "error: unknown token subcommand %q\n", rest[0])
		fs.Usage()
		return exitUsage
	}
}

// runTokenSet reads an admin token from a masked prompt or stdin and stores it for the current catalog URL.
func runTokenSet(cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher token set", "usage: birdwatcher token set [--stdin]", cfg.stderr)
	fromStdin := fs.Bool("stdin", false, "read admin token from standard input")

	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(cfg.stderr, "error: do not pass tokens as arguments; run 'birdwatcher token set' or use --stdin")
		return exitUsage
	}

	store, err := openCredentialStore()
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	token, err := readToken(cfg, *fromStdin)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	if err := store.Set(cfg.baseURL, token); err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	_, _ = fmt.Fprintf(cfg.stdout, "saved admin token for %s\n", cfg.baseURL)

	return exitOK
}

// readToken reads an admin token from stdin when fromStdin is true, or from a masked terminal prompt otherwise.
func readToken(cfg appConfig, fromStdin bool) (string, error) {
	var raw []byte
	if fromStdin {
		var err error
		raw, err = io.ReadAll(io.LimitReader(cfg.stdin, maxTokenBytes+1))
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		if len(raw) > maxTokenBytes {
			return "", errors.New("token exceeds maximum size")
		}
	} else {
		f, ok := cfg.stdin.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			return "", errors.New("stdin is not a terminal; pass --stdin to read a token from a pipe")
		}

		_, _ = fmt.Fprintf(cfg.stderr, "Admin token for %s: ", cfg.baseURL)
		var err error
		raw, err = term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(cfg.stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
	}

	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("token cannot be empty")
	}

	return token, nil
}

// runTokenClear removes the stored admin token for the current catalog URL.
func runTokenClear(cfg appConfig, args []string) int {
	fs := newFlagSet("birdwatcher token clear", "usage: birdwatcher token clear", cfg.stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitUsage
	}

	store, err := openCredentialStore()
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	removed, err := store.Clear(cfg.baseURL)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.stderr, "error: %v\n", err)
		return exitError
	}

	if removed {
		_, _ = fmt.Fprintf(cfg.stdout, "removed admin token for %s\n", cfg.baseURL)
	} else {
		_, _ = fmt.Fprintf(cfg.stdout, "no saved admin token for %s\n", cfg.baseURL)
	}

	return exitOK
}

// printUsage writes the top-level CLI usage summary to w.
func printUsage(w io.Writer) {
	_, _ = fmt.Fprintf(w, usageTemplate, defaultURL)
}

// newFlagSet creates a subcommand FlagSet that writes usage and parse errors to w.
func newFlagSet(name, usage string, w io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(w, usage)
	}

	return fs
}

// parseFlags parses args into fs and returns an exit code and false if the command should stop.
func parseFlags(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, false
		}

		return exitUsage, false
	}

	return exitOK, true
}

// openCredentialStore resolves the default credentials path and returns its CredentialStore.
func openCredentialStore() (*cli.CredentialStore, error) {
	path, err := cli.DefaultCredentialsPath()
	if err != nil {
		return nil, err
	}

	return cli.NewCredentialStore(path), nil
}

// newAuthClient resolves the admin token from ADMIN_API_KEY or credentials.json and builds a catalog API client.
func newAuthClient(baseURL string) (*cli.Client, error) {
	token := strings.TrimSpace(os.Getenv("ADMIN_API_KEY"))
	if token == "" {
		store, err := openCredentialStore()
		if err != nil {
			return nil, err
		}

		token, err = store.Resolve(baseURL, "")
		if err != nil {
			return nil, err
		}
	}

	return cli.NewClient(baseURL, token, version)
}

// isTerminal reports whether v is an *os.File attached to an interactive terminal.
func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
