package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// env is a temporary home, catalog and upstream repository. Git's insteadOf
// setting redirects GitHub URLs to the local upstream.
type env struct {
	t                       *testing.T
	home, catalog, upstream string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	e := &env{t, filepath.Join(root, "home"), filepath.Join(root, "catalog"), filepath.Join(root, "remotes/acme/skills.git")}
	for _, dir := range []string{e.home, e.catalog, e.upstream} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"HOME": e.home, "SKILT_CATALOG": e.catalog,
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "url.file://" + filepath.Join(root, "remotes") + "/.insteadOf",
		"GIT_CONFIG_VALUE_0": "https://github.com/",
		"GIT_AUTHOR_NAME":    "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	e.git("init", "-q", "-b", "main")
	e.release("one", "v1.0.0")
	e.setCatalog(`"review": {"repository": "acme/skills", "path": "skills/review"}`)
	return e
}

func (e *env) git(args ...string) string {
	e.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = e.upstream
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *env) write(name, data string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(name string) string {
	e.t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func (e *env) release(body, tag string) string {
	e.t.Helper()
	e.write(filepath.Join(e.upstream, "skills/review/SKILL.md"), "---\nname: review\n---\n"+body+"\n")
	e.git("add", ".")
	e.git("commit", "-q", "-m", body)
	if tag != "" {
		e.git("tag", "-a", tag, "-m", tag)
	}
	return e.git("rev-parse", "HEAD")
}

func (e *env) setCatalog(skills string) {
	e.write(filepath.Join(e.catalog, "catalog.json"), `{"schemaVersion": 2, "skills": {`+skills+`}}`)
}

func (e *env) skill() string { return filepath.Join(e.home, ".agents/skills/review/SKILL.md") }
func (e *env) lock() string  { return filepath.Join(e.catalog, "catalog.lock.json") }

func (e *env) run(stdin string, args ...string) (string, error) {
	var out bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(stdin), stdin != "", &out)
	return out.String(), err
}

func (e *env) ok(stdin string, args ...string) string {
	e.t.Helper()
	out, err := e.run(stdin, args...)
	if err != nil {
		e.t.Fatalf("skilt %v: %v\n%s", args, err, out)
	}
	return out
}

func (e *env) fails(want, stdin string, args ...string) {
	e.t.Helper()
	out, err := e.run(stdin, args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		e.t.Fatalf("skilt %v: got error %v, want %q\n%s", args, err, want, out)
	}
}

func contains(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("got %q, want it to contain %q", got, want)
	}
}

func TestSyncPinsHighestStableTag(t *testing.T) {
	e := newEnv(t)
	e.release("nine", "v1.9.0")
	want := e.release("ten", "v1.10.0")
	e.release("beta", "v2.0.0-beta.1")
	e.release("unreleased", "")

	contains(t, e.ok("", "status"), "not locked")
	e.ok("", "sync")
	contains(t, e.read(e.skill()), "ten")
	contains(t, e.read(e.lock()), want)
	contains(t, e.read(e.lock()), "refs/tags/v1.10.0")
	contains(t, e.ok("", "status"), "ok")

	// A newer release does not move the lock, and being in sync needs no network.
	e.release("eleven", "v1.11.0")
	before := e.read(e.lock())
	if err := os.Rename(e.upstream, e.upstream+".gone"); err != nil {
		t.Fatal(err)
	}
	contains(t, e.ok("", "sync"), "Everything is in sync")
	if e.read(e.lock()) != before {
		t.Fatal("the lock moved")
	}
}

func TestSyncReinstallsLockedCommit(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	e.release("two", "v2.0.0")
	if err := os.RemoveAll(filepath.Dir(e.skill())); err != nil {
		t.Fatal(err)
	}
	contains(t, e.ok("", "status"), "missing")
	e.ok("", "sync")
	contains(t, e.read(e.skill()), "one")
}

func TestSyncRejectsLockMismatch(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	other := e.release("two", "")
	first := e.git("rev-parse", "v1.0.0^{commit}")
	e.write(e.lock(), strings.ReplaceAll(e.read(e.lock()), first, other))
	os.RemoveAll(filepath.Dir(e.skill()))
	e.fails("does not match the lockfile", "", "sync")
}

func TestSyncAsksBeforeUpdating(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	e.release("two", "v2.0.0")
	e.setCatalog(`"review": {"repository": "acme/skills", "path": "skills/review", "ref": "main"}`)
	lock := e.read(e.lock())

	unchanged := func() {
		t.Helper()
		contains(t, e.read(e.skill()), "one")
		if e.read(e.lock()) != lock {
			t.Fatal("the lock changed")
		}
	}
	e.fails("needs confirmation", "", "sync")
	unchanged()
	out := e.ok("", "sync", "review", "--dry-run")
	contains(t, out, "--- installed/review/SKILL.md")
	contains(t, out, "-one")
	contains(t, out, "+two")
	unchanged()

	e.ok("n\n", "sync")
	contains(t, e.read(e.skill()), "one")
	contains(t, e.ok("", "status"), "outdated")

	e.ok("y\n", "sync")
	contains(t, e.read(e.skill()), "two")
	contains(t, e.ok("", "status"), "ok")
}

