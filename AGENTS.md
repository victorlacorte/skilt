# skilt

skilt pins upstream repositories, applies patches and renames skills. Prefer
removing code to adding options. Planned work and design decisions are in GitHub
issues; read a leaf's parent before starting it.

## Rules

- Use only the Go standard library. Ask before adding a dependency.
- Run Git through `internal/git`: `Run` to reach remotes with the user's
  credentials, `Isolated` when the result must not depend on user configuration.
- Work out and validate every change before writing. A failed command leaves the
  lockfile and installed skills as they were.
- Never replace or remove a symlink in the skills directory.

## Testing

- Never run a writing command against the real `~/.agents/skills`. Use
  `--dry-run`, or build the binary and run it with a temporary `HOME`.
- Test behavior through `run()` in `cmd/skilt`, with local Git repositories as
  upstreams. Tests must not use the network.
- Before finishing: `gofmt -l .`, `go vet ./...` and `go test -race ./...`.
