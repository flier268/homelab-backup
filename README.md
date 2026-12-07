<p align="center"><img src="web/public/favicon.svg" alt="" width="96" height="96"></p>

# Homelab Backup

適用於 Linux 主機與容器服務（Docker Compose、rootful Podman 與純檔案 `files` 模式）的 Restic 備份工具，內建網頁管理介面並支援任何 restic repository，同時提供免設定的單檔加密備份（`archive`）。

- **任何 restic backend**：支援本機磁碟、NAS 掛載、SFTP、rest-server、S3 相容儲存、B2 或任何 rclone remote（例如 OneDrive）。
- **宣告式與安全隔離**：遞迴掃描 `/srv/stacks/**/backup.yaml`（巢狀目錄分類不等於服務 ID）；受保護 manifest 精確授權任意深層路徑與具名 volume，中間 symlink 不被跟隨、leaf symlink 只備份連結本身。`backup.yaml` 自動保存於每份快照的 `_meta/backup.yaml`。
- **六種一致性與交易邊界**：支援 `stop`、`hooks`、`external`、`live`、`snapshot`（Btrfs）與 `files` 模式，以及五階段 backup／restore actions。備份以單份 manifest 為邊界，staging 完成才提交快照、失敗即清除半成品，成功後立即清理 staging；批次作業隔離單一服務錯誤。
- **自動化與無狀態告警**：systemd timer 每 5 分鐘掃描到期服務，另有每週 maintenance／check 與每 6 小時 status timer；失敗或逾期記錄 `ALERT` 並透過 healthchecks ping 通知；另可設定多個 webhook（Discord、Slack、Microsoft Teams、Telegram、ntfy、Gotify、通用 JSON、CloudEvents，或自訂格式範本），依等級與事件篩選通知。
- **內建 Web UI**：提供儀表板、快照、還原、任務、排程、儲存／rclone 精靈、設定編輯器、首次設定精靈、稽核紀錄，以及 TOTP 兩步驟驗證與 Passkey 登入。
- **安全還原與重建**：現有部署交叉驗證本機 manifest 後覆寫；全新重建先下載審核 `_meta/backup.yaml` 再由本機授權套用，混合狀態一律拒絕。

## 全新安裝

主機需為使用 systemd 的 Linux 並具備 `sudo` 權限。安裝器依序偵測 `apt-get`、`dnf`、`zypper`、`pacman`，補裝必需工具（`rsync`、`restic`）與建議工具（`rclone`、`age`、`btrfs`、`findmnt`、`runuser`、`ca-certificates`）；所有工具已在 `PATH` 上時會略過套件安裝。若套件庫缺套件，可啟用對應套件庫（如 RHEL 系列的 EPEL）；`pacman` 資料庫過舊請先執行 `sudo pacman -Syu`。

純檔案備份（`files` 模式）不需容器引擎。Compose／volume 模式需本機 rootful Docker 或 Podman；`config.yaml` 的 `docker_command` 預設為 `docker`，也可設為 `/snap/bin/docker` 或 `podman`（Podman Compose 需選用 Docker Compose provider）。

### 1. 下載、驗證並安裝

