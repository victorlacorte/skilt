// Command skilt installs agent skills pinned to exact upstream commits.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/install"
)

const usage = `Usage:
  skilt status [--catalog DIR]
  skilt sync [NAME...] [--catalog DIR] [--dry-run] [--force]

status  compares installed skills with the lockfile, without the network
sync    makes ~/.agents/skills match the catalog and lockfile; it asks before
        updating or removing an installed skill

  --catalog DIR  catalog directory (default $SKILT_CATALOG or ~/.config/skilt)
  --dry-run      show what would change
  --force        do not ask, even when local edits would be lost
`

var errUsage = errors.New("invalid usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	info, err := os.Stdin.Stat()
	interactive := err == nil && info.Mode()&os.ModeCharDevice != 0
	err = run(ctx, os.Args[1:], os.Stdin, interactive, os.Stdout)
	switch {
	case errors.Is(err, errUsage):
		fmt.Fprintf(os.Stderr, "skilt: %v\n\n%s", err, usage)
		os.Exit(2)
	case err != nil:
		fmt.Fprintf(os.Stderr, "skilt: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, interactive bool, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: missing command", errUsage)
	}
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("catalog", os.Getenv("SKILT_CATALOG"), "")
	var dryRun, force bool
	switch command {
	case "status":
	case "sync":
		flags.BoolVar(&dryRun, "dry-run", false, "")
		flags.BoolVar(&force, "force", false, "")
	case "help", "-h", "-help", "--help":
		fmt.Fprint(out, usage)
		return nil
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, command)
	}

	// The flag package stops at the first name; keep going so flags can follow it.
	var names []string
	for rest := args[1:]; ; {
		if err := flags.Parse(rest); errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, usage)
			return nil
		} else if err != nil {
			return fmt.Errorf("%w: %v", errUsage, err)
		}
		if flags.NArg() == 0 {
			break
		}
		names = append(names, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if command == "status" && len(names) > 0 {
		return fmt.Errorf("%w: status takes no names", errUsage)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if *dir == "" {
		*dir = filepath.Join(home, ".config", "skilt")
	}
	c, err := catalog.Load(*dir)
	if err != nil {
		return err
	}
	d, err := install.Open(home)
	if err != nil {
		return err
	}

	if command == "status" {
		return status(c, d, out)
	}
	o := install.Options{Names: names, DryRun: dryRun, Out: out, Now: time.Now}
	if !force {
		o.Confirm = prompt(ctx, in, interactive, out)
	}
	return install.Sync(ctx, c, d, o)
}

func status(c *catalog.Catalog, d *install.Destination, out io.Writer) error {
	list, err := install.List(c, d)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, s := range list {
		commit := "-"
		if s.Commit != "" {
			commit = s.Commit[:12]
		}
		line := fmt.Sprintf("%s\t%s\t%s", s.Name, s.Condition, commit)
		if s.Note != "" {
			line += "\t" + s.Note
		}
		fmt.Fprintln(w, line)
	}
	return w.Flush()
}

func prompt(ctx context.Context, in io.Reader, interactive bool, out io.Writer) install.Confirm {
	reader := bufio.NewReader(in)
	return func(question string) (bool, error) {
		if !interactive {
			return false, fmt.Errorf("%s needs confirmation; run in a terminal or pass --force", strings.TrimSuffix(question, "?"))
		}
		fmt.Fprintf(out, "%s [y/N] ", question)
		type answer struct {
			line string
			err  error
		}
		// Read in the background so Ctrl-C works while waiting.
		ch := make(chan answer, 1)
		go func() {
			line, err := reader.ReadString('\n')
			ch <- answer{line, err}
		}()
		select {
		case <-ctx.Done():
			fmt.Fprintln(out)
			return false, ctx.Err()
		case a := <-ch:
			if a.err != nil {
				return false, fmt.Errorf("no answer: %w", a.err)
			}
			reply := strings.ToLower(strings.TrimSpace(a.line))
			return reply == "y" || reply == "yes", nil
		}
	}
}
