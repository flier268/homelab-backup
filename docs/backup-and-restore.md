# 備份、還原、維運與災難復原

本文件說明日常備份、快照管理、資料還原、自動化排程與告警、repository 搬移、災難復原、安裝器內部行為及解除安裝。

## 手動備份與空間保護

```bash
sudo backupctl backup minecraft
sudo backupctl backup advent-of-ascension-plus-2026
sudo backupctl backup   # 備份全部啟用中的服務
```

- **交易邊界與 staging**：備份以單份 manifest 為邊界，所有來源 staging 完成後才提交 Restic snapshot。任一來源失敗即跳過整份 manifest 並清除半成品 staging，不會產生部分備份；成功提交後立即清除 staging，不在本機保留完整副本。批次備份會隔離單一服務錯誤，最後統一列出失敗摘要並回傳非零結束碼。
- **空間保護**：來源靜止後程式會保守估算 path 與 Docker volume 的 staging 大小，並要求 `staging_root` 所在 filesystem 至少保留 **1 GiB** 可用空間。空間不足時預設中止；只有人工執行時可明確放行，排程 `run-due` 不會自動略過保護：

  ```bash
  sudo backupctl backup minecraft --allow-low-space
  ```

## 快照查詢與刪除

```bash
sudo backupctl snapshots
sudo backupctl snapshots minecraft                 # 顯示單一服務快照與唯讀 retention preview
sudo backupctl snapshots --from-host OLD           # 查詢其他主機 (OLD 為舊 host_id) 寫入的快照
sudo backupctl snapshots --missing-manifest        # 只列出 services_root 下沒有 backup.yaml 的服務快照（可加 --from-host OLD）
sudo backupctl snapshots delete minecraft 01234567 --prune --yes
```

Web UI 的「快照」頁使用 `--no-lock` 直接查詢 repository，備份進行中也能瀏覽。本機 `backup.yaml` 遺失（或新主機尚未安裝）的服務快照同樣會列出，並標示「缺少 backup.yaml」；勾選「只顯示缺少 backup.yaml」即可只看這些快照，服務篩選也會列出只存在於 repository 的服務。這些快照仍可「下載還原」，每份快照都保存了當時的 `_meta/backup.yaml`，再依下方「兩階段全新重建」審核、安裝後套用。

## 還原流程

### 現有部署還原

已有受保護的本機 `backup.yaml` 時，執行不帶服務參數的 `restore` 會開啟互動式選單（所有 repository 服務預設全選）：

```bash
sudo backupctl restore --apply --start
```

非互動式批次還原或指定歷史 snapshot（指定 `--snapshot` 時僅限單一服務）：

```bash
sudo backupctl restore --all --restore-manifest --apply --start --yes
sudo backupctl restore minecraft --snapshot 01234567 --apply --yes
```

- **安全政策**：只要 stdin 不是 TTY，所有 `restore`（包含僅下載、不加 `--apply`）都必須明確指定 `--yes`。
- **空間與計畫檢查**：下載前會依 `restore-size` 估算大小並檢查 `restore_root` 是否保留至少 1 GiB 可用空間（空間不足需另外指定 `--allow-low-space`）。還原前會列出完整 plan（path target、Docker volume 及 existing／rebuild 模式）；`--yes` 只確認執行，不會授權新路徑或略過空間保護。
- **本機授權優先**：現有部署必須通過本機 manifest 交叉驗證，snapshot 內的 manifest 不能單獨改寫目標路徑或取得 root 寫入授權。部分 target 存在、部分不存在的「混合狀態」一律拒絕。

### 兩階段全新重建

全新主機或全新服務（目標路徑與 volume 尚不存在）必須使用兩階段流程：先只下載、審核 `_meta/backup.yaml`，再以 root-only 權限安裝到 `services_root` 下預定的服務目錄，最後套用。僅下載不需要本機 `backup.yaml`，`services_root` 尚未建立時也能下載：

```bash
sudo backupctl restore minecraft

sudo less /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml   # 審核內容
sudo backupctl restore install-manifest minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID --yes

sudo backupctl validate
sudo backupctl restore apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes
```

