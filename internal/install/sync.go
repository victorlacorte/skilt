package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/render"
	"github.com/victorlacorte/skilt/internal/source"
)

// Confirm asks a yes/no question. An error aborts the sync.
type Confirm func(question string) (bool, error)

// Options configures Sync.
type Options struct {
	Names   []string // Empty means the whole catalog, including removals.
	DryRun  bool
	Confirm Confirm // Nil means yes to everything.
	Out     io.Writer
	Now     func() time.Time
}

type action string

const (
	add    action = "install"
	update action = "update"
	remove action = "remove"
)

type change struct {
	name      string
	action    action
	condition Condition
	before    string // Digest of what is installed now.
	files     []render.File
	commit    string
	diff      string
}

func (c change) describe() string {
	s := fmt.Sprintf("%s %s", c.action, c.name)
	switch c.condition {
	case Modified:
		s += " (discards local edits)"
	case Unmanaged:
		s += " (replaces a directory skilt did not install)"
	}
	return s
}

// Sync makes installed skills match the catalog. It works out every change and
// asks every question before it writes anything.
func Sync(ctx context.Context, c *catalog.Catalog, d *Destination, o Options) error {
	names := o.Names
	if len(names) == 0 {
		names = c.Names()
	}
	for _, name := range names {
		if _, ok := c.Skills[name]; !ok {
			return fmt.Errorf("%q is not in the catalog", name)
		}
	}
	names = slices.Compact(slices.Sorted(slices.Values(names)))

	client := source.NewClient()
	defer client.Close()

	lock := maps.Clone(c.Lock)
	var changes []change
	var adopt, forget, blocked []string
	for _, name := range names {
		entry, locked := c.Current(name)
		var files []render.File
		if !locked {
			var err error
			if entry, files, err = resolve(ctx, client, name, c.Skills[name], o.Now()); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			lock[name] = entry
		}
		condition, before, err := d.check(name, entry.Digest)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if condition == OK {
			adopt = append(adopt, name)
			continue
		}
		if condition == Blocked {
			blocked = append(blocked, name)
			continue
		}
		if files == nil {
			if files, err = readLocked(ctx, client, name, entry); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		ch := change{name: name, action: add, condition: condition, files: files, commit: entry.Commit}
		if condition != Missing {
			ch.action, ch.before = update, render.Digest(before)
			if ch.diff, err = render.Diff(ctx, name, before, files); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		changes = append(changes, ch)
	}

	if len(o.Names) == 0 {
		maps.DeleteFunc(lock, func(name string, _ catalog.Locked) bool {
			_, ok := c.Skills[name]
			return !ok
		})
		for _, name := range slices.Sorted(maps.Keys(d.state.Skills)) {
			if _, ok := c.Skills[name]; ok {
				continue
			}
			condition, before, err := d.check(name, "")
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if condition == Missing || condition == Blocked {
				forget = append(forget, name)
				continue
			}
			changes = append(changes, change{name: name, action: remove, condition: condition, before: render.Digest(before)})
		}
	}

	for _, ch := range changes {
		fmt.Fprintln(o.Out, ch.describe())
	}
	for _, name := range blocked {
		fmt.Fprintf(o.Out, "skip %s: %s is a symlink or a file\n", name, d.path(name))
	}
	if len(changes) == 0 && len(blocked) == 0 {
		fmt.Fprintln(o.Out, "Everything is in sync.")
	}
	if o.DryRun {
		for _, ch := range changes {
			fmt.Fprint(o.Out, ch.diff)
		}
		return blockedError(blocked)
	}

	var accepted []change
	for _, ch := range changes {
		if ch.action != add {
			fmt.Fprint(o.Out, ch.diff)
			if o.Confirm != nil {
				yes, err := o.Confirm(ch.describe() + "?")
				if err != nil {
					return fmt.Errorf("nothing was changed: %w", err)
				}
				if !yes {
					continue
				}
			}
		}
		accepted = append(accepted, ch)
	}

	if !maps.Equal(lock, c.Lock) {
		if err := c.SaveLock(lock); err != nil {
			return err
		}
	}
	for _, name := range adopt {
		if err := d.record(name, installed{lock[name].Commit, lock[name].Digest}); err != nil {
			return err
		}
	}
	for _, name := range forget {
		if err := d.forget(name); err != nil {
			return err
		}
	}
	for _, ch := range accepted {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.apply(ch); err != nil {
			return fmt.Errorf("%s: %w", ch.name, err)
		}
		fmt.Fprintf(o.Out, "done: %s %s\n", ch.action, ch.name)
	}
	return blockedError(blocked)
}

func (d *Destination) apply(ch change) error {
	// The skill may have been edited while a prompt was waiting.
	condition, now, err := d.check(ch.name, "")
	if err != nil {
		return err
	}
	unchanged := condition == Missing
	if ch.action != add {
		unchanged = condition != Missing && condition != Blocked && render.Digest(now) == ch.before
	}
	if !unchanged {
		return errors.New("changed while skilt was running; run sync again")
	}
	if ch.action == remove {
		return d.remove(ch.name)
	}
	return d.replace(ch.name, ch.files, ch.commit)
}

func resolve(ctx context.Context, client *source.Client, name string, s catalog.Source, now time.Time) (catalog.Locked, []render.File, error) {
	ref, commit, err := client.Resolve(ctx, s.Repository, s.Ref)
	if err != nil {
		return catalog.Locked{}, nil, err
	}
	tree, files, err := client.Read(ctx, s.Repository, commit, s.Path)
	if err != nil {
		return catalog.Locked{}, nil, err
	}
	if err := render.Validate(name, files); err != nil {
		return catalog.Locked{}, nil, err
	}
	return catalog.Locked{
		Source: s, ResolvedRef: ref, Commit: commit, Tree: tree,
		LockedAt: now.UTC().Truncate(time.Second), Digest: render.Digest(files),
	}, files, nil
}

func readLocked(ctx context.Context, client *source.Client, name string, l catalog.Locked) ([]render.File, error) {
	tree, files, err := client.Read(ctx, l.Repository, l.Commit, l.Path)
	if err != nil {
		return nil, err
	}
	if err := render.Validate(name, files); err != nil {
		return nil, err
	}
	if tree != l.Tree || render.Digest(files) != l.Digest {
		return nil, fmt.Errorf("content at %s does not match the lockfile", l.Commit)
	}
	return files, nil
}

func blockedError(names []string) error {
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("skipped %d skill(s) blocked by a symlink or file", len(names))
}

// Status is one line of `skilt status`.
type Status struct {
	Name      string
	Condition Condition
	Commit    string // Locked commit; empty if not locked.
	Note      string
}

// List reports on every catalog skill, and on skills skilt installed that have
// since left the catalog. It does not use the network.
func List(c *catalog.Catalog, d *Destination) ([]Status, error) {
	var list []Status
	for _, name := range c.Names() {
		entry, locked := c.Current(name)
		if !locked {
			entry = catalog.Locked{}
		}
		condition, _, err := d.check(name, entry.Digest)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		s := Status{Name: name, Condition: condition, Commit: entry.Commit}
		if !locked {
			s.Note = "not locked"
		}
		list = append(list, s)
	}
	for _, name := range slices.Sorted(maps.Keys(d.state.Skills)) {
		if _, ok := c.Skills[name]; ok {
			continue
		}
		condition, _, err := d.check(name, d.state.Skills[name].Digest)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		list = append(list, Status{Name: name, Condition: condition, Note: "not in the catalog"})
	}
	return list, nil
}
