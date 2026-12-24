# skilt

skilt (skill + quilt) installs agent skills into `~/.agents/skills`, pinned to exact upstream commits, with your own patches on top.

```sh
go install ./cmd/skilt
skilt sync --catalog ./catalog --dry-run
skilt sync --catalog ./catalog
skilt status --catalog ./catalog
```

`catalog/catalog.json` lists the skills and is edited by hand. `catalog/catalog.lock.json` records the commit, date and content digest of each one, and is written by `skilt sync`. Commit both.

Without `--catalog`, skilt uses `$SKILT_CATALOG`, then `~/.config/skilt`.

## Patching a skill

```sh
skilt patch unslop                                  # prints a directory to edit
skilt patch unslop --save DIR --title shorter-intro # saves the edits as a patch
skilt sync unslop
```

Patches are stored in `catalog/patches/<name>/` and apply in number order. If one does not apply, `sync` stops before changing anything.

`skilt diff NAME` shows edits made directly to an installed skill.

## Renaming a skill

The key in `catalog.json` is the installed name. If it differs from upstream, skilt rewrites `name:` in `SKILL.md`. Changing the key of an existing entry makes it a new skill: rename its patch directory too, and expect it to be locked again at the latest version.

## License

[MIT](LICENSE)
