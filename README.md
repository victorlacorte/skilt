# skilt

skilt (skill + quilt) installs agent skills into `~/.agents/skills`, pinned to
exact upstream commits. Local patches on top are planned.

```sh
go install ./cmd/skilt
skilt sync --catalog ./catalog --dry-run
skilt sync --catalog ./catalog
skilt status --catalog ./catalog
```

`catalog/catalog.json` lists the skills and is edited by hand.
`catalog/catalog.lock.json` records the commit, date and content digest of each
one, and is written by `skilt sync`. Commit both.

Without `--catalog`, skilt uses `$SKILT_CATALOG`, then `~/.config/skilt`.
