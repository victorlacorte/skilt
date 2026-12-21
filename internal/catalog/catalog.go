// Package catalog reads the hand-edited catalog and the lockfile next to it.
package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	catalogFile    = "catalog.json"
	lockFile       = "catalog.lock.json"
	patchDir       = "patches"
	catalogVersion = 2
	lockVersion    = 1
)

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	refPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./@+-]*$`)
	oidPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	patchPattern  = regexp.MustCompile(`^([0-9]{4})-[a-z0-9]+(-[a-z0-9]+)*\.patch$`)
)

// Source says where a skill comes from.
type Source struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Ref        string `json:"ref,omitempty"`
}

// Patch is a local change on top of a skill, in `git apply` format.
type Patch struct {
	Name string
	Data []byte
}

// LockedPatch identifies the exact patch used for a Locked.
type LockedPatch struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Locked is a Source resolved to an exact commit and rendered content.
type Locked struct {
	Source
	ResolvedRef string        `json:"resolvedRef,omitempty"`
	Commit      string        `json:"commit"`
	Tree        string        `json:"tree"` // Upstream content, before patches.
	LockedAt    time.Time     `json:"lockedAt"`
	Patches     []LockedPatch `json:"patches,omitempty"`
	Digest      string        `json:"digest"` // Installed content, after patches.
}

type file[T any] struct {
	SchemaVersion int          `json:"schemaVersion"`
	Skills        map[string]T `json:"skills"`
}

// Catalog is a catalog directory loaded into memory.
type Catalog struct {
	Dir     string
	Skills  map[string]Source
	Patches map[string][]Patch // In the order they apply.
	Lock    map[string]Locked
}

// Load reads and validates the catalog and, if present, its lockfile.
func Load(dir string) (*Catalog, error) {
	var c file[Source]
	catalogPath := filepath.Join(dir, catalogFile)
	if err := ReadJSON(catalogPath, &c); err != nil {
		return nil, err
	}
	if c.SchemaVersion != catalogVersion {
		return nil, fmt.Errorf("%s: unsupported schemaVersion %d (want %d)", catalogPath, c.SchemaVersion, catalogVersion)
	}
	// A missing key must not look like an empty catalog: sync would then offer
	// to remove every installed skill.
	if c.Skills == nil {
		return nil, fmt.Errorf("%s: missing \"skills\"", catalogPath)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Skills)) {
		if !ValidName(name) {
			return nil, fmt.Errorf("%s: invalid skill name %q", catalogPath, name)
		}
		if err := c.Skills[name].validate(); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", catalogPath, name, err)
		}
	}
	patches, err := loadPatches(filepath.Join(dir, patchDir), c.Skills)
	if err != nil {
		return nil, err
	}

	var l file[Locked]
	lockPath := filepath.Join(dir, lockFile)
	err = ReadJSON(lockPath, &l)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		l.Skills = map[string]Locked{}
	case err != nil:
		return nil, err
	case l.SchemaVersion != lockVersion:
		return nil, fmt.Errorf("%s: unsupported schemaVersion %d (want %d)", lockPath, l.SchemaVersion, lockVersion)
	case l.Skills == nil:
		return nil, fmt.Errorf("%s: missing \"skills\"", lockPath)
	}
	for name, e := range l.Skills {
		if !oidPattern.MatchString(e.Commit) || !oidPattern.MatchString(e.Tree) || !digestPattern.MatchString(e.Digest) {
			return nil, fmt.Errorf("%s: %s: invalid commit, tree or digest", lockPath, name)
		}
	}
	return &Catalog{Dir: dir, Skills: c.Skills, Patches: patches, Lock: l.Skills}, nil
}

// loadPatches rejects anything it does not recognize: a misnamed patch that was
// skipped would install the wrong content.
func loadPatches(root string, skills map[string]Source) (map[string][]Patch, error) {
	patches := map[string][]Patch{}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return patches, nil
	}
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		name := d.Name()
		if name == ".DS_Store" {
			continue
		}
		dir := filepath.Join(root, name)
		if _, ok := skills[name]; !ok {
			return nil, fmt.Errorf("%s: no skill named %q in the catalog", dir, name)
		}
		entries, err := os.ReadDir(dir) // Sorted by name.
		if err != nil {
			return nil, err
		}
		numbers := map[string]string{}
		for _, e := range entries {
			if e.Name() == ".DS_Store" {
				continue
			}
			file := filepath.Join(dir, e.Name())
			m := patchPattern.FindStringSubmatch(e.Name())
			if m == nil {
				return nil, fmt.Errorf("%s: patches must be named like 0001-title.patch", file)
			}
			if other, ok := numbers[m[1]]; ok {
				return nil, fmt.Errorf("%s: has the same number as %s", file, other)
			}
			numbers[m[1]] = e.Name()
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			patches[name] = append(patches[name], Patch{e.Name(), data})
		}
	}
	return patches, nil
}

// AddPatch writes data as the next patch for name and returns its path.
func (c *Catalog) AddPatch(name, title string, data []byte) (string, error) {
	next := 1
	if existing := c.Patches[name]; len(existing) > 0 {
		last, err := strconv.Atoi(existing[len(existing)-1].Name[:4])
		if err != nil {
			return "", err
		}
		next = last + 1
	}
	file := fmt.Sprintf("%04d-%s.patch", next, title)
	if !patchPattern.MatchString(file) {
		return "", fmt.Errorf("invalid patch title %q (use lowercase letters, digits and dashes)", title)
	}
	dir := filepath.Join(c.Dir, patchDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, file)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(p))
	}
	return p, nil
}

// Names returns the catalog's skill names in order.
func (c *Catalog) Names() []string { return slices.Sorted(maps.Keys(c.Skills)) }

// Pinned returns the lock entry for name if it still has the catalog's source.
// Its commit is then still wanted, even if the patches changed.
func (c *Catalog) Pinned(name string) (Locked, bool) {
	l, ok := c.Lock[name]
	return l, ok && l.Source == c.Skills[name]
}

// Current is like Pinned, but also requires the same patches.
func (c *Catalog) Current(name string) (Locked, bool) {
	l, ok := c.Pinned(name)
	return l, ok && slices.Equal(l.Patches, c.LockPatches(name))
}

// LockPatches returns the lockfile form of the catalog's patches for name.
func (c *Catalog) LockPatches(name string) []LockedPatch {
	var locked []LockedPatch
	for _, p := range c.Patches[name] {
		locked = append(locked, LockedPatch{p.Name, fmt.Sprintf("%x", sha256.Sum256(p.Data))})
	}
	return locked
}

// SaveLock replaces the lockfile.
func (c *Catalog) SaveLock(lock map[string]Locked) error {
	if err := WriteJSON(filepath.Join(c.Dir, lockFile), file[Locked]{lockVersion, lock}); err != nil {
		return err
	}
	c.Lock = lock
	return nil
}

// ValidName reports whether name is safe to use as a skill directory.
func ValidName(name string) bool { return len(name) <= 64 && namePattern.MatchString(name) }

func (s Source) validate() error {
	if !repoPattern.MatchString(s.Repository) {
		return fmt.Errorf("invalid repository %q (want owner/repo)", s.Repository)
	}
	if !fs.ValidPath(s.Path) || path.Clean(s.Path) != s.Path || strings.ContainsFunc(s.Path, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("invalid path %q", s.Path)
	}
	if s.Ref != "" && !refPattern.MatchString(s.Ref) {
		return fmt.Errorf("invalid ref %q", s.Ref)
	}
	return nil
}

// ReadJSON decodes exactly one JSON value and rejects unknown fields.
func ReadJSON(name string, v any) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%s: unexpected data after the JSON value", name)
	}
	return nil
}

// WriteJSON atomically replaces name with indented JSON.
func WriteJSON(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), ".skilt-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