[GitHub Releases](https://github.com/flier268/homelab-backup/releases/latest) 的 `backupctl-linux-amd64` 與 `backupctl-linux-arm64` 為靜態單檔執行檔，各自即為完整安裝器，已內建 Web UI、systemd units、設定範例與 helper Dockerfile。執行下列指令依架構下載並校驗安裝（若缺 `curl` 請先安裝）：

```bash
(
  set -eu
  case "$(uname -m)" in
    x86_64) asset=backupctl-linux-amd64 ;;
    aarch64) asset=backupctl-linux-arm64 ;;
    *) echo '此 Release 僅支援 x86_64 與 aarch64' >&2; exit 1 ;;
  esac

  download_dir="$(mktemp -d)"
  trap 'rm -rf -- "$download_dir"' EXIT
  cd "$download_dir"
  release=https://github.com/flier268/homelab-backup/releases/latest/download
  curl -fLO "$release/$asset"
  curl -fLO "$release/SHA256SUMS"
  sha256sum --check --ignore-missing SHA256SUMS
  chmod 0755 "$asset"
  sudo "./$asset" install
)
```

安裝器會將 `backupctl` 安裝至 `/usr/local/sbin/backupctl`（若中途斷電請重跑此步驟）。安裝器詳細動作見[備份、還原、維運與災難復原](docs/backup-and-restore.md#安裝器內部運作與解除安裝)。

### 2. 啟動並開啟網頁

設定至少 12 個字元的管理員密碼，啟動網頁服務並查看網址：

```bash
sudo backupctl web passwd
sudo systemctl enable --now homelab-backup-web.service
sudo backupctl web url
```

預設僅監聽 `127.0.0.1:8765`。從另一台電腦連線請建立 SSH tunnel 後開啟 <http://localhost:8765/>：

```bash
ssh -N -L 8765:127.0.0.1:8765 使用者@備份主機
```

反向代理、TLS、`/etc/homelab-backup-web/web.yaml` 與兩步驟驗證／Passkey 設定見[網頁介面與安全說明](docs/web-ui.md)。

### 3. 透過網頁完成首次設定

1. 登入後在「儀表板」點「開始首次設定」，填入 `host_id` 與備份目的地、設定 Restic 密碼與憑證並測試連線；新 repository 才需初始化，接回既有 repository 請沿用原密碼。
2. 在主機準備服務目錄（預設掃描 `/srv/stacks`；自訂位置請在 `config.yaml` 設 `services_root`）：

   ```bash
   sudo install -d -o root -g root -m 0700 /srv/stacks /srv/stacks/minecraft
   ```

   專供 root 存取的控制目錄用 `0700`，`backup.yaml` 與秘密檔案用 `root:root`、`0600`；既有容器資料保留原本的 UID/GID 與權限，勿遞迴更改。
3. 在「設定編輯器」選擇服務目錄的「`backup.yaml（新建）`」，填寫服務 ID、來源、一致性策略與保留規則，啟用排程並填入 cron（如 `0 3 * * *`），按「儲存到伺服器」。之後可在「排程」頁調整 cron 並預覽執行時間。
4. 回到首次設定按「立即備份」，完成後可在「快照」頁使用「下載還原」檢查資料。
5. 按「啟用排程」啟用 `homelab-backup.timer`；維護、檢查與狀態告警 timers 可在儀表板啟用。

最後建議依下方[災難復原速查](#災難復原速查)匯出加密的設定封存。

### 使用 CLI 完成設定

1. `backupctl install` 若發現尚未建立全域設定，已將範例寫入 `/etc/homelab-backup/config.yaml`（各欄位預設值與說明見 [config.yaml.example](config.yaml.example) 與[設定與安全邊界](docs/configuration.md)）。直接編輯它設定 `host_id`、`repository` 與憑證，並在服務目錄建立 `backup.yaml`。
2. 執行 `sudo backupctl validate` 與 `sudo backupctl repo test`；確認是新 repository 且測試回傳 exit `10` 再執行 `sudo backupctl repo init`。
3. 執行 `sudo backupctl backup minecraft`（換成實際服務 ID）確認備份與還原正常。
4. 執行 `sudo systemctl enable --now homelab-backup.timer` 啟用自動排程。

## 單檔加密備份

下載對應架構的 `backupctl` 後，可免安裝、免設定檔（也不強制要求 root）直接建立、查看與解開標準 `age` + `tar.gz` 備份。若需讀取受保護檔案或還原原始 UID／GID 與裝置檔，請搭配 `sudo`：

```bash
sudo ./backupctl archive create /mnt/photos /home/me/notes.txt -o photos.tar.gz.age
sudo ./backupctl archive extract photos.tar.gz.age --to /tmp/out
./backupctl archive list photos.tar.gz.age
```

建立時需輸入兩次相同通關密語，查看與解開輸入一次；輸出須為新檔名，解開目錄須為新目錄或空目錄。絕對路徑會移除開頭 `/`。若還原主機只有 `age` 與 GNU `tar`（如需還原 POSIX ACL 等延伸屬性請加 `--xattrs-include='*'`）：

```bash
age -d photos.tar.gz.age | tar --xattrs -xzpf -
```

## 災難復原速查

重要材料：最新 `backupctl` 執行檔、加密設定封存 `homelab-backup-configs.zip.age`、對應 SSH 私鑰（另存於 Bitwarden 或離線媒體）與 Restic repository。主機無法開啟網頁時可依下列指令直接復原（完整細節見[備份、還原、維運與災難復原](docs/backup-and-restore.md#災難復原必要設定與全毀重建)與 [configs/README.md](configs/README.md)）：

```bash
# 在保存封存的目錄匯出（Git 模式提交 configs/homelab-backup-configs.zip.age；非 Git 產生帶時間戳檔案）
sudo backupctl config export
sudo backupctl config export --rotate configs/homelab-backup-configs.zip.age   # 更換公私鑰

# 新主機安裝 backupctl 後匯入設定（非互動加 --yes；將整個替換 /etc/homelab-backup）
sudo backupctl config import
sudo backupctl repo test && sudo backupctl snapshots   # 接回既有 repository 切勿執行 repo init
```

還原其他主機（`OLD` 為舊主機 `host_id`）的快照與兩階段全新重建：

```bash
sudo backupctl snapshots --from-host OLD
sudo backupctl restore minecraft --from-host OLD --yes   # 僅下載（或用 --all 下載全部）

# 審核 _meta/backup.yaml 後安裝為受保護的本機 manifest，驗證後套用
sudo install -d -o root -g root -m 0700 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml
sudo backupctl validate
sudo backupctl restore apply minecraft /var/lib/homelab-backup/restores/minecraft/RESTORE_ID --start --yes
```

## 升級與解除安裝

- **日常升級（1.4.0+）**：`sudo backupctl upgrade`（讀取 `VERSION`，依 `SHA256SUMS` 校驗後原子切換；不降版）。
- **1.3.1 及更早版本升級**：舊版 `upgrade` 只認得已移除的 `.tar.gz` 發行檔，無法直接升級至本版。請依上方[下載、驗證並安裝](#1-下載驗證並安裝)手動執行一次 `sudo ./backupctl-linux-<arch> install`，既有設定、state 與 repository 皆會保留。
- **解除安裝**：`sudo backupctl uninstall` 會停止服務、移除 units、`/usr/local/sbin/backupctl`、releases 與 helper images，但保留 `/etc/homelab-backup`、`/etc/homelab-backup-web`、`/var/lib/homelab-backup` 與 `/var/cache/homelab-backup`。加上 `--purge` 會一併刪除上述本機設定與資料（兩種模式都不會移除系統套件、遠端 repository 或 `/srv` 下資料）。

更多新舊指令對照（1.5 前仍保留警告相容）與回滾 1.2.1 注意事項，請見[版本升級、遷移與回滾指南](docs/migration.md)。

## 文件導覽

| 文件 | 內容 |
|---|---|
| [網頁介面與存取安全](docs/web-ui.md) | Web UI 各功能頁、設定檔編輯器、`web.yaml`、反向代理、TOTP 2FA 與 Passkey |
| [設定與安全邊界](docs/configuration.md) | 備份目的地、`config.yaml` 預設值、`backup.yaml`、六種一致性模式、範例與安全邊界 |
| [備份、還原、維運與災難復原](docs/backup-and-restore.md) | 手動備份、空間保護、還原流程、timers 與告警、repository 搬移、災難復原與安裝器細節 |
| [版本升級與遷移指南](docs/migration.md) | 1.0–1.3 → 1.4 改版變更、CLI 新舊指令對照、手動升級與回滾 1.2.1 檢查清單 |
| [加密設定封存說明](configs/README.md) | `config export` / `import` 封存內容、Git 模式限制與金鑰規範 |
| [開發指南](DEVELOPMENT.md) | Go 與 Web UI 開發環境、套件邊界、建置與 Release 流程 |
| [測試指南](TESTING.md) | Go／Web UI 單元測試、rclone 相容性測試與 QEMU VM 端對端測試 |
| [Parity 回歸測試](parity/README.md) | CLI 黑箱行為回歸套件（scenarios 與 golden fixtures） |
