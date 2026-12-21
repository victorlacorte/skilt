// Package source reads skills from upstream Git repositories.
package source

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/victorlacorte/skilt/internal/render"
)

var (
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	stableTag  = regexp.MustCompile(`^refs/tags/v?(\d+)\.(\d+)\.(\d+)$`)
)

// Client fetches repositories into a temporary directory. Close removes it.
type Client struct {
	tmp   string
	repos map[string]string
	refs  map[string]map[string]string
}

func NewClient() *Client {
	return &Client{repos: map[string]string{}, refs: map[string]map[string]string{}}
}

func (c *Client) Close() error {
	if c.tmp == "" {
		return nil
	}
	return os.RemoveAll(c.tmp)
}

func remoteURL(repository string) string { return "https://github.com/" + repository + ".git" }

// Resolve turns ref into a commit. An empty ref means the highest stable
// version tag, or the default branch if there is none. The returned name is
// empty when ref is already a commit.
func (c *Client) Resolve(ctx context.Context, repository, ref string) (name, commit string, err error) {
	if fullCommit.MatchString(ref) {
		return "", ref, nil
	}
	refs, err := c.listRefs(ctx, repository)
	if err != nil {
		return "", "", err
	}
	if ref == "" {
		if name := highestStable(refs); name != "" {
			return name, refs[name], nil
		}
		if refs["HEAD"] == "" {
			return "", "", fmt.Errorf("%s has no version tags and no default branch", repository)
		}
		return "HEAD", refs["HEAD"], nil
	}
	if commit := refs[ref]; commit != "" && strings.HasPrefix(ref, "refs/") {
		return ref, commit, nil
	}
	tag, branch := "refs/tags/"+ref, "refs/heads/"+ref
	switch {
	case refs[tag] != "" && refs[branch] != "":
		return "", "", fmt.Errorf("%s: %q is both a tag and a branch; use %s or %s", repository, ref, tag, branch)
	case refs[tag] != "":
		return tag, refs[tag], nil
	case refs[branch] != "":
		return branch, refs[branch], nil
	}
	return "", "", fmt.Errorf("%s: no tag or branch named %q (commits need all 40 characters)", repository, ref)
}

// listRefs maps ref names to commits, following annotated tags.
func (c *Client) listRefs(ctx context.Context, repository string) (map[string]string, error) {
	if refs, ok := c.refs[repository]; ok {
		return refs, nil
	}
	out, err := git(ctx, "", "ls-remote", remoteURL(repository), "HEAD", "refs/heads/*", "refs/tags/*")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(string(out)) {
		oid, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		// Git lists the peeled "^{}" line right after its tag, so it wins.
		refs[strings.TrimSuffix(name, "^{}")] = oid
	}
	c.refs[repository] = refs
	return refs, nil
}

func highestStable(refs map[string]string) string {
	var best string
	var bestVersion []int
	for name := range refs {
		m := stableTag.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		version := make([]int, 3)
		valid := true
		for i := range version {
			n, err := strconv.Atoi(m[i+1])
			valid = valid && err == nil
			version[i] = n
		}
		if !valid {
			continue
		}
		// Break ties such as v1.0.0 and 1.0.0 by name to stay deterministic.
		if d := slices.Compare(version, bestVersion); best == "" || d > 0 || (d == 0 && name > best) {
			best, bestVersion = name, version
		}
	}
	return best
}

// Read returns the files under dir at commit, and dir's Git tree hash.
func (c *Client) Read(ctx context.Context, repository, commit, dir string) (tree string, files []render.File, err error) {
	repo, err := c.fetch(ctx, repository, commit)
	if err != nil {
		return "", nil, err
	}
	spec := commit + "^{tree}"
	if dir != "." {
		spec = commit + ":" + dir
	}
	out, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", spec)
	if err != nil {
		return "", nil, fmt.Errorf("%s has no %q at %s", repository, dir, commit)
	}
	tree = strings.TrimSpace(string(out))
	out, err = git(ctx, repo, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %q is not a directory: %w", repository, dir, err)
	}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return "", nil, fmt.Errorf("unexpected git ls-tree output %q", entry)
		}
		f := render.File{Path: name}
		switch fields[0] {
		case "100644":
			f.Kind = render.Regular
		case "100755":
			f.Kind = render.Executable
		default:
			return "", nil, fmt.Errorf("%s: %q is a symlink or submodule, which is not supported", repository, name)
		}
		if f.Data, err = git(ctx, repo, "cat-file", "blob", fields[2]); err != nil {
			return "", nil, err
		}
		files = append(files, f)
	}
	return tree, files, nil
}

func (c *Client) fetch(ctx context.Context, repository, commit string) (string, error) {
	key := repository + "@" + commit
	if repo, ok := c.repos[key]; ok {
		return repo, nil
	}
	if c.tmp == "" {
		tmp, err := os.MkdirTemp("", "skilt-git-")
		if err != nil {
			return "", err
		}
		c.tmp = tmp
	}
	repo := filepath.Join(c.tmp, strconv.Itoa(len(c.repos)))
	if _, err := git(ctx, "", "init", "--quiet", "--bare", repo); err != nil {
		return "", err
	}
	if _, err := git(ctx, repo, "fetch", "--quiet", "--depth=1", "--no-tags", remoteURL(repository), commit); err != nil {
		return "", err
	}
	c.repos[key] = repo
	return repo, nil
}

func git(ctx context.Context, repo string, args ...string) ([]byte, error) {
	command := args[0]
	if repo != "" {
		args = append([]string{"--git-dir=" + repo}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	// Set when skilt runs from a Git hook, and would point Git at that repository.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY"}, name)
	})
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", command, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
