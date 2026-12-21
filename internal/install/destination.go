// Package install compares and syncs installed skills with the lock.
package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/render"
)

const (
	stateFile    = ".skilt-state.json"
	stateVersion = 1
)

// Condition describes an installed skill relative to the lock.
type Condition string

const (
	OK        Condition = "ok"
	Missing   Condition = "missing"
	Outdated  Condition = "outdated"  // As skilt left it, but the lock wants something else.
	Modified  Condition = "modified"  // Edited since skilt installed it.
	Unmanaged Condition = "unmanaged" // Not installed by skilt.
	Blocked   Condition = "blocked"   // A symlink or a file, which skilt never touches.
)

type installed struct {
	Commit string `json:"commit"`
	Digest string `json:"digest"`
}

type state struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Skills        map[string]installed `json:"skills"`
}

// Destination is a directory of installed skills.
type Destination struct {
	root  string
	state state
}

// Open reads the state of ~/.agents/skills under home. It creates nothing.
func Open(home string) (*Destination, error) {
	root := filepath.Join(home, ".agents", "skills")
	// Through a symlinked parent, skilt would write somewhere unexpected, such
	// as a dotfiles checkout.
	for _, dir := range []string{filepath.Dir(root), root} {
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s must be a real directory, not a symlink or file", dir)
		}
	}
	d := &Destination{root: root}
	err := catalog.ReadJSON(d.path(stateFile), &d.state)
	if errors.Is(err, fs.ErrNotExist) {
		d.state = state{stateVersion, map[string]installed{}}
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	if d.state.SchemaVersion != stateVersion || d.state.Skills == nil {
		return nil, fmt.Errorf("%s: unsupported or incomplete state", d.path(stateFile))
	}
	for name := range d.state.Skills {
		if !catalog.ValidName(name) {
			return nil, fmt.Errorf("%s: invalid skill name %q", d.path(stateFile), name)
		}
	}
	return d, nil
}

func (d *Destination) path(name string) string { return filepath.Join(d.root, name) }

// check compares the installed skill with the wanted digest. An empty digest
// never matches.
func (d *Destination) check(name, want string) (Condition, []render.File, error) {
	info, err := os.Lstat(d.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return Missing, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() {
		return Blocked, nil, nil
	}
	files, err := render.Read(d.path(name))
	if err != nil {
		return "", nil, err
	}
	digest := render.Digest(files)
	previous, managed := d.state.Skills[name]
	switch {
	case digest == want:
		return OK, files, nil
	case !managed:
		return Unmanaged, files, nil
	case digest != previous.Digest:
		return Modified, files, nil
	}
	return Outdated, files, nil
}

// replace swaps in files, keeping the old directory until the new one is in place.
func (d *Destination) replace(name string, files []render.File, commit string) error {
	if err := os.MkdirAll(d.root, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(d.root, ".skilt-tmp-")
	if err != nil {
		return err
	}
	fresh, old := filepath.Join(tmp, "new"), filepath.Join(tmp, "old")
	if err := render.Write(fresh, files); err != nil {
		return errors.Join(err, os.RemoveAll(tmp))
	}
	err = os.Rename(d.path(name), old)
	hadOld := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(err, os.RemoveAll(tmp))
	}
	if err := os.Rename(fresh, d.path(name)); err != nil {
		if hadOld {
			if restore := os.Rename(old, d.path(name)); restore != nil {
				return fmt.Errorf("%w; the previous version is in %s", err, old)
			}
		}
		return errors.Join(err, os.RemoveAll(tmp))
	}
	if err := d.record(name, installed{commit, render.Digest(files)}); err != nil {
		return err
	}
	return os.RemoveAll(tmp)
}

func (d *Destination) remove(name string) error {
	if err := os.RemoveAll(d.path(name)); err != nil {
		return err
	}
	return d.forget(name)
}

func (d *Destination) record(name string, i installed) error {
	if d.state.Skills[name] == i {
		return nil
	}
	d.state.Skills[name] = i
	return catalog.WriteJSON(d.path(stateFile), d.state)
}

func (d *Destination) forget(name string) error {
	delete(d.state.Skills, name)
	return catalog.WriteJSON(d.path(stateFile), d.state)
}