func TestSyncProtectsLocalEdits(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	e.write(e.skill(), "mine\n")
	contains(t, e.ok("", "status"), "modified")
	e.fails("needs confirmation", "", "sync")
	contains(t, e.ok("n\n", "sync"), "discards local edits")
	contains(t, e.read(e.skill()), "mine")
	e.ok("", "sync", "-force")
	contains(t, e.read(e.skill()), "one")
}

func TestSyncDetectsEditsMadeDuringPrompt(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	e.write(e.skill(), "first edit\n")
	var out bytes.Buffer
	in := readerFunc(func(p []byte) (int, error) {
		e.write(e.skill(), "second edit\n")
		return copy(p, "y\n"), nil
	})
	err := run(context.Background(), []string{"sync"}, in, true, &out)
	if err == nil || !strings.Contains(err.Error(), "changed while skilt was running") {
		t.Fatalf("got %v", err)
	}
	contains(t, e.read(e.skill()), "second edit")
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestSyncUnmanagedDirectory(t *testing.T) {
	e := newEnv(t)
	e.write(e.skill(), "from gh skill\n")
	contains(t, e.ok("", "status"), "unmanaged")
	e.fails("needs confirmation", "", "sync")
	e.ok("y\n", "sync")
	contains(t, e.ok("", "status"), "ok")
}

func TestSyncRemovesDroppedSkills(t *testing.T) {
	e := newEnv(t)
	e.ok("", "sync")
	other := filepath.Join(e.home, ".agents/skills/other/SKILL.md")
	e.write(other, "not skilt's\n")
	e.setCatalog("")
	contains(t, e.ok("", "status"), "not in the catalog")
	e.fails("needs confirmation", "", "sync")
	e.ok("n\n", "sync")
	e.read(e.skill())
	e.ok("y\n", "sync")
	if _, err := os.Stat(filepath.Dir(e.skill())); !os.IsNotExist(err) {
		t.Fatalf("still installed: %v", err)
	}
	e.read(other)
	if out := e.ok("", "status"); out != "" {
		t.Fatalf("got status %q", out)
	}
}

func TestSyncNeverTouchesSymlinks(t *testing.T) {
	e := newEnv(t)
	authored := filepath.Join(e.home, "authored")
	e.write(filepath.Join(authored, "SKILL.md"), "authored\n")
	link := filepath.Dir(e.skill())
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(authored, link); err != nil {
		t.Fatal(err)
	}
	e.fails("blocked", "", "sync", "--force")
	contains(t, e.read(e.skill()), "authored")
	if _, err := os.Readlink(link); err != nil {
		t.Fatal(err)
	}
}

func TestSyncRefusesSymlinkedDestination(t *testing.T) {
	e := newEnv(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(e.home, ".agents")); err != nil {
		t.Fatal(err)
	}
	e.fails("must be a real directory", "", "sync", "--force")
}

func TestSyncRejectsUnsafeUpstream(t *testing.T) {
	e := newEnv(t)
	if err := os.Symlink("/etc/hosts", filepath.Join(e.upstream, "skills/review/hosts")); err != nil {
		t.Fatal(err)
	}
	e.release("two", "v2.0.0")
	e.fails("symlink", "", "sync")
	if _, err := os.Stat(e.lock()); !os.IsNotExist(err) {
		t.Fatal("a failed sync wrote the lock")
	}
}

func TestInvalidInput(t *testing.T) {
	e := newEnv(t)
	e.fails("not in the catalog", "", "sync", "nope")
	e.fails("unknown command", "", "nope")
	e.fails("invalid usage", "", "status", "--force")
	for _, tc := range []struct{ skills, want string }{
		{`"../x": {"repository": "acme/skills", "path": "a"}`, "invalid skill name"},
		{`"x": {"repository": "--upload-pack=x/y", "path": "a"}`, "invalid repository"},
		{`"x": {"repository": "acme/skills", "path": "../a"}`, "invalid path"},
		{`"x": {"repository": "acme/skills", "path": "a", "ref": "-x"}`, "invalid ref"},
		{`"x": {"repository": "acme/skills", "path": "a", "extra": 1}`, "unknown field"},
		{`"x": {"repository": "acme/skills", "path": "skills/review"}`, "another name"},
		{`"review": {"repository": "acme/skills", "path": "gone"}`, "has no"},
		{`"review": {"repository": "acme/skills", "path": "skills/review", "ref": "gone"}`, "no tag or branch"},
	} {
		e.setCatalog(tc.skills)
		e.fails(tc.want, "", "sync")
	}
	e.write(filepath.Join(e.catalog, "catalog.json"), `{"schemaVersion": 2}`)
	e.fails(`missing "skills"`, "", "sync", "--force")
}

func TestPatchesAreNotSilentlyIgnored(t *testing.T) {
	e := newEnv(t)
	e.write(filepath.Join(e.catalog, "patches/review/0001-x.patch"), "")
	e.fails("not supported yet", "", "sync")
}
