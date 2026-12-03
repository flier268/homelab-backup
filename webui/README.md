# webui

Files the `backupctl web serve` command serves, embedded into the binary
(`assets.go`, `WebUI`).

- `placeholder/` is committed: a page saying the build has no web UI, so
  Go builds and tests never need Node.
- `dist/` is the built web app (`pnpm run build` in `docs/` copies it here).
  It is not committed; release builds require it.