`restore install-manifest` 依快照 inventory 記錄的服務目錄，把 `_meta/backup.yaml` 以 root、`0600` 安裝到 `services_root` 下（缺少的目錄以 `0700` 建立）。服務已有本機 `backup.yaml`、或目標位置已有檔案時一律拒絕，不會覆寫。加上 `--sha256 HEX` 時，檔案內容與審核時的 SHA-256 不同就拒絕安裝。

Web UI 的「還原」頁也提供同樣的步驟：本機沒有 `backup.yaml` 的服務會標示「缺少 backup.yaml」，按「審核 backup.yaml」會顯示快照裡的完整內容、安裝位置與 SHA-256；勾選已檢查內容並再次確認身分、輸入服務名稱後，網頁會以審核時的 SHA-256 執行 `restore install-manifest`，安裝完成即可按「套用」。

還原其他主機（`OLD`）的快照時，先以 `--from-host OLD` 下載：

```bash
sudo backupctl snapshots --from-host OLD
sudo backupctl restore SERVICE --from-host OLD --yes
```

套用時會保留原有權限與數字 UID／GID，不會依新主機帳號重新對應。

### Restore actions 與 Compose volume

- **Actions 執行順序**：只有實際執行 `restore --apply` 或 `backupctl restore apply` 會執行 `actions.restore`；只下載不執行。固定順序為：`before → 還原資料 → after → finally → 恢復服務 → on_success`；失敗則於 `finally` 後執行 `on_failure`，再停止 action 額外啟動的容器並完成 rollback 或服務狀態協調。資料寫回後若 required action 失敗，Compose 應用維持停止，避免以半還原狀態接受寫入。
- **Compose volume 重建**：若 `_meta/inventory.json` 有 `present: true` 的 Compose volume，請先核對 `actual_name` 與還原的 Compose 設定。套用時會先發布已驗證的 Compose files，再透過 `docker compose config --format json` 解析實際名稱、driver、`driver_opts` 與 labels，僅以 `docker volume create` 建立所需 named volume 並補上 Compose identity 與操作 ownership labels，驗證與 snapshot inventory 一致後才寫入資料（此階段不建立 image、container 或 network）。
- **External volume 限制**：`external: true` 的 volume 不由 Compose 建立，且無法納入 rebuild 安全 rollback，不支援由此流程直接覆寫；請視為獨立管理的 exact `name` 來源，自行審核還原與失敗復原方式。

### 清理已下載還原

`restore --apply` 成功後會自動清除該次下載暫存；單純下載或套用失敗時會保留於 `restore_root`，檢查完畢後可手動清除：

```bash
sudo backupctl restore clean minecraft/20260717-120000-000000001 --yes
sudo backupctl restore clean --all --yes
```

## 搬移或共用 repository

- **搬移本機 repository**：先暫停使用它的備份與維護作業，將整個 repository 目錄以 `tar` 打包、複製至新位置並解開；更新 `config.yaml` 的 `repository` 路徑，沿用原 Restic 密碼。只有在確認沒有其他程序存取且殘留舊鎖時，才執行 `sudo backupctl repo unlock`。
- **多主機共用儲存**：多台主機可共用同一個雲端空間或 NAS，但應各自使用獨立的 Restic repository 與 `host_id`（例如 `/mnt/backup/restic/server-a` 與 `/mnt/backup/restic/server-b`），隔離 lock、prune、check 與故障範圍。若要從同一 repository 還原另一台主機的快照，使用 `--from-host OLD`。

## 自動排程、告警與維護

安裝器提供四個 systemd timer 與一個失敗通知模板：

| Unit | 頻率／用途 |
|---|---|
| `homelab-backup.timer` | 每 5 分鐘執行 `backupctl run-due`，掃描並依序備份到期服務 |
| `homelab-backup-maintenance.timer` | 每週執行 `backupctl repo maintain`（依各服務 `retention` 執行 `forget` 並 `prune`） |
| `homelab-backup-check.timer` | 每週執行 `backupctl repo check`（依 `check.read_data_subset` 抽樣檢查完整性） |
| `homelab-backup-status.timer` | 每 6 小時執行 `backupctl status --notify`，檢查服務逾期與全域鎖卡住 |
| `homelab-backup-notify@.service` | `OnFailure=` 失敗即時觸發，於 journal 記錄 `ALERT:` 並發送 healthchecks `/fail` |

