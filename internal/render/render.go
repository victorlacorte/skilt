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
)

// Kind is the type of a file, limited to what Git can store.
type Kind string

const (
	Regular    Kind = "file"
	Executable Kind = "exec"
	Symlink    Kind = "link" // Only read from installed skills; Validate rejects it.
)

// File is one file of a skill. Path is slash-separated and relative.
type File struct {
	Path string
	Kind Kind
	Data []byte // For a symlink, its target.
}

// Validate checks that files form a skill called name that is safe to write.
func Validate(name string, files []File) error {
	seen := map[string]string{}
	var manifest []byte
	for _, f := range files {
		if f.Kind != Regular && f.Kind != Executable {
			return fmt.Errorf("%q: symlinks are not supported", f.Path)
		}
		if !fs.ValidPath(f.Path) || !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			return fmt.Errorf("unsafe path %q", f.Path)
		}
		// macOS file systems usually ignore case, so one would overwrite the other.
		key := strings.ToLower(f.Path)
		if other, ok := seen[key]; ok {
			return fmt.Errorf("%q and %q differ only in case", other, f.Path)
		}
		seen[key] = f.Path
		if f.Path == "SKILL.md" {
			manifest = f.Data
		}
	}
	if manifest == nil {
		return errors.New("no SKILL.md")
	}
	got, err := manifestName(manifest)
	if err != nil {
		return err
	}
	if got != name {
		return fmt.Errorf("SKILL.md is named %q; installing under another name is not supported yet", got)
	}
	return nil
}

func manifestName(data []byte) (string, error) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if lines[0] != "---" {
		return "", errors.New("SKILL.md has no frontmatter")
	}
	for _, line := range lines[1:] {
		if line == "---" {
			break
		}
		if value, ok := strings.CutPrefix(line, "name:"); ok {
			return strings.Trim(strings.TrimSpace(value), `"'`), nil
		}
	}
	return "", errors.New("SKILL.md frontmatter has no name")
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

// Diff returns a unified diff of the skill called name that is safe to print to a terminal.
func Diff(ctx context.Context, name string, installed, updated []File) (string, error) {
	tmp, err := os.MkdirTemp("", "skilt-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := Write(filepath.Join(tmp, "installed", name), installed); err != nil {
		return "", err
	}
	if err := Write(filepath.Join(tmp, "updated", name), updated); err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-color", "--no-prefix", "installed", "updated")
	cmd.Dir = tmp
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// Exit status 1 means the directories differ.
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return "", fmt.Errorf("git diff: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (r < ' ' || (r >= 0x7f && r < 0xa0)) {
			return '\uFFFD'
		}
		return r
	}, string(out)), nil
}
