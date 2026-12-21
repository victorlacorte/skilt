// Package render handles the files that make up one skill.
package render

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/victorlacorte/skilt/internal/catalog"
	"github.com/victorlacorte/skilt/internal/git"
)

// Kind is the type of a file, limited to what Git can store.
type Kind string

const (
	Regular    Kind = "file"
	Executable Kind = "exec"
	Symlink    Kind = "link" // Only read from installed skills; rendering rejects it.
)

// File is one file of a skill. Path is slash-separated and relative.
type File struct {
	Path string
	Kind Kind
	Data []byte // For a symlink, its target.
}

// Skill renders upstream files into the skill installed as name: it applies
// patches in order, then sets the name in SKILL.md.
func Skill(ctx context.Context, name string, upstream []File, patches []catalog.Patch) ([]File, error) {
	files, err := Patched(ctx, upstream, patches)
	if err != nil {
		return nil, err
	}
	for i, f := range files {
		if f.Path == "SKILL.md" {
			if files[i].Data, err = rename(f.Data, name); err != nil {
				return nil, err
			}
			return files, nil
		}
	}
	return nil, errors.New("no SKILL.md")
}

// Patched applies patches to upstream files, without renaming the skill.
func Patched(ctx context.Context, upstream []File, patches []catalog.Patch) ([]File, error) {
	if err := checkPaths(upstream); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "skilt-render-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "skill")
	if err := Write(dir, upstream); err != nil {
		return nil, err
	}
	for _, p := range patches {
		if _, err := git.Isolated(ctx, dir, p.Data, "apply", "--whitespace=nowarn", "-"); err != nil {
			return nil, fmt.Errorf("patch %s does not apply: %w", p.Name, err)
		}
	}
	// Reading the result back, even without patches, ensures that it matches
	// what Read will later find installed.
	files, err := Read(dir)
	if err != nil {
		return nil, err
	}
	return files, checkPaths(files)
}

// checkPaths checks that files are safe to write.
func checkPaths(files []File) error {
	seen := map[string]string{}
	for _, f := range files {
		if f.Kind != Regular && f.Kind != Executable {
			return fmt.Errorf("%q: symlinks are not supported", f.Path)
		}
		// macOS file systems usually ignore case, so one would overwrite the other.
		key := strings.ToLower(f.Path)
		if !fs.ValidPath(f.Path) || !filepath.IsLocal(filepath.FromSlash(f.Path)) || slices.Contains(strings.Split(key, "/"), ".git") {
			return fmt.Errorf("unsafe path %q", f.Path)
		}
		if other, ok := seen[key]; ok {
			return fmt.Errorf("%q and %q differ only in case", other, f.Path)
		}
		seen[key] = f.Path
	}
	return nil
}

// rename sets the frontmatter name and leaves every other byte alone. It does
// not re-serialize the YAML, so diffs against upstream stay small.
func rename(manifest []byte, name string) ([]byte, error) {
	var out []byte
	inFrontmatter, done := false, false
	for i, line := range slices.Collect(bytes.Lines(manifest)) {
		text := bytes.TrimRight(line, "\r\n")
		switch {
		case i == 0:
			if string(text) != "---" {
				return nil, errors.New("SKILL.md has no frontmatter")
			}
			inFrontmatter = true
		case string(text) == "---":
			inFrontmatter = false
		case inFrontmatter && !done && bytes.HasPrefix(text, []byte("name:")):
			done = true
			if current := strings.Trim(strings.TrimSpace(string(text[len("name:"):])), `"'`); current != name {
				out = append(append(append(out, "name: "...), name...), line[len(text):]...)
				continue
			}
		}
		out = append(out, line...)
	}
	if !done {
		return nil, errors.New("SKILL.md frontmatter has no name")
	}
	return out, nil
}

// Digest hashes paths, kinds and contents, independent of order.
func Digest(files []File) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	h := sha256.New()
	for _, f := range sorted {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00", f.Path, f.Kind, len(f.Data))
		h.Write(f.Data)
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil))
}

// Read loads the skill in dir. It ignores .DS_Store and empty directories.
func Read(dir string) ([]File, error) {
	var files []File
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == ".DS_Store" {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		f := File{Path: filepath.ToSlash(rel), Kind: Regular}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			f.Kind, f.Data = Symlink, []byte(target)
		case info.Mode().IsRegular():
			if info.Mode()&0o100 != 0 {
				f.Kind = Executable
			}
			if f.Data, err = os.ReadFile(p); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: unsupported file type", p)
		}
		files = append(files, f)
		return nil
	})
	return files, err
}

// Write creates files under dir.
func Write(dir string, files []File) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		var err error
		switch f.Kind {
		case Symlink:
			err = os.Symlink(string(f.Data), p)
		case Executable:
			err = os.WriteFile(p, f.Data, 0o755)
		default:
			err = os.WriteFile(p, f.Data, 0o644)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Side is one side of a diff.
type Side struct {
	Label string
	Files []File
}

// Diff returns a unified diff that is safe to print to a terminal.
func Diff(ctx context.Context, before, after Side) (string, error) {
	out, err := diff(ctx, before, after)
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (r < ' ' || (r >= 0x7f && r < 0xa0)) {
			return '\uFFFD'
		}
		return r
	}, string(out)), err
}

// MakePatch returns a patch that turns before into after, or nothing if they
// are equal.
func MakePatch(ctx context.Context, before, after []File) ([]byte, error) {
	patch, err := diff(ctx, Side{"a", before}, Side{"b", after}, "--binary")
	if err != nil || len(patch) == 0 {
		return nil, err
	}
	got, err := Patched(ctx, before, []catalog.Patch{{Name: "being created", Data: patch}})
	if err != nil {
		return nil, err
	}
	if Digest(got) != Digest(after) {
		return nil, errors.New("the patch does not reproduce the edited files")
	}
	return patch, nil
}

func diff(ctx context.Context, before, after Side, flags ...string) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "skilt-diff-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, s := range []Side{before, after} {
		if err := Write(filepath.Join(tmp, filepath.FromSlash(s.Label)), s.Files); err != nil {
			return nil, err
		}
	}
	args := append([]string{"diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--no-prefix"}, flags...)
	out, err := git.Isolated(ctx, tmp, nil, append(args, "--", before.Label, after.Label)...)
	// Exit status 1 means the directories differ.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		err = nil
	}
	return out, err
}