啟用所有 timers 與常用維運指令：

```bash
sudo systemctl enable --now homelab-backup.timer
sudo systemctl enable --now homelab-backup-maintenance.timer
sudo systemctl enable --now homelab-backup-check.timer
sudo systemctl enable --now homelab-backup-status.timer

sudo backupctl status
sudo backupctl repo maintain --dry-run
sudo backupctl repo maintain
sudo backupctl repo check
sudo backupctl repo unlock          # 僅於確認無其他 restic 程序執行時清除過期 restic lock
```

### Healthchecks 無狀態告警機制

告警僅支援 healthchecks ping URL（`https://hc-ping.com/<uuid>` 或路徑含 `/ping/` 的自架服務），寫入 `alert.notify_url_file` 指向的檔案（root-owned `0600`、`https://`），可在網頁「通知」頁填寫網址、測試並儲存，檔案會自動建立；在 healthchecks 端建議將 period 設為 `6h`、grace 設為至少 `1h`。

- `status --notify`（不等待全域鎖）是唯一會送出成功 ping 的指令，僅在一切正常時送出；若服務太久無成功備份（超過 `alert.max_success_age` 與「兩個排程週期 + 1 小時」之較大值）、全域鎖持有超過 `alert.max_lock_age`（預設 `13h`）、`status` 出錯、排程服務上次備份失敗或相關 systemd unit 仍處於 failed 狀態，則改送 `/fail` 並附上問題摘要。
- 任一排程 service 失敗會即時觸發 `homelab-backup-notify@`，於 journal 記錄 `ALERT:` 並將 unit 名稱、結果與最後 30 行 journal 送至 `/fail`。
- 問題排除後，可等待下一次 status timer 或手動執行 `sudo systemctl start homelab-backup-status.service` 送出恢復 ping。未設定 URL 或格式無效時會印出 `WARNING:` 並略過外部通知，本機 journal `ALERT:` 與結束碼（逾期／卡鎖回傳 `2`）維持不變。

### Webhook 事件通知

