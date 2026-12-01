# homelab-backup 部署與維運指南

從部署到災難復原的完整說明。設定檔請以 `examples/*.backup.yaml` 與
`config.yaml.example` 為起點手動編輯，部署後在目標主機執行
`sudo backupctl validate` 驗證。

## 目錄

1. [目標與架構](#1-目標與架構)
2. [前置條件](#2-前置條件)
3. [安裝或確認 Docker Compose](#3-安裝或確認-docker-compose)
4. [建立 Compose 服務目錄](#4-建立-compose-服務目錄)
5. [可選：用 Git 保存 `/srv/stacks`](#5-可選用-git-保存-srvstacks)
6. [從 GitHub 取得並安裝專案](#6-從-github-取得並安裝專案)
7. [設定 OneDrive](#7-設定-onedrive)
8. [設定本機 repository](#8-設定本機-repository)
9. [備份災難復原必要設定](#9-備份災難復原必要設定)
10. [每個服務的 `backup.yaml`](#10-每個服務的-backupyaml)
11. [一致性模式](#11-一致性模式)
12. [Bind mount 與 named volume](#12-bind-mount-與-named-volume)
13. [Cron 排程](#13-cron-排程)
14. [每個服務的保留策略](#14-每個服務的保留策略)
15. [服務範例](#15-服務範例)
16. [驗證並初始化 repository](#16-驗證並初始化-repository)
17. [執行首次備份](#17-執行首次備份)
18. [還原、選取與一次還原全部服務](#18-還原選取與一次還原全部服務)
19. [啟用自動排程](#19-啟用自動排程)
20. [監控與 repository 維護](#20-監控與-repository-維護)
21. [災難復原必要材料](#21-災難復原必要材料)
22. [主機全毀後的最短重建流程](#22-主機全毀後的最短重建流程)

## 1. 目標與架構

> **服務仍由 Docker Compose 管理。** 每個服務在自己的目錄放一份 `backup.yaml`，宣告穩定服務 ID、排程、保留策略、來源與一致性方式。

```text
服務目錄中的 backup.yaml
↓ backupctl 每 5 分鐘遞迴掃描
停止服務或執行 hook
↓
本機 staging
↓
Restic 加密、去重、快照
↓
rclone → OneDrive repository
```

| 元件 | 用途 |
| --- | --- |
| Docker Compose | 執行 Minecraft、Palworld、Ghost 等服務。 |
| `backup.yaml` | 每個服務自己的排程、保留策略與來源清單。 |
| `backupctl` | 掃描 manifest、建立 staging、控制 Compose、執行 Restic。 |
| Restic | 加密、去重、snapshot、forget、prune、check、restore。 |
| rclone | 讓 Restic 使用 OneDrive 作為 repository backend。 |
| systemd timer | 每 5 分鐘檢查到期工作，並週期性維護 repository。 |

## 2. 前置條件

- Debian、Ubuntu 或 Linux Mint 類型系統。
- 目前登入帳號具備 `sudo` 權限。
- 兩台主機需要各自執行本手冊。
- Microsoft OneDrive 帳號可正常登入。
- 服務可以短暫停止，或能透過 hook 產生一致性快照。

```bash
cat /etc/os-release
uname -a
id
sudo -v
```

## 3. 安裝或確認 Docker Compose

先檢查：

```bash
docker --version
docker compose version
```

若兩者都能正常輸出，可以直接前往下一章。Ubuntu／Linux Mint 可安裝 Docker 官方套件：

```bash
sudo apt update
sudo apt install -y ca-certificates curl
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg \
  -o /etc/apt/keyrings/docker.asc
sudo chmod a+r /etc/apt/keyrings/docker.asc

. /etc/os-release
echo \
  "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] \
https://download.docker.com/linux/ubuntu \
${UBUNTU_CODENAME:-$VERSION_CODENAME} stable" \
| sudo tee /etc/apt/sources.list.d/docker.list > /dev/null

sudo apt update
sudo apt install -y docker-ce docker-ce-cli containerd.io \
  docker-buildx-plugin docker-compose-plugin
sudo systemctl enable --now docker
```

### 讓目前帳號可操作 Docker

```bash
sudo usermod -aG docker "$USER"
```

登出後重新登入，再執行 `docker run --rm hello-world` 測試。

> **警告：** 加入 `docker` 群組實質上等同授予高權限，不應加入不受信任的帳號。

## 4. 建立 Compose 服務目錄

Compose 專案統一放在 `services_root`，可依用途使用多層分類目錄：

```text
/srv/stacks/<分類>/<顯示用目錄名稱>
```

manifest、Compose files 與每層父目錄都不可由一般使用者寫入；路徑含空白時要加引號：

```bash
sudo install -d -o root -g root -m 755 \
  /srv/stacks \
  "/srv/stacks/Minecraft" \
  "/srv/stacks/Minecraft/Advent of Ascension Plus-2026"
sudo chmod 755 /srv /srv/stacks
sudoedit "/srv/stacks/Minecraft/Advent of Ascension Plus-2026/backup.yaml"
```

> **警告：** `backup.yaml` 可宣告以 root 執行的 hooks，因此控制目錄與設定檔不可 group/world writable。容器資料子樹可由容器 UID/GID 擁有，不要遞迴 chown。

```text
/srv/stacks/
├── Minecraft/
│   └── Advent of Ascension Plus-2026/
│       ├── compose.yaml
│       ├── .env
│       ├── backup.yaml
│       └── data/
└── Web/
    └── ghost/
        ├── compose.yaml
        ├── backup.yaml
        └── content/
```

> **注意：** Compose 不會自動載入隱含 `.env`。需要環境插值時，必須在 `compose.env_file` 明確指定；控制檔不可為 symlink。

## 5. 可選：用 Git 保存 `/srv/stacks`

可以把 Compose、Dockerfile、Caddyfile 與非機密 scripts 放入 private Git。
這是版本管理的加分項，不是災難復原必要條件。

> **警告：** 不要把公開 Git 當成 secrets 儲存位置；`.env`、Restic 密碼與 rclone token 不應公開。

## 6. 從 GitHub 取得並安裝專案

```bash
sudo apt update
sudo apt install -y git
cd ~/Apps
git clone https://github.com/flier268/homelab-backup.git
cd homelab-backup
sudo ./install.sh
```

安裝器會建立版本化 release、Python venv、helper image、全域路徑與 systemd units，但不會立即啟用 timer。

> **警告：** 安裝期間不要關機；若因斷電中止，重新執行 `sudo ./install.sh`。

### 升級

取得新版本（例如在 clone 目錄 `git pull`，或下載並解開新的 release archive）後，重新執行 `sudo ./install.sh`。

### 解除安裝

```bash
sudo ./uninstall.sh
# 確定連本機設定、state、staging 與 cache 都不要時：
sudo ./uninstall.sh --purge
```

> **注意：** 解除安裝不會刪除遠端 Restic repository、`/srv/stacks` 或 `/srv/data`。

## 7. 設定 OneDrive

```bash
sudo rclone config \
  --config /etc/homelab-backup/rclone/rclone.conf
```

1. 選擇 `n` 建立 remote，名稱固定為 `onedrive`。
2. Storage 選 Microsoft OneDrive，依提示完成 OAuth。
3. 選擇正確的 OneDrive drive。

```bash
sudo chmod 600 /etc/homelab-backup/rclone/rclone.conf
sudo rclone lsd onedrive: \
  --config /etc/homelab-backup/rclone/rclone.conf
```

本方案不使用 mount；Restic 直接使用 `rclone:onedrive:Backups/restic/server-a`。

## 8. 設定本機 repository

```bash
sudo editor /etc/homelab-backup/config.yaml
```

### 第一台主機

```yaml
version: 1
host_id: server-a
services_root: /srv/stacks

repository: rclone:onedrive:Backups/restic/server-a
password_file: /etc/homelab-backup/restic-password
rclone_config: /etc/homelab-backup/rclone/rclone.conf

staging_root: /var/lib/homelab-backup/staging
restore_root: /var/lib/homelab-backup/restores
state_root: /var/lib/homelab-backup/state
cache_root: /var/cache/homelab-backup/restic

lock_file: /run/homelab-backup/backupctl.lock
volume_helper_image: homelab/volume-rsync:1

rclone:
  bwlimit: ""

check:
  read_data_subset: 5%
```

全域設定只接受文件列出的欄位；錯誤型別會在載入時停止，不會延後到正式備份。

### 第二台主機

```yaml
host_id: server-b
repository: rclone:onedrive:Backups/restic/server-b
```

> **注意：** 主機可共用 OneDrive 帳號，但應使用不同 Restic repository，隔離 lock、prune、check 與故障範圍。

## 9. 備份災難復原必要設定

```bash
cd ~/Apps/homelab-backup
sudo ./backup-configs.sh
```

腳本只允許 root 執行，並在 `/run` 的 root 專用 tmpfs 目錄封裝三個必要設定；
離開暫存目錄前會以貼入的 SSH 公鑰透過 `age` 加密。

1. **Git：** 建立並提交 `configs/homelab-backup-configs.zip.age`，確認 private remote 後才推送。
2. **加密檔：** 建立 timestamped `.zip.age`。

> **警告：** 私鑰必須另外保存在 Bitwarden 或離線安全媒體；沒有對應私鑰就無法還原。

### 解密並放回設定

```bash
sudo ./restore-configs.sh
```

還原前會驗證 archive 恰好包含 Restic 密碼、rclone 設定與全域設定，三者會整組安裝或整組回滾。

### 更換 SSH KEY

```bash
sudo ./backup-configs.sh --rotate configs/homelab-backup-configs.zip.age
```

只有完整解密、內容驗證與重新加密成功後才會原子替換舊檔。

## 10. 每個服務的 `backup.yaml`

> `backup.yaml` 會自動保存到 snapshot 的 `_meta/backup.yaml`，不必加入 `sources.paths`。

| 項目 | 用途與規則 |
| --- | --- |
| `service` | 穩定唯一 ID，用於 CLI、tag、state、staging 與 restore；不可含空白。 |
| `name` | 可選顯示名稱，不影響備份身分。 |
| `enabled` | 控制是否參與排程；停用的 manifest 仍參與 ID 重名檢查。 |

```yaml
version: 1
service: advent-of-ascension-plus-2026
name: "Advent of Ascension Plus-2026"
enabled: true

schedule:
  cron: "0 2,8,14,20 * * *"
  retry_after: 30m
  max_lateness: 2h

retention:
  keep_last: 8
  keep_daily: 14
  keep_weekly: 8
  keep_monthly: 12
  keep_yearly: 3

compose:
  files: [compose.yaml]
  env_file: .env

consistency:
  mode: stop
  timeout: 120

actions:
  backup:
    before: []
    after: []
    finally: []
    on_success: []
    on_failure: []
  restore:
    before: []
    after: []
    finally: []
    on_success: []
    on_failure: []

sources:
  paths:
    - id: compose
      path: compose.yaml
    - id: env
      path: .env
      required: false
    - id: data
      path: ./data
      include: [world/**, config/**, mods/**, server.properties]
      exclude: [mods/cache/**]
  volumes: []
```

> **警告：** 需要環境插值時必須明確設定 `compose.env_file`；未設定時使用空環境檔。

即使目錄含空白，CLI 仍使用穩定 ID：`sudo backupctl backup advent-of-ascension-plus-2026`。

## 11. 一致性模式

| 模式 | 行為 | 適用情境 |
| --- | --- | --- |
| `stop` | 停止原本運行的 Compose services，完成備份後重啟。 | 持續寫入檔案、raw database volume。 |
| `hooks` | 由 `actions.backup.before/finally` 產生一致資料並清理。 | SQL dump、RCON save、應用快照。 |
| `external` | 不控制服務，要求 writer 已由外部停止。 | 外部編排器已靜止的服務、唯讀資料。 |
| `live` | 直接同步；偵測到 writer 時標成 `best-effort`。 | 可接受 fuzzy copy 的可重建內容。 |
| `snapshot` | 對 Btrfs subvolume 建唯讀 snapshot，其餘來源直接同步。 | 需要低停機時間的檔案型服務。 |
| `files` | 只同步 path sources，不呼叫 Docker；inventory 保守標為 `best-effort`。 | 主機檔案與由 Actions 協調的非 Docker 服務。 |

> **警告：** 不確定時先使用 `stop`。它最保守，也最容易實際驗證還原結果。

### Stop 與 hooks

```yaml
consistency:
  mode: stop
  timeout: 180

# 或
consistency:
  mode: hooks

actions:
  backup:
    before:
      - name: dump-database
        script: |-
          docker compose exec -T db dump-command > ./backup/db.dump
        timeout: 600
        required: true
        run_as: root
    finally: []
```

### 純檔案模式

```yaml
consistency:
  mode: files

sources:
  paths:
    - id: data
      path: /srv/example
  volumes: []
```

`files` 不允許 `compose` 或 Docker volume，也不偵測 writer。
可使用 backup／restore Actions 協調外部服務；files mode 不會自行啟停外部
服務，也不可使用 `--start`。

### 統一的 Backup／Restore actions

`actions.backup` 與 `actions.restore` 共用
before、after、finally、on_success、on_failure 五個 phase。每個 action
必須擇一使用不經 shell 的 command argv，或 inline Bash script。

```yaml
actions:
  backup:
    before:
      - name: save-palworld
        command: [/usr/bin/docker, compose, exec, -T, palworld, rcon-cli, Save]
        timeout: 30
        required: true
        run_as: root
    after: []
    finally: []
    on_success: []
    on_failure: []
  restore:
    before: []
    after:
      - name: import-database
        script: |-
          docker compose up -d db
          docker compose exec -T db restore-command < ./backup/db.dump
        timeout: 600
        required: true
        run_as: root
    finally: []
    on_success: []
    on_failure: []
```

每個 action 都要設定 `run_as`，可用本機帳號或 `"UID:GID"`。
相對 executable 會被拒絕；root action 的程式及父目錄必須由 root 擁有且不可由他人寫入。

> **警告：** Restic 成功後，required on-success action 即使失敗也無法撤回已提交的 snapshot。restore.after 失敗時應用維持停止。密碼與 token 不要放入 argv，應使用 root-only 設定或 secret。

`snapshot` 的暫存 subvolume 會放在來源外部、同一 Btrfs filesystem
且受 root 保護的 workspace，並由 journal 追蹤與回收。若找不到安全且可見的
共同父目錄就拒絕 snapshot；多個 subvolume 依序建立，不保證跨 subvolume 原子性。

## 12. Bind mount 與 named volume

### Bind mount 與篩選規則

```yaml
# compose.yaml
services:
  minecraft:
    volumes:
      - ./data:/data

# backup.yaml
sources:
  paths:
    - id: data
      path: ./data
      include:
        - world/**
        - config/**
        - mods/**
        - server.properties
      exclude:
        - mods/cache/**
```

`include` 是相對來源根目錄的 rsync 白名單，只適用於目錄；
`exclude` 優先。空間預檢與原地還原使用相同規則，避免覆蓋未納入備份的現場資料。

### 路徑來源安全邊界

- 受 root 保護的本機 `backup.yaml` 授權其中宣告的確切 path。
- 程式從 `/` 以固定 descriptor 逐層開啟來源與目標；中間 symlink 會被拒絕。
- 來源本身可以是 NTFS 等 filesystem 的 mount point，但來源下方的 nested mount 一律拒絕。
- 來源本身是 symlink 時只保存 link 與目標字串，不跟隨 referent。
- NTFS 的 UID/GID、mode、ACL、xattr、symlink 與 hardlink 保存能力取決於驅動與掛載選項。
- 一般 path source 可位於 Linux 可存取的 filesystem；NFS、autofs、FUSE、ZFS 等非 Btrfs filesystem 也可作 file-level、best-effort 備份，但斷線或 automount 尚未就緒時不保證可用，metadata 與 POSIX 語意取決於 filesystem 和 mount options，且不提供 snapshot consistency。來源內 nested mount 不支援。
- 保存普通檔案、目錄、symlink、ACL、xattr 與 hardlink；拒絕 FIFO、socket 與 device node。
- inventory 保存數字 UID/GID 與 mode，讓全新 rebuild 能重建正確的資料祖先。

### Compose named volume

```yaml
# compose.yaml
services:
  db:
    volumes:
      - db-data:/var/lib/mysql
volumes:
  db-data:

# backup.yaml
sources:
  volumes:
    - id: database
      compose_volume: db-data
```

`compose_volume` 是 Compose 頂層邏輯 key，工具會透過 `docker compose config --format json` 解析實際名稱。

### 外部 named volume

```yaml
sources:
  volumes:
    - id: shared-data
      name: company_shared_data
```

`name` 只接受 Docker 管理的 volume 名稱，不接受 host path 或 mount option。

### Anonymous volume

`/data` 這類 anonymous volume 沒有穩定名稱，應改成 Compose named volume 才適合宣告式備份。

## 13. Cron 排程

格式固定為標準五欄：`分鐘 小時 日期 月份 星期`。

| 表達式 | 意義 |
| --- | --- |
| `0 2 * * *` | 每天 02:00 |
| `0 2,8,14,20 * * *` | 每天 02:00、08:00、14:00、20:00 |
| `*/15 * * * *` | 每 15 分鐘 |
| `0 */6 * * *` | 每 6 小時整點 |
| `30 3 * * mon-fri` | 週一到週五 03:30 |

排程器每 5 分鐘掃描，實際開始可能晚數分鐘。執行期間經過的時點不排隊；完成後等待下一個有效時點。

- systemd oneshot 不會同時啟動第二份相同 service。
- 全域 `flock` 阻止備份、還原與維護重疊。
- 多個到期服務依序執行，不平行寫入 repository。

### 失敗重試

```yaml
schedule:
  cron: "0 */6 * * *"
  retry_after: 30m
  max_lateness: 2h
```

失敗後至少等 30 分鐘；若該時點已遲到超過 2 小時，放棄並等待下一時點。

## 14. 每個服務的保留策略

```yaml
retention:
  keep_last: 8
  keep_daily: 14
  keep_weekly: 8
  keep_monthly: 12
  keep_yearly: 3
```

| 欄位 | 意義 |
| --- | --- |
| `keep_last` | 保留最新 N 份。 |
| `keep_hourly` | 最近 N 個有 snapshot 的小時，各留一份。 |
| `keep_daily` | 最近 N 個有 snapshot 的日期，各留一份。 |
| `keep_weekly` | 最近 N 個有 snapshot 的週，各留一份。 |
| `keep_monthly` | 最近 N 個有 snapshot 的月份，各留一份。 |
| `keep_yearly` | 最近 N 個有 snapshot 的年份，各留一份。 |

> **警告：** 多個條件採聯集，符合任一規則就保留。若要嚴格只留最新 30 份，只設定 `keep_last: 30`。

## 15. 服務範例

| 檔案 | 重點 |
| --- | --- |
| `examples/minecraft.backup.yaml` | 停止服務後備份 bind mount。 |
| `examples/ghost.backup.yaml` | 同時備份 bind mount 與 MySQL named volume。 |
| `examples/palworld.backup.yaml` | 以 Btrfs snapshot 與 action 實作低停機備份。 |
| `examples/files.backup.yaml` | 不依賴 Docker、使用 Actions 協調外部服務的純檔案備份。 |
| `examples/postgres.backup.yaml` | PostgreSQL 線上 logical dump 與自動 pg_restore。 |

> **警告：** 資料庫建議用 `hooks` 產生 logical dump；若備份 raw volume，還原環境應使用相同產品與 major version。

## 16. 驗證並初始化 repository

```bash
sudo backupctl list
sudo backupctl validate
```

驗證內容包括：

- 全域 YAML、所有 manifest 與全域唯一 service ID。
- 控制目錄 ownership、權限、symlink 與 filesystem 邊界。
- Compose 設定、required paths 與 Docker volumes。
- Cron、retention、consistency、helper image、Restic、rclone 與 rsync。

### 第一次建立 repository

```bash
sudo backupctl init
```

> **警告：** `init` 只在 repository 尚不存在時執行；重建主機並連回既有 repository 時不要執行。

## 17. 執行首次備份

```bash
sudo backupctl backup advent-of-ascension-plus-2026
sudo backupctl snapshots advent-of-ascension-plus-2026
```

指定服務時，snapshots 也會依目前 manifest 顯示唯讀 retention preview 與保留原因；
不會執行 forget 或 prune。

### 刪除指定 snapshot

```bash
sudo backupctl delete-snapshot advent-of-ascension-plus-2026 01234567
sudo backupctl delete-snapshot advent-of-ascension-plus-2026 01234567 --prune --yes
```

### 備份全部啟用服務

```bash
sudo backupctl backup
```

批次工作會隔離單一服務錯誤；只有所有來源 staging 完成後才提交 snapshot，最後統一回報失敗摘要。

空間不足時預設中止；只有人工操作可加上：

```bash
sudo backupctl backup advent-of-ascension-plus-2026 --allow-low-space
sudo backupctl status
```

> **警告：** 人工放行不代表複製一定成功；遇到 `ENOSPC` 仍會失敗並清除半成品 staging。

## 18. 還原、選取與一次還原全部服務

不指定 ID 時會列出 repository 內的服務並開啟互動選單，所有項目預設勾選：

```bash
sudo backupctl restore
```

| 按鍵 | 功能 |
| --- | --- |
| ↑／↓ | 移動游標 |
| Space | 切換目前服務 |
| A | 全選或全部取消 |
| Enter | 確認 |
| Q／Esc | 取消 |

### 批次與指定 snapshot

```bash
sudo backupctl restore --all
sudo backupctl restore --all --apply --start --yes
sudo backupctl restore minecraft ghost --apply
sudo backupctl restore minecraft --snapshot 01234567 --apply
```

非 TTY 的所有 restore 都必須明確加入 `--yes`；空間不足則需另加 `--allow-low-space`。

### `backup.yaml` 還原規則

- **現有部署：** 受保護的本機 manifest 決定所有 path 與 volume target，並須與 snapshot inventory 相符。
- **全新重建：** 先只下載並審核 snapshot manifest，再安裝為受保護的本機 manifest，完成 validate 後使用 `backupctl apply`。
- **混合狀態：** 只有部分 target 存在時一律拒絕，不猜測身分或覆寫。
- snapshot manifest 只描述備份內容，不能單獨授權 root 寫入；`--yes` 也只確認執行。
- `--restore-manifest` 只允許安全投影一致的 manifest；`--keep-manifest` 保留本機版本。
- 只下載 snapshot 不執行 action；只有 apply 會執行 `actions.restore`。

### Restore actions

順序固定為 before、資料還原、after、finally、服務狀態協調、on_success；
失敗時先執行 finally／on_failure，再停止 action 額外啟動的 containers
並完成 rollback 或服務狀態協調。after 適合在 dump 已發布、應用尚未重啟時
執行資料庫匯入。資料已修改後 required action 失敗會維持 fail-closed。

### 全新服務的兩階段重建

```bash
sudo backupctl restore minecraft

sudo install -d -o root -g root -m 0755 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml

sudo backupctl validate
sudo backupctl apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes
```

請以實際 restore ID 與審核後選定的 `services_root` 子目錄取代範例值。

> **警告：** 若 `_meta/inventory.json` 有 `present: true` 的 Compose volume，請核對 `actual_name` 與還原的 Compose 設定。套用時會先發布 Compose files，再以 `docker compose config --format json` 解析實際名稱、driver、driver options 與 labels。工具只執行 `docker volume create` 建立需要還原的 named volume，補上 Compose identity 與本次操作 ownership labels；此階段不建立 image、container 或 network。`external: true` 不屬於自動建立與安全 rollback 的範圍，必須另行管理與還原。

只下載時資料保留在 `/var/lib/homelab-backup/restores/<service>/<timestamp>`；可清理：

```bash
sudo backupctl cleanup-restores minecraft/20260717-120000-000000001 --yes
sudo backupctl cleanup-restores --all --yes
```

> **警告：** 上線前至少實際執行一次 `restore --apply`；成功上傳不等於能成功還原。

## 19. 啟用自動排程

先確認 validate、每個服務首次備份、實際還原測試與主機外的加密設定備援均已完成。

```bash
sudo systemctl enable --now homelab-backup.timer
sudo systemctl enable --now homelab-backup-maintenance.timer
sudo systemctl enable --now homelab-backup-check.timer
sudo systemctl enable --now homelab-backup-status.timer

systemctl list-timers 'homelab-backup*'
systemctl status homelab-backup.timer
```

每 5 分鐘 timer 執行 `backupctl run-due`，只備份當下到期的服務。每週 maintenance 執行 retention 與 prune，check timer 另外執行 `restic check`。

告警只支援 healthchecks（`https://hc-ping.com/<uuid>`，或路徑含 `/ping/` 的自架 healthchecks），本機不保存任何告警狀態；何時通知、是否重複通知都由 healthchecks 決定。將 ping URL 寫入 `alert.notify_url_file` 指向的檔案（root 擁有、0600、https），並在 healthchecks 端把該 check 設為 period 6 小時、grace 至少 1 小時。

- status timer 每 6 小時執行 `backupctl status --notify`（不等全域鎖），是唯一會送出成功 ping 的指令，而且只在一切正常時送出。
- 下列任一情況會改送 `/fail` 並附上每個問題一行的說明：服務太久沒有成功備份、全域鎖被持有超過 `alert.max_lock_age`（預設 13h）、status 本身出錯、有排程的服務最近一次備份失敗、或 backup／maintenance／check unit 仍被 systemd 標記為 failed。
- `status` 的結束碼不變：服務過期或鎖卡住時回傳 2，status 本身出錯回傳 1；後兩種情況只影響 ping，不影響結束碼。
- 任一 service 失敗都會觸發 `homelab-backup-notify@`：一律在 journal 記錄 ALERT，並送出含 unit 名稱、systemd 結果與該 unit 最後 30 行 journal 的 `/fail`。重複失敗每次都會 ping，check 已經是 down 時 healthchecks 不會重複通知。
- 問題排除後，check 要到下一次 status 執行才會恢復（最多 6 小時），也可手動執行 `sudo systemctl start homelab-backup-status.service`。
- 未設定 URL、或 URL 不是 healthchecks ping URL 時只會印出 WARNING 並略過 ping，journal 的 ALERT 與結束碼照常。

通知內容會離開主機，請使用自己的 healthchecks 專案或信任的自架服務。

## 20. 監控與 repository 維護

```bash
# 服務紀錄
journalctl -u homelab-backup.service -n 200 --no-pager
journalctl -u homelab-backup.service -f

# 狀態與快照
sudo backupctl status
sudo backupctl snapshots

# 預覽與正式維護
sudo backupctl maintenance --dry-run
sudo backupctl maintenance
sudo backupctl check
```

### 非正常中斷後移除 stale lock

```bash
sudo backupctl unlock
```

只有確認沒有其他 Restic process 執行時才能使用；本機 `flock` 會隨 process 自動釋放。

## 21. 災難復原必要材料

| 材料 | 用途 |
| --- | --- |
| 本專案程式碼 | 重新 clone 安裝。 |
| `homelab-backup-configs.zip.age` | 加密保存 Restic 密碼、rclone 與全域設定。 |
| 對應 SSH 私鑰 | 解密設定 archive；保存在 Bitwarden 或離線媒體。 |
| OneDrive Restic repository | 保存服務資料、快照、Compose、manifest 與目錄 metadata。 |

> 不必另外備份整個 `/srv/stacks`；private Git 只是額外版本管理。

> **警告：** 遺失 Restic 密碼後，即使 repository 還在也無法解密。

## 22. 主機全毀後的最短重建流程

### 1. 重新取得專案並安裝

```bash
cd ~/Apps
git clone https://github.com/flier268/homelab-backup.git
cd homelab-backup
sudo ./install.sh
```

### 2. 放回必要設定

準備加密設定 archive 與 Bitwarden 中的 SSH 私鑰，再執行：

```bash
sudo ./restore-configs.sh
```

### 3. 測試 OneDrive 與 repository

```bash
sudo rclone lsd onedrive: \
  --config /etc/homelab-backup/rclone/rclone.conf
sudo backupctl snapshots
```

> **警告：** 這是連回既有 repository，**不要執行 `backupctl init`**。

### 4. 下載、審核並安裝各服務 manifest

```bash
sudo backupctl restore --all

# 對每個服務審核 _meta/backup.yaml，安裝到 services_root 下的預定位置
sudo install -d -o root -g root -m 0755 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml
sudo backupctl validate
```

### 5. 使用已安裝的本機 manifest 套用資料

```bash
sudo backupctl apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes
```

### 6. 檢查服務，最後才開排程

```bash
docker ps
cd "/srv/stacks/Minecraft/Advent of Ascension Plus-2026"
docker compose ps
docker compose logs --tail=200

sudo systemctl enable --now homelab-backup.timer
sudo systemctl enable --now homelab-backup-maintenance.timer
sudo systemctl enable --now homelab-backup-check.timer
sudo systemctl enable --now homelab-backup-status.timer
```
