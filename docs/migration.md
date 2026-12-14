# 版本升級、遷移與回滾指南（1.0 – 1.3 → 1.4）

本文件說明如何升級 `homelab-backup`、從 1.0–1.3 改版遷移過來的重點差異，以及必要時如何回到前一版或回滾至 1.2.1 以前版本。

## 日常升級（1.4.0 及之後）

已安裝 `1.4.0` 或更新版本時，可直接線上升級至 GitHub Releases 最新穩定版：

```bash
sudo backupctl upgrade
```

指令會讀取 Release 的 `VERSION`；若版本高於目前安裝版本，則下載對應架構的單檔執行檔，依 `SHA256SUMS` 校驗並驗證 `--version` 後執行其 `install` 原子切換 `current`。若已是最新版或 Release 較舊則不會降版。任一步驟失敗時暫存檔都會清除，現有安裝維持不變。

## 從 1.3.1 及更早版本升級至 1.4+

**1.3.1 及更早版本的 `backupctl upgrade` 無法直接升級至此版本**（舊版 `upgrade` 尋找的是已移除的 release `.tar.gz` 壓縮檔）。

請先依主 README 的[全新安裝](../README.md#1-下載驗證並安裝)步驟下載對應架構的靜態執行檔與 `SHA256SUMS`，校驗後手動執行一次安裝：

```bash
sudo ./backupctl-linux-amd64 install   # aarch64 請改用 backupctl-linux-arm64
```

既有的 `/etc/homelab-backup`、`/etc/homelab-backup-web`、`/var/lib/homelab-backup` state、Restic repository 與 systemd timers 都會沿用；若 `homelab-backup-web.service` 原本在執行，安裝器會自動重啟至新版本。之後的版本即可直接使用 `sudo backupctl upgrade`。

## 升級至 1.4.6：`compose.env_file` 必須為 `0600`

1.4.6 起要求服務 `backup.yaml` 的 `compose.env_file` 為 root-only `0600`，與 `repository_env_file` 相同。既有 env 檔若為 `0644` 等 group／other 可讀的權限，升級後該服務的備份、`validate` 與網頁 Compose 讀取都會失敗。升級後請執行 `sudo backupctl validate` 找出受影響的服務，再逐一修正：

```bash
sudo chmod 600 -- /srv/服務目錄/compose.env
```

還原不受此限制，也不會更改 env 檔權限；還原舊快照後若 env 檔不是 `0600`，會印出警告，請依提示修正，否則下次備份會失敗。

## 1.0 – 1.3 改版重點與遷移對照

若你的環境是從 1.0（Python 版本）一路升級或對照舊手冊操作，請注意以下變更：

### 1. 架構與安裝方式（1.1 / 1.2 / 1.4）

- **單一靜態 Go 執行檔**：已全面取代 1.0 的 Python 程式與 `install.sh`、`backup-configs.sh`、`restore-configs.sh`、`config-ops-runtime.sh`。主機不再需要 Python 或虛擬環境。
- **發行格式（1.4）**：Release 不再發布 `.tar.gz`，改為直接提供自帶 Web UI 與 units 的單檔執行檔 `backupctl-linux-amd64` / `backupctl-linux-arm64`。
- **安裝、解除安裝與設定封存子指令**：改為 `sudo ./backupctl-linux-<arch> install`、`sudo backupctl uninstall [--purge]`、`sudo backupctl config export` 與 `sudo backupctl config import`。

### 2. 離線手冊移除，改為內建 Web UI（1.3）

- 1.0 的離線 `GUIDE.html` 已移除，改為內建網頁介面（`sudo backupctl web passwd`、`sudo systemctl enable --now homelab-backup-web.service`、`sudo backupctl web url`），內含儀表板、快照與還原管理、排程編輯器、儲存／rclone 精靈、設定檔編輯器、2FA／Passkey 與部署指南。
- 舊指令 `backupctl docs` 目前會印出棄用警告並改執行 `backupctl web url`。

### 3. CLI 指令改名對照表（1.3）

1.3 起指令依操作對象重新分組（執行 `backupctl --help` 查看全部）。舊名稱在 **1.5** 前仍可使用，執行時會先印一行 `WARNING:` 指出新名稱再代為執行：

| 舊名稱（1.2 及更早） | 新名稱（1.3+） |
|---|---|
| `list` | `services` |
| `init` | `repo init` |
| `repo-test` | `repo test` |
| `check` | `repo check` |
| `maintenance` | `repo maintain` |
| `unlock` | `repo unlock` |
| `delete-snapshot` | `snapshots delete` |
| `apply` | `restore apply` |
| `cleanup-restores` | `restore clean` |
| `config backup` | `config export` |
| `config restore` | `config import` |
| `docs` | `web url` |

> [!NOTE]
> 若服務 ID 剛好是 `delete`、`apply`、`clean` 或 `install-manifest`，在 `snapshots delete`、`restore apply`、`restore clean`、`restore install-manifest` 會被視為子指令；請改用 `--` 分隔，例如 `backupctl snapshots -- delete` 或 `backupctl restore -- apply`。

### 4. 設定檔與相容欄位清理

- **全域 `config.yaml`（1.3+）**：不再綁定 rclone / OneDrive，可直接使用任何 restic backend；現在僅 `host_id` 與 `repository` 為必填，其餘工作目錄與 `password_file` 等欄位省略時採用預設值，`rclone_config` 改為選填，新增 `repository_env_file` 與 `docker_command`。
- **已退場但目前仍容忍的欄位**：舊版設定若殘留下列欄位，新版載入時會印出警告並忽略，建議從 YAML 移除：
  - `config.yaml` 頂層的 `trusted_data_roots`
  - `config.yaml` 的 `alert.renotify_after`
  - `backup.yaml` 的 `create_snapshot_if_unchanged`

### 5. Systemd units、排程與告警變更（1.0.x – 1.3）

- 單次備份完成後不再執行 `forget`／`prune`，保留策略統一交由每週 `homelab-backup-maintenance.timer`（`backupctl repo maintain`）。
- `restic check` 拆分為獨立的 `homelab-backup-check.service` / `.timer`；另有每 6 小時執行的 `homelab-backup-status.timer`（`backupctl status --notify`）及失敗即時通知的 `homelab-backup-notify@.service`。
- 告警移除本機節流狀態，改為無狀態的 healthchecks ping（僅支援 `https://hc-ping.com/<uuid>` 或路徑含 `/ping/` 的自架服務）。

### 6. 新功能摘要（1.0.9 – 1.4.0）

- **跨發行版套件安裝（1.4）**：安裝器除 `apt-get` 外，也支援 `dnf`、`zypper`、`pacman`。
- **容器引擎擴充（1.4）**：透過 `config.yaml` 的 `docker_command` 支援 Snap Docker（`/snap/bin/docker`）與 rootful Podman（`podman`）。
- **純檔案模式（1.0.9）**：新增 `consistency.mode: files`，不需 Docker 即可備份主機檔案，並支援 `actions.backup` / `actions.restore` 統一五階段生命週期與 `skip_if_not_running`。
- **跨主機還原（1.4）**：`snapshots --from-host OLD` 與 `restore SERVICE --from-host OLD` 可讀取與還原其他主機寫入的快照。
- **免設定單檔加密備份（1.4）**：新增 `backupctl archive create/extract/list`，不需安裝或設定檔即可製作 `age` 加密的 `tar.gz` 備份。

## 回到前一版與回滾指南

`backupctl upgrade` 不會降版。若需要回到安裝器保留的前一個 release，可直接使用 `previous` 目錄中的執行檔重新安裝：

```bash
sudo /usr/local/lib/homelab-backup/previous/backupctl install
```

回到尚未支援 webhook 通知的版本（1.4.2 及更早）前，請先從 `config.yaml` 移除 `alert.webhooks`；舊版會把它視為不支援的 `alert` 欄位而拒絕整份設定，所有指令都會失敗。

### 回滾至 1.2.1 或更早版本前的檢查

從含網頁介面與任意 repository 支援的版本（1.3.0+）回到 **1.2.1 或更早版本**前，請務必完成下列三項檢查：

1. **補回 `config.yaml` 的完整欄位**：1.3.0+ 只要求 `host_id` 與 `repository`，其餘路徑使用預設值；舊版要求每個路徑欄位都寫明，且必須有 `rclone_config`、不認得 `repository_env_file`（與 1.4 的 `docker_command`）。回滾前請對照 [config.yaml.example](../config.yaml.example) 把省略的預設路徑補回，否則舊版的 `validate` 與備份會拒絕設定。非 rclone 的 repository（本機磁碟、sftp、rest-server、S3 等）在 1.2.x 無法使用。
2. **檢查設定封存（`config export`）相容性**：沒有 `rclone.conf` 或含有 `repository.env` 的封存，舊版 `config import` 會在事前檢查直接失敗而不會改動系統；請保留舊版相容的設定檔，或在回滾後以舊版重新執行 `config export`。
3. **先停用網頁介面服務**：1.2.1 及更早版本沒有 `backupctl web` 指令，回滾前先停用服務：

   ```bash
   sudo systemctl disable --now homelab-backup-web.service
   ```

   `/etc/homelab-backup-web/`（網頁設定、密碼與 2FA/Passkey）不會被移除，未來再次升級時可直接沿用。