除了 healthchecks，也可以在 `alert.webhooks` 設定多個 webhook（Discord、Slack／Mattermost、Microsoft Teams、Telegram、ntfy、Gotify 或通用 JSON），每個 webhook 依 `min_level` 與 `events` 篩選備份成功／失敗、維護、檢查、狀態檢查與 systemd 單元失敗等事件。設定方式、事件清單與等級見[設定參考](configuration.md#webhook-事件通知alertwebhooks)。

```bash
sudo backupctl notify test              # 傳送測試通知到所有 webhook
sudo backupctl notify test ops-discord  # 只測試一個
```

`notify-failure` 只要 healthchecks 或任一 webhook 送達即視為已通知；兩者都未送達才會印出 `WARNING: failure notification was not delivered`。

## 災難復原必要設定與全毀重建

### 加密備份設定（`config export` / `config import`）

封存內容包含 `restic-password`、`config.yaml`，以及存在時的 `rclone/rclone.conf` 與 `repository.env`。還原會整個替換 `/etc/homelab-backup`。詳細限制見 [configs/README.md](../configs/README.md)。

- 在保存封存的目錄執行（若為 private Git repository 工作目錄，會建立並提交 `configs/homelab-backup-configs.zip.age`；否則在目前目錄產生 `homelab-backup-configs-YYYYMMDD-HHMMSS.zip.age`）：

  ```bash
  sudo backupctl config export
  ```

- 從預設加密檔放回系統（非互動執行須加 `--yes`）：

  ```bash
  sudo backupctl config import
  sudo backupctl config import --yes /safe/path/configs.zip.age
  ```

- 更換加密金鑰（輸入舊 SSH 私鑰解密驗證後，貼入新 `ssh-ed25519` 或 `ssh-rsa` 公鑰重新加密並原子替換）：

  ```bash
  sudo backupctl config export --rotate configs/homelab-backup-configs.zip.age
  ```

此指令僅允許 root 執行，會先確認 `/run` 位於 tmpfs 才建立明文暫存目錄，並透過 `runuser` 以輸出使用者身分讀取或發布密文（發布狀態不確定時 exit code 為 `75`）。私鑰直接透過標準輸入傳給 `age`，不寫入參數、環境變數或一般磁碟。

### 主機全毀後的最短重建流程

1. 依主 README 的[全新安裝](../README.md#全新安裝)下載、校驗並安裝 `backupctl` 執行檔。
2. 取得 `homelab-backup-configs.zip.age` 與保存於 Bitwarden 或離線媒體的 SSH 私鑰，執行 `sudo backupctl config import`。
3. 測試連線並檢查現有快照（**連回既有 repository 時切勿執行 `backupctl repo init`**）：

   ```bash
   sudo backupctl repo test
   sudo backupctl snapshots
   sudo backupctl snapshots --missing-manifest   # 列出還沒有本機 backup.yaml、需要從快照重建的服務
   ```

4. 依上方「兩階段全新重建」流程下載所有服務（`sudo backupctl restore --all`），逐一審核 `_meta/backup.yaml` 並以 `backupctl restore install-manifest` 安裝至 `services_root`（或在 Web UI 的「還原」頁「審核 backup.yaml」），執行 `sudo backupctl validate` 後以 `backupctl restore apply ... --start --yes` 套用。
5. 檢查 `docker ps`、`docker compose ps` 與服務 log 確認正常後，再啟用四個 systemd timers。

## 安裝器內部運作與解除安裝

### `backupctl install` 步驟

Release 附有 `backupctl-linux-amd64`、`backupctl-linux-arm64`、`SHA256SUMS` 與 `VERSION`。每個靜態執行檔即為完整安裝器，執行 `sudo ./backupctl-linux-<arch> install` 會：

1. 確認 `systemctl` 可用，依序偵測 `apt-get`、`dnf`、`zypper`、`pacman` 安裝缺少的必需工具（`rsync`、`restic`）與建議工具（`rclone`、`age`、`btrfs`、`findmnt`、`runuser` 及 `ca-certificates`）。
2. 在 `/usr/local/lib/homelab-backup/releases/release.XXXXXX` 建立新 release 目錄，寫入自身執行檔並驗證 `--version`、建立 `.lease`、嵌入 `Dockerfile.volume-rsync` 與 per-release `volume-helper-image` tag；容器引擎可用時立即建置並測試 helper image（失敗則於首次使用具名 volume 時重試）。
3. 建立 `/etc/homelab-backup`、`/var/lib/homelab-backup/*`、`/var/cache/homelab-backup/restic`、`/run/homelab-backup` 與 `/srv/stacks`、`/srv/data` 目錄，產生 `restic-password`（若尚不存在），若尚無 `/etc/homelab-backup/config.yaml` 則寫入內嵌的範例設定。
4. 先更新 systemd units，再將 `/usr/local/sbin/backupctl` 原子更新指向新 release binary，最後原子切換 `current`（舊 release 成為 `previous`），若 `homelab-backup-web.service` 執行中則嘗試重啟至新版本。
5. 清除既非 `current` 也非 `previous`、且無程序持有 `.lease` shared `flock` 的舊 release 與對應 helper image。

執行中的 `backupctl` 會以 `.lease` 的 shared `flock` 鎖定自身 release 與 helper image tag，升級或 `docker image prune -a` 後若 helper image 遺失會自動依內附 Dockerfile 重建，進行中的作業不受影響。

### `backupctl uninstall`

```bash
sudo backupctl uninstall          # 保留設定、密碼、state 與 cache
sudo backupctl uninstall --purge  # 連同本機設定、網頁設定與作業資料一併清除
```

- 預設停止並停用全部 timers 與網頁服務、移除 systemd units、`/usr/local/sbin/backupctl`、所有已安裝 releases 與 helper images，但保留 `/etc/homelab-backup`、`/etc/homelab-backup-web`、`/var/lib/homelab-backup` 與 `/var/cache/homelab-backup`，方便稍後重新安裝。
- `--purge` 會額外清除上述四個本機目錄。
- 兩種模式都不會移除共用系統套件、遠端 Restic repository，也不會刪除 `/srv/stacks` 或 `/srv/data`。若仍有手動 `backupctl` 或 Web UI 任務持有 release lease，解除安裝會拒絕並列出仍在執行中的任務 unit 名稱。
