# Web UI

## 安裝與首次設定

請依主 README 的[全新安裝](../README.md#全新安裝)完成部署：

1. 下載對應架構的 Release 執行檔，校驗 SHA-256 後執行安裝。Release 已內建 Web UI。
2. 設定管理員密碼，啟動 `homelab-backup-web.service`，再開啟網頁。
3. 在首次設定中設定備份目的地和服務 cron，完成第一次備份後啟用備份 timer。

主 README 包含各步驟的指令、遠端連線方式與權限設定。

## 開發與建置

Files the `backupctl web serve` command serves, embedded into the binary
(`assets.go`, `WebUI`).

- `placeholder/` is committed: a page saying the build has no web UI, so
  Go builds and tests never need Node.
- `dist/` is the built web app (`pnpm run build` in `web/` copies it here
  with `web/scripts/copy-to-webui.mjs`). It is not committed; release
  builds require it.

### Running the web app locally

```bash
cd web
pnpm install --frozen-lockfile
pnpm run dev
```

Run `pnpm run check` in `web/` for type checks, tests and a production build.
To build a Linux binary with the web app embedded, run `pnpm run build`
in `web/`, then run `scripts/go-test.sh build` from the repository root.
The binaries are written to `dist/` and can be installed on the target host
with `sudo dist/backupctl-linux-<arch> install` (choose `amd64` or `arm64`).

`pnpm run dev` in `web/` serves the app on `http://localhost:5173` and
proxies `/api` to a running `backupctl web serve` (default
`http://127.0.0.1:8765`; set `HB_API` to point elsewhere). The proxy keeps
the browser's Host header, and the server refuses unknown hosts (421), so
add the dev server to `/etc/homelab-backup-web/web.yaml` on the machine
running the server:

```yaml
trusted_hosts: [localhost:5173]
```

The backend only runs on Linux; on another OS run it in a Linux container
or VM and forward its port, e.g. `ssh -L 8765:127.0.0.1:8765 host`.

`scripts/dev-backend.sh` does this in a throwaway Docker container: it
copies `dist/backupctl-linux-amd64` in (on macOS build it with
`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/backupctl-linux-amd64 ./cmd/backupctl`,
or `scripts/go-test.sh build`), sets up restic, a local repository, a demo
service and the password `dev password 123`, and runs the server with
`--task-backend=child` on `127.0.0.1:8765` of the Docker host. Ctrl-C
removes the container. With `HB_DEV_DLV` set to a linux/amd64 Delve it runs
the server under Delve on port 2345 (use a binary built with
`-gcflags='all=-N -l'`). For a Docker host reached over SSH,
`scripts/dev-tunnel.sh` forwards both ports.

VS Code (`.vscode/`): the task "dev: backend + web dev server" starts the
tunnel, the backend and Vite; the launch configuration "full stack: debug
backend + Chrome" debugs the Go server and the web app together. Go tests
only run on Linux, so on macOS the editor type-checks as `GOOS=linux` and
the "go: test" tasks run them in Docker.
