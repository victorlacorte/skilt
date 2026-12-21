package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/git"
	"github.com/victorlacorte/skilt/internal/render"
	"github.com/victorlacorte/skilt/internal/source"
)

// workspace records what an editable copy was made from. It is stored inside
// the copy's .git directory, out of the way of the skill's own files.
type workspace struct {
	Name    string                `json:"name"`
	Commit  string                `json:"commit"`
	Patches []catalog.LockedPatch `json:"patches"`
}

const workspaceFile = ".git/skilt.json"

func pinned(c *catalog.Catalog, name string) (catalog.Locked, error) {
	if _, ok := c.Skills[name]; !ok {
		return catalog.Locked{}, fmt.Errorf("%q is not in the catalog", name)
	}
	entry, ok := c.Pinned(name)
	if !ok {
		return catalog.Locked{}, fmt.Errorf("%s is not locked; run skilt sync first", name)
	}
	return entry, nil
}

// patchBase returns the files that the next patch for name applies to.
func patchBase(ctx context.Context, c *catalog.Catalog, name string, entry catalog.Locked) ([]render.File, error) {
	client := source.NewClient()
	defer client.Close()
	upstream, err := readPinned(ctx, client, entry)
	if err != nil {
		return nil, err
	}
	return render.Patched(ctx, upstream, c.Patches[name])
}

// EditPatch creates a temporary Git repository holding the locked skill with
// its current patches, and returns its path.
func EditPatch(ctx context.Context, c *catalog.Catalog, name string) (dir string, err error) {
	entry, err := pinned(c, name)
	if err != nil {
		return "", err
	}
	files, err := patchBase(ctx, c, name, entry)
	if err != nil {
		return "", err
	}
	if dir, err = os.MkdirTemp("", "skilt-patch-"+name+"-"); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	if err := render.Write(dir, files); err != nil {
		return "", err
	}
	// The commit only serves the user's own `git diff`; SavePatch does not use it.
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "--all", "--force"},
		{"-c", "user.name=skilt", "-c", "user.email=skilt@localhost", "commit", "--quiet", "--message=" + name + " at " + entry.Commit},
	} {
		if _, err := git.Isolated(ctx, dir, nil, args...); err != nil {
			return "", err
		}
	}
	return dir, catalog.WriteJSON(filepath.Join(dir, workspaceFile), workspace{name, entry.Commit, c.LockPatches(name)})
}

// SavePatch stores the edits in dir as the next patch and returns its path.
func SavePatch(ctx context.Context, c *catalog.Catalog, name, dir, title string) (string, error) {
	entry, err := pinned(c, name)
	if err != nil {
		return "", err
	}
	var w workspace
	if err := catalog.ReadJSON(filepath.Join(dir, workspaceFile), &w); err != nil {
		return "", fmt.Errorf("%s was not created by skilt patch: %w", dir, err)
	}
	if w.Name != name {
		return "", fmt.Errorf("%s holds %q, not %q", dir, w.Name, name)
	}
	if w.Commit != entry.Commit || !slices.Equal(w.Patches, c.LockPatches(name)) {
		return "", fmt.Errorf("the commit or patches of %s changed since %s was created", name, dir)
	}
	before, err := patchBase(ctx, c, name, entry)
	if err != nil {
		return "", err
	}
	after, err := render.Read(dir)
	if err != nil {
		return "", err
	}
	after = slices.DeleteFunc(after, func(f render.File) bool { return strings.HasPrefix(f.Path, ".git/") })
	// Fail now rather than on the next sync.
	if _, err := render.Skill(ctx, name, after, nil); err != nil {
		return "", err
	}
	patch, err := render.MakePatch(ctx, before, after)
	if err != nil {
		return "", err
	}
	if patch == nil {
		return "", fmt.Errorf("%s has no edits", dir)
	}
	return c.AddPatch(name, title, patch)
}

// LocalDiff shows how the installed skill differs from the locked one.
func LocalDiff(ctx context.Context, c *catalog.Catalog, d *Destination, name string) (string, error) {
	if _, err := pinned(c, name); err != nil {
		return "", err
	}
	entry, ok := c.Current(name)
	if !ok {
		return "", fmt.Errorf("the patches of %s changed; use skilt sync --dry-run %s", name, name)
	}
	condition, files, err := d.check(name, entry.Digest)
	if err != nil {
		return "", err
	}
	switch condition {
	case OK:
		return "", nil
	case Missing, Blocked:
		return "", fmt.Errorf("%s is %s", name, condition)
	}
	client := source.NewClient()
	defer client.Close()
	locked, err := renderLocked(ctx, client, c, name)
	if err != nil {
		return "", err
	}
	return render.Diff(ctx, render.Side{Label: "locked/" + name, Files: locked}, render.Side{Label: "installed/" + name, Files: files})
}
