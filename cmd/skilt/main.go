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
  skilt diff NAME [--catalog DIR]
  skilt patch NAME [--catalog DIR]
  skilt patch NAME --save DIR [--title TITLE] [--catalog DIR]

status  compares installed skills with the lockfile, without the network
sync    makes ~/.agents/skills match the catalog and lockfile; it asks before
        updating or removing an installed skill
diff    shows local edits to an installed skill
patch   creates a copy of a skill to edit, or saves the edits as a patch

  --catalog DIR  catalog directory (default $SKILT_CATALOG or ~/.config/skilt)
  --dry-run      show what would change
  --force        do not ask, even when local edits would be lost
  --save DIR     save the edits made in DIR, a copy created by skilt patch
  --title TITLE  name of the new patch, such as shorter-intro (default edits)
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
	var save, title string
	switch command {
	case "status", "diff":
	case "patch":
		flags.StringVar(&save, "save", "", "")
		flags.StringVar(&title, "title", "", "")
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
	if (command == "diff" || command == "patch") && len(names) != 1 {
		return fmt.Errorf("%w: %s takes one name", errUsage, command)
	}
	if title != "" && save == "" {
		return fmt.Errorf("%w: --title needs --save", errUsage)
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
	if command == "patch" {
		return patch(ctx, c, names[0], save, title, out)
	}
	d, err := install.Open(home)
	if err != nil {
		return err
	}

	if command == "status" {
		return status(c, d, out)
	}
	if command == "diff" {
		text, err := install.LocalDiff(ctx, c, d, names[0])
		fmt.Fprint(out, text)
		return err
	}
	o := install.Options{Names: names, DryRun: dryRun, Out: out, Now: time.Now}
	if !force {
		o.Confirm = prompt(ctx, in, interactive, out)
	}
	return install.Sync(ctx, c, d, o)
}

func patch(ctx context.Context, c *catalog.Catalog, name, save, title string, out io.Writer) error {
	if save == "" {
		dir, err := install.EditPatch(ctx, c, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Edit the files in %s\nthen run: skilt patch %s --save %s\n", dir, name, dir)
		return nil
	}
	if title == "" {
		title = "edits"
	}
	file, err := install.SavePatch(ctx, c, name, save, title)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Saved %s\nRun skilt sync %s to install it.\n", file, name)
	return nil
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
