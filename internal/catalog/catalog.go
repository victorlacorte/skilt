// Package catalog reads the hand-edited catalog and the lockfile next to it.
package catalog

import (
	"bytes"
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
	"strings"
	"time"
)

const (
	catalogFile    = "catalog.json"
	lockFile       = "catalog.lock.json"
	catalogVersion = 2
	lockVersion    = 1
)

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	refPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./@+-]*$`)
	oidPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Source says where a skill comes from.
type Source struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Ref        string `json:"ref,omitempty"`
}

// Locked is a Source resolved to an exact commit and rendered content.
type Locked struct {
	Source
	ResolvedRef string    `json:"resolvedRef,omitempty"`
	Commit      string    `json:"commit"`
	Tree        string    `json:"tree"`
	LockedAt    time.Time `json:"lockedAt"`
	Digest      string    `json:"digest"`
}

type file[T any] struct {
	SchemaVersion int          `json:"schemaVersion"`
	Skills        map[string]T `json:"skills"`
}

// Catalog is a catalog directory loaded into memory.
type Catalog struct {
	Dir    string
	Skills map[string]Source
	Lock   map[string]Locked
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
		// Patches are not implemented yet. Ignoring them would install the wrong content.
		if _, err := os.Stat(filepath.Join(dir, "patches", name)); err == nil {
			return nil, fmt.Errorf("%s: patches are not supported yet", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}

	var l file[Locked]
	lockPath := filepath.Join(dir, lockFile)
	err := ReadJSON(lockPath, &l)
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
	return &Catalog{Dir: dir, Skills: c.Skills, Lock: l.Skills}, nil
}

// Names returns the catalog's skill names in order.
func (c *Catalog) Names() []string { return slices.Sorted(maps.Keys(c.Skills)) }

// Current returns the lock entry for name if it still matches the catalog.
func (c *Catalog) Current(name string) (Locked, bool) {
	l, ok := c.Lock[name]
	return l, ok && l.Source == c.Skills[name]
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
