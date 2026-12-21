package install

import (
	"context"
	"fmt"
	"time"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/render"
	"github.com/victorlacorte/skilt/internal/source"
)

// relock builds a lock entry for a skill whose source or patches changed. It
// keeps the pinned commit unless the source changed.
func relock(ctx context.Context, client *source.Client, c *catalog.Catalog, name string, now time.Time) (catalog.Locked, []render.File, error) {
	entry, pinned := c.Pinned(name)
	var upstream []render.File
	var err error
	if pinned {
		upstream, err = readPinned(ctx, client, entry)
	} else {
		entry = catalog.Locked{Source: c.Skills[name], LockedAt: now.UTC().Truncate(time.Second)}
		entry.ResolvedRef, entry.Commit, err = client.Resolve(ctx, entry.Repository, entry.Ref)
		if err == nil {
			entry.Tree, upstream, err = client.Read(ctx, entry.Repository, entry.Commit, entry.Path)
		}
	}
	if err != nil {
		return catalog.Locked{}, nil, err
	}
	files, err := render.Skill(ctx, name, upstream, c.Patches[name])
	if err != nil {
		return catalog.Locked{}, nil, err
	}
	entry.Patches, entry.Digest = c.LockPatches(name), render.Digest(files)
	return entry, files, nil
}

// renderLocked renders a skill whose lock entry is current, and checks the
// result against the lock.
func renderLocked(ctx context.Context, client *source.Client, c *catalog.Catalog, name string) ([]render.File, error) {
	entry := c.Lock[name]
	upstream, err := readPinned(ctx, client, entry)
	if err != nil {
		return nil, err
	}
	files, err := render.Skill(ctx, name, upstream, c.Patches[name])
	if err != nil {
		return nil, err
	}
	if render.Digest(files) != entry.Digest {
		return nil, fmt.Errorf("content at %s does not match the lockfile", entry.Commit)
	}
	return files, nil
}

// readPinned reads upstream files and checks them against the locked tree.
func readPinned(ctx context.Context, client *source.Client, entry catalog.Locked) ([]render.File, error) {
	tree, files, err := client.Read(ctx, entry.Repository, entry.Commit, entry.Path)
	if err != nil {
		return nil, err
	}
	if tree != entry.Tree {
		return nil, fmt.Errorf("content at %s does not match the lockfile", entry.Commit)
	}
	return files, nil
}
