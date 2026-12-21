// Package git runs the system Git.
package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Run runs Git in dir with the user's configuration, so that credentials and
// URL rewrites work.
func Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return run(ctx, dir, nil, nil, args)
}

// Isolated runs Git without user or system configuration, so that the result
// depends only on its input. It never treats dir as part of a repository above it.
func Isolated(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	args = append([]string{"-c", "core.attributesFile=" + os.DevNull, "-c", "core.excludesFile=" + os.DevNull}, args...)
	return run(ctx, dir, []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=0",
		"GIT_CONFIG_PARAMETERS=",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + dir + "/..",
	}, stdin, args)
}

func run(ctx context.Context, dir string, env []string, stdin []byte, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// Set when skilt runs from a Git hook, and would point Git at that repository.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY"}, name)
	})
	cmd.Env = append(append(cmd.Env, "GIT_TERMINAL_PROMPT=0"), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("git: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}
