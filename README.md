# Homelab Docker 備份

Docker Compose 服務的 Restic 備份工具。備份目的地可以是任何 restic repository：
本機磁碟或 NAS 掛載、sftp、rest-server、S3 相容儲存、B2，或任何 rclone remote（例如 OneDrive）。

- 每個 `/srv/stacks/**/backup.yaml` 自行宣告 Cron、retention、來源與一致性策略；
  可用安全的巢狀目錄分類服務，目錄位置不等於服務 ID。
- 支援由受保護 manifest 精確授權、可由容器 UID/GID 擁有的任意深層路徑，以及本機 rootful
  Docker named volume；中間 symlink 不會被跟隨，leaf symlink 只備份 link 本身。
- `backup.yaml` 會自動保存到每份 snapshot 的 `_meta/backup.yaml`，不必列入 `sources.paths`。
- 備份 systemd timer 每 5 分鐘掃描到期服務；另有每週 maintenance／check 與每 6 小時
  的 status timer，unit 失敗或太久沒有成功備份時記錄 ALERT，並可選擇 ping healthchecks。
- 還原時可使用互動式選單，所有 repository 服務預設全選。
- 批次備份與還原會隔離各服務錯誤；單一服務失敗不會跳過後續服務，最後
  統一列出失敗摘要並回傳非零狀態。
- 備份以單份 manifest 為交易邊界；所有來源 staging 完成後才提交 Restic
  snapshot。任一來源失敗會跳過整份 manifest、清除半成品 staging，不產生
  該服務的部分備份；Restic 成功提交後也會立即清除 staging，不在本機保留
  完整副本。
- 一致性策略支援停服、hook、外部靜止、live best-effort 與 Btrfs subvolume
  snapshot；所有模式都可先執行具 timeout／required 政策的 argv action。
- 現有部署會以受保護的本機 manifest 交叉驗證後覆寫；全新重建則先下載、
  審核並安裝 manifest，再由同一份本機授權套用。混合狀態一律拒絕。

## 全新安裝

主機需要使用 systemd 的 Linux 及 `sudo` 權限。安裝器依序尋找 `apt-get`、`dnf`、`zypper`、
`pacman`，先補裝必需的 `rsync` 和 `restic`，再逐一安裝缺少的建議工具
（`rclone`、`age`、`btrfs`、`findmnt`、`runuser`）。有使用套件管理工具時，
也會嘗試安裝 `ca-certificates`。所有指令都已在 `PATH` 上時，直接略過套件安裝。
建議套件無法安裝時，安裝器會繼續並列出需要手動補裝的工具和對應功能。
若套件庫未提供所需套件，可啟用適用的套件庫（例如 RHEL 系列的 EPEL）。
`pacman` 的同步資料庫若過舊，請自行執行 `sudo pacman -Syu` 再重試。

純檔案備份可直接安裝使用。Compose／volume 模式需使用本機 rootful Docker 或 Podman。
`config.yaml` 的 `docker_command` 預設為 `docker`，也可設為 `/snap/bin/docker` 或
`podman`。使用 Podman 管理 Compose 服務時，請為 `podman compose` 選用 Docker Compose provider。

### 1. 下載、驗證並安裝

[GitHub Releases](https://github.com/flier268/homelab-backup/releases/latest) 的
`backupctl` 是靜態執行檔，已內建 Web UI、systemd units、設定範例和 helper Dockerfile。
在備份主機執行以下指令，會依 CPU 架構下載對應執行檔與校驗檔。若尚未安裝
`curl`，可先用發行版的套件管理工具安裝，或直接從 Releases 頁面下載。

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
  curl -fLO "$release/backupctl-SHA256SUMS"
  sha256sum --check --ignore-missing backupctl-SHA256SUMS
  chmod 0755 "$asset"
  sudo "./$asset" install
)
```

安裝器會安裝 Restic 等相依套件，並將 `backupctl` 安裝至 `/usr/local/sbin/backupctl`。
若安裝因斷電中斷，請重新執行本步驟。

### 2. 啟動並開啟網頁

在備份主機設定至少 12 個字元的管理員密碼，然後啟動 Web UI 並查看網址：

```bash
sudo backupctl web passwd
sudo systemctl enable --now homelab-backup-web.service
sudo backupctl web url
```

服務預設只監聽 `127.0.0.1:8765`。若瀏覽器在另一台電腦，請在該電腦執行下列指令
（換成實際的 SSH 帳號與主機名稱），保持 SSH 連線，並開啟 <http://localhost:8765/>。

```bash
ssh -N -L 8765:127.0.0.1:8765 使用者@備份主機
```

### 3. 設定備份與排程

1. 登入後，在「儀表板」點「開始首次設定」。填入主機識別與[備份目的地](#備份目的地)，
   設定 Restic 密碼和該目的地所需的憑證，並測試連線。只有新 repository 需要初始化。
   接回既有 repository 時請使用原本的 Restic 密碼。
2. 在主機準備服務目錄。預設從 `/srv/stacks` 掃描 `backup.yaml`。若使用
   `/srv/stack` 或其他目錄存放 manifests，請在全域設定指定 `services_root`。

   ```bash
   sudo install -d -o root -g root -m 0700 /srv/stacks /srv/stacks/minecraft
   ```

   專供 root 存取的服務目錄使用 `0700`，讓 root 能進入目錄；`backup.yaml` 與秘密檔案
   使用 root:root、`0600`。既有容器資料請保留服務所需的 UID/GID 與權限，避免遞迴更改。
3. 在「設定編輯器」選取服務目錄的「backup.yaml（新建）」，填寫服務 ID、備份來源、
   一致性策略與保留規則。啟用服務排程、填入 cron（例如 `0 3 * * *` 表示每天 03:00），
   然後按「儲存到伺服器」。之後可在「排程」頁調整 cron 與預覽執行時間。
4. 回到首次設定，按「立即備份」，確認任務成功。在快照頁使用「下載還原」，檢查下載出的測試資料。
5. 在首次設定按「啟用排程」以啟用 `homelab-backup.timer`，再到儀表板確認服務的下次執行時間。
   備份 timer 每 5 分鐘檢查到期服務。維護、儲存庫檢查及狀態回報的 timers 可在儀表板另外啟用。

最後可以依[災難復原必要設定](#災難復原必要設定)匯出加密的設定封存。

### 使用 CLI 完成設定

1. 依 `/etc/homelab-backup/config.yaml.example` 建立 `config.yaml`，設定
   `host_id`、`repository` 及所需憑證；在服務目錄建立 `backup.yaml` 並設定 cron。
2. 執行 `sudo backupctl validate` 和 `sudo backupctl repo test`。若確認是新 repository
   且連線測試回傳 exit 10，再執行 `sudo backupctl repo init`。
3. 執行 `sudo backupctl backup minecraft`（換成實際服務 ID），確認備份成功並測試還原。
4. 執行 `sudo systemctl enable --now homelab-backup.timer` 啟用自動備份。

## 設定檔編輯器

[網頁介面](#網頁介面)內含 Vue 3 + Element Plus 的設定檔編輯器，可建立或匯入全域
`config.yaml` 與服務 `backup.yaml`。服務編輯器包含 Cron、retention、五種
一致性模式、path／volume sources，以及統一的 backup／restore 五階段
actions、inline Bash 與安全說明。

「編輯伺服器設定」會在進入頁面時載入檔案清單。開啟服務的 `backup.yaml` 後，
編輯器會掃描該服務目錄，讓你選擇 Compose 檔案及建立來源分組。也可手動輸入 Compose
路徑，伺服器在寫入前會確認所填的 Compose 檔案與選填的環境檔可用。選取 Compose
控制檔時，來源分組會建立精確的檔案來源。`backup.yaml` 自動保存於 `_meta/backup.yaml`。
寫入前會預覽差異；整份存檔會移除 YAML 註解，只改排程可使用「排程」頁。

「本機 YAML 編輯器」可建立、匯入及下載 YAML。需要從清單分組時，可在服務目錄執行
`backupctl inventory`，再匯入 JSON Lines。來源分組會讀取現有的 Path sources，
套用後也會更新 Path sources。清單只有路徑和類型，掃描不跟隨 symlink。

如需驗證 Docker 與服務設定，可在目標主機執行：

```bash
sudo backupctl validate
```

## 網頁介面

`backupctl` 內建網頁介面，預設只監聽 `127.0.0.1:8765`。目前提供：

- 儀表板：主機與 repository、全域鎖、systemd timers、各服務的排程、上次結果、
  下次執行與「逾期未成功」警示；備份 timer 未啟用時醒目提示。
- 快照：列出本主機的 restic snapshots，可依服務篩選。查詢使用 `--no-lock`、不取得
  全域鎖，因此備份進行中也能瀏覽；同時只會執行一個查詢，60 秒逾時。
- 任務：立即備份（全部或指定服務）、檢查設定、測試／初始化／檢查儲存庫、套用保留規則並
  清理、解除過期鎖，以及「下載還原」（只下載到 `restore_root`，不覆寫服務資料）。可即時
  查看輸出、取消執行中的任務。
- 還原：列出已下載到 `restore_root` 的還原，可套用（取代服務資料，可選擇套用後啟動
  Compose stack）或刪除；快照頁可刪除單一 snapshot（可選擇立即 prune）。這些破壞性
  操作都要再次輸入管理員密碼，並輸入服務名稱（刪除還原則輸入 `delete`）確認。
- 排程：在儀表板啟用或停用四個 timers，並查看各 unit 最近的 journal。備份 timer 要等
  至少一個服務成功備份過才能啟用。排程頁可修改各服務的 cron、啟用狀態、重試與逾期
  設定，並預覽接下來 5 次執行時間；只會改 `schedule:` 區塊，檔案其他內容與註解保留。
  各服務的「立即執行」可手動備份，服務 cron 或備份 timer 停用時也可使用。
- 設定：直接編輯並存回 `config.yaml` 與 `backup.yaml`（見[設定檔編輯器](#設定檔編輯器)）。
- 儲存：設定 restic 密碼（需再次輸入管理員密碼；只寫入密碼檔，不會變更 repository
  的金鑰，用於接回既有 repository）、`repository_env_file` 的憑證（S3、B2 等），以及
  rclone remote。這些秘密只能寫入，網頁讀不回內容，只顯示 key 名稱或 remote 名稱。
- rclone remote 精靈：依 rclone 自己的設定問題逐題填寫，支援所有 backend。需要 OAuth
  的服務（OneDrive、Google Drive 等）開啟登入連結登入後，瀏覽器會停在打不開的
  `http://localhost:53682/?code=…`，把整段網址貼回網頁即可，主機上不需要瀏覽器。需要
  rclone 1.56 以上；也可以改貼 `rclone config show NAME` 的輸出。
- 首次設定精靈：`config.yaml` 尚未建立或仍是安裝時的範例時，引導設定主機名稱與備份
  目的地、密碼與憑證、測試並初始化 repository、建立第一個服務、第一次備份與啟用排程。
- 稽核紀錄：登入、任務、設定與秘密檔寫入（記錄舊版本的備份檔名，不記內容）、timer 切換。
- 帳號：在設定頁變更管理員密碼（其他已登入的瀏覽器會登出），以及設定兩步驟驗證與
  Passkey（見下方「兩步驟驗證與 Passkey」）。
- 登入、閒置自動登出：由伺服器判斷，session cookie 在 `idle_timeout` 內沒有操作就失效
  （背景輪詢不算操作），網頁只依伺服器時間顯示倒數並在到期前提醒。

網頁寫入設定檔時：檔案在載入後被 CLI 或其他人修改過會拒絕（不會覆蓋）；內容驗證失敗
不會寫入；備份、檢查或維護正持有全域鎖時會拒絕，瀏覽器保留草稿並可在鎖釋放後自動重試。
舊版本保留為同目錄的 `檔名.bak.時間`（最新 5 份），新檔以 0600 原子寫入。

任務以 `systemd-run` 啟動為獨立的 transient unit（`homelab-backup-task-<ID>.service`），
重新啟動或升級網頁服務不會中斷它們；取消等同在終端機按 Ctrl-C，CLI 照常清理。網頁
只能啟動上列固定的指令，不接受任意參數；同時只執行一個會寫入的任務（檢查設定與測試
儲存庫除外），檢查與清理一律帶 `--no-wait`，不會排在執行中的備份後面。紀錄放在
`/var/lib/homelab-backup/web/`（`tasks/` 保留最近 200 筆或 30 天，`audit.log`
滿 1 MiB 輪替一次）。沒有 systemd 的環境（例如容器）可用
`backupctl web serve --task-backend=child`，此時任務是網頁程序的子程序，停止網頁服務時會先取消它們（等同 Ctrl-C，最多等 20 秒）。
另一個備份、檢查或維護正持有全域鎖時，會寫入的任務直接拒絕，不會在背景排隊。

設定檔是 `/etc/homelab-backup-web/web.yaml`（不存在時使用預設值）。它和密碼雜湊
放在獨立目錄，因為 `config import` 會整個替換 `/etc/homelab-backup`：

```yaml
listen: 127.0.0.1:8765
idle_timeout: 15m        # 1m～24h；背景輪詢不算活動
session_max_age: 12h     # 登入後最長有效時間
allow_remote: false      # 非 loopback 位址需 true 並設定 TLS，或明確寫 insecure
tls_cert_file: ""
tls_key_file: ""
trusted_hosts: []        # 瀏覽器使用的其他主機名稱或 IP（反向代理、0.0.0.0 時必填）；其他 Host 一律回 421
trusted_proxies: []      # 反向代理的 IP 或 CIDR，例如 [127.0.0.1]
```

TLS 憑證檔案更新（例如自動續期）後會自動重新載入，不必重啟服務；新憑證無法載入時沿用
舊的並記錄在 journal。

放在反向代理（Caddy、Traefik、Nginx 等）後面時，`listen` 維持 `127.0.0.1:8765`，把對外
的主機名稱加到 `trusted_hosts`，代理的位址加到 `trusted_proxies`。只有來自這些位址的
請求才會採信 `X-Forwarded-For`（登入節流與稽核紀錄用最右邊不屬於代理的位址）與
`X-Forwarded-Proto`（為 `https` 時 cookie 加上 `Secure` 並送出 HSTS）。例如 Caddy：

```
backup.example.com {
    reverse_proxy 127.0.0.1:8765
}
```

```yaml
trusted_hosts: [backup.example.com]
trusted_proxies: [127.0.0.1]
```

管理員密碼等同 root 權限（服務的 hooks 以 root 執行），請勿把網頁直接暴露在網路上。
連續輸錯 5 次會暫時鎖定該來源；重設密碼（`web passwd`）會讓所有已登入的瀏覽器登出。

### 兩步驟驗證與 Passkey

在設定頁可以加上：

- **驗證器 App（TOTP）**：用 Google Authenticator、1Password、Bitwarden 等掃描 QR code，
  輸入一次 App 顯示的 6 位數確認後啟用。之後登入要先輸入密碼，再輸入當下的驗證碼；每組
  驗證碼只能用一次，容許前後 30 秒的時間誤差，所以主機與手機的時間要正確（NTP）。
- **Passkey**：用裝置的指紋、臉部辨識或 PIN（或安全金鑰）直接登入，不需要密碼，也不再
  詢問驗證碼。Passkey 綁定建立時的主機名稱：用 `http://localhost:8765`（SSH tunnel，
  `backupctl web url` 顯示的網址）或反向代理的 HTTPS 網域都可以，但**不能用 IP 位址**
  （例如 `http://127.0.0.1:8765`）開啟，也不能用沒有 HTTPS 的區網名稱；不同主機名稱要
  各自建立。

變更密碼、新增或移除 Passkey、啟用或關閉兩步驟驗證，以及破壞性操作（套用還原、刪除快照等）
和設定 restic 密碼之前，都要先確認身分：輸入管理員密碼，或使用 Passkey。確認後的 5 分鐘內，
這個瀏覽器不必再確認。變更密碼或登入方式後，其他已登入的瀏覽器會登出。驗證碼與 Passkey
失敗和密碼錯誤共用同一個鎖定計數。

**只用 Passkey**：替目前的主機名稱建立 Passkey 之後，可以在設定頁按「移除密碼」。之後只能用
Passkey 登入與確認身分；驗證器 App 是密碼之後的第二步，會一併關閉。沒有密碼時，最後一把
Passkey 不能移除。之後想恢復密碼，可以在設定頁「設定密碼」（先用 Passkey 確認身分），或
在主機上執行 `sudo backupctl web passwd`。

設定存在 `/etc/homelab-backup-web/factors.json`（root、0600）。手機或 Passkey 遺失時，在
主機上查看或全部移除，之後只用密碼即可登入，再到設定頁重新設定。已經移除密碼時，要先用
`sudo backupctl web passwd` 設定新密碼：

```bash
sudo backupctl web 2fa status
sudo backupctl web 2fa reset
sudo backupctl web passwd   # 只用 Passkey 而 Passkey 遺失時
```

## 指令名稱

指令依操作對象分組，`backupctl --help` 列出全部。舊名稱在 1.5 前仍可使用：
會先印一行 `WARNING` 指出新名稱，再執行新指令。

| 舊名稱 | 新名稱 |
|---|---|
| `list` | `services` |
| `init` | `repo init` |
| `check` | `repo check` |
| `maintenance` | `repo maintain` |
| `unlock` | `repo unlock` |
| `delete-snapshot` | `snapshots delete` |
| `apply` | `restore apply` |
| `cleanup-restores` | `restore clean` |
| `config backup` | `config export` |
| `config restore` | `config import` |
| `docs`（離線 GUIDE.html 已移除） | `web url` |

服務 ID 剛好是 `delete`、`apply` 或 `clean` 時，`snapshots delete`、`restore apply`、
`restore clean` 會被當成指令；請改用 `backupctl snapshots -- delete` 或
`backupctl restore -- apply` 指定服務。

## 升級

已安裝的版本可直接升級至 GitHub Releases 的最新穩定版：

```bash
sudo backupctl upgrade
```

指令會下載最新 Release 的 `SHA256SUMS`，版本高於目前版本時才下載對應的
`homelab-backup-X.Y.Z.tar.gz`，核對 SHA-256 後解壓並執行其中的 `install.sh`
（它再執行 archive 內新版 binary 的 `install`）；
已是最新版或 Release 較舊時不做任何事，不會降版。checksum 與 archive 都透過
GitHub HTTPS 下載，校驗沿用 Release 的 `SHA256SUMS`，不另外提供獨立簽章信任根。
任一步驟失敗時暫存內容都會清除，目前版本維持不變。

1.1.0 也以同樣方式升級：它的 `upgrade` 只認得 archive 與單筆 `SHA256SUMS`，而每個
新版 archive 都保留 `install.sh`。

也可以依[下載、驗證並安裝](#1-下載驗證並安裝)的步驟手動升級。自行建置的版本可依
[開發文件](webui/README.md#開發與建置)重新建置後安裝。

舊版（Python）安裝可用同樣的方式直接升級：安裝器會把 Python launcher
換成指向 Go binary 的 symlink，timers、`/etc/homelab-backup`、state 與 repository
都沿用；舊的 Python release 先保留為 `previous`，下一次安裝時清除（含 venv 與其
helper image）。

安裝器只有在 binary、helper Dockerfile 與標籤、launcher 和 systemd units 全部準備完成後才
原子切換 `current`；失敗時目前版本仍維持啟用。

### 回到前一版

`upgrade` 不會降版。要回到前一版，用保留的 `previous` release 重新安裝：

```bash
sudo /usr/local/lib/homelab-backup/previous/backupctl install
```

從含網頁介面與任意 repository 的版本回到 1.2.1 或更早的版本時，先確認：

1. **config.yaml 要補回完整欄位。** 新版只要求 `host_id` 與 `repository`，其餘
   路徑有預設值；舊版要求每個路徑欄位都寫明，且必須有 `rclone_config`、不認得
   `repository_env_file`。回滾前依 `config.yaml.example` 把省略的欄位補回，否則
   舊版的 `validate` 與備份會拒絕這份設定。非 rclone 的 repository（本機、sftp、
   s3…）在舊版無法使用。
2. **新版匯出的設定封存不一定能由舊版匯入。** 沒有 `rclone.conf` 或含
   `repository.env` 的封存，舊版 `config import` 會在事前檢查就失敗，不會改動
   任何檔案；請用新版匯入，或在回滾前以舊版重新匯出。
3. **先停用網頁介面。** 舊版沒有 `web` 指令：

   ```bash
   sudo systemctl disable --now homelab-backup-web.service
   ```

   `/etc/homelab-backup-web/`（網頁設定與密碼）不受影響，再升級時沿用。

## 服務目錄與識別

服務 ID、顯示名稱與部署目錄彼此獨立。例如：

```text
/srv/stacks/
└── Minecraft/
    └── Advent of Ascension Plus-2026/
        └── backup.yaml
```

```yaml
version: 1
service: advent-of-ascension-plus-2026
name: "Advent of Ascension Plus-2026"
```

`service` 是用於 CLI、Restic tag 與本機 state 的穩定唯一 ID，只能包含英數、
`.`、`_`、`-`；可選的 `name` 是顯示文字，可在單字間使用單一空白。不同分類下
的 `service` 仍不得重複。快照會記錄 manifest 相對目錄供人工重建時參考；
repository 內的 manifest 本身不會取得 root 寫入授權。

## 解除安裝

停止並停用 timers、移除 systemd units、`backupctl`、已安裝 releases 與其
Docker helper images：

```bash
sudo backupctl uninstall
```

網頁介面服務也會一併停用並停止。

預設保留 `/etc/homelab-backup`、`/etc/homelab-backup-web`、`/var/lib/homelab-backup` 與
`/var/cache/homelab-backup`，方便稍後重新安裝。若確定連本機設定、密碼、state、
staging、restore workspace 與 cache 都不再需要，可明確要求清除：

```bash
sudo backupctl uninstall --purge
```

兩種模式都不會移除安裝器安裝的共用系統套件、遠端 Restic repository，
也不會刪除 `/srv/stacks` 或 `/srv/data`。執行中的手動 `backupctl` 程序仍在使用
release 時，解除安裝會拒絕刪除程式檔；網頁介面的任務仍在執行時，會列出它們的 unit 名稱。

## 備份目的地

`repository` 直接交給 restic，任何 restic backend 都可以使用：

| 目的地 | `repository` 範例 | 額外設定 |
|---|---|---|
| 本機磁碟、NAS 掛載 | `/mnt/backup/restic/server-a` | 無 |
| sftp | `sftp:backup@nas.lan:/srv/restic/server-a` | root 的 `~/.ssh` 金鑰與 `known_hosts` |
| rest-server | `rest:https://nas.lan:8000/server-a` | 無（帳密可寫在 URL，輸出時會遮蔽） |
| S3 相容、B2、Azure、GCS、Swift | `s3:https://s3.example.com/bucket/server-a` | `repository_env_file` |
| rclone remote（OneDrive 等） | `rclone:onedrive:Backups/restic/server-a` | `rclone_config` |

- `repository_env_file`（選填）：backend 憑證，例如 `AWS_ACCESS_KEY_ID`、`B2_ACCOUNT_KEY`。
  每行一個 `KEY=VALUE`，不處理引號或變數展開；檔案必須是 root-owned `0600`。
  `RESTIC_*` 密碼與 repository、`RCLONE_CONFIG`、`PATH`、`LD_*` 等不可在此設定。
  建議放在 `/etc/homelab-backup/repository.env`，`config export` 才會一併封存。
- `rclone_config`（選填）：只有 `rclone:` repository 需要。以
  `sudo rclone config --config /etc/homelab-backup/rclone/rclone.conf` 建立 remote，
  名稱需與 `repository` 中的 remote 相同；有設定時才需要 `rclone` 指令。
- 本機 repository 不可與 `staging_root`、`restore_root` 重疊，也不可被 path source 涵蓋。
- `sudo backupctl repo test` 以 `restic cat config` 測試連線：exit 0 表示可用，
  10 表示位置可連線但尚未 `init`，1 表示無法連線或密碼錯誤。

`services_root`、`password_file`、`staging_root`、`restore_root`、`state_root`、
`cache_root`、`lock_file` 與 `volume_helper_image` 省略時使用 `config.yaml.example`
註解中的預設值。注意：省略這些欄位的設定檔無法被 1.2.x 以前的版本讀取，
回滾到舊版前請先補回。

### 搬移或共用 repository

repository 的位置由 `config.yaml` 的 `repository` 決定。搬移本機 repository 時，先暫停使用它的備份與維護作業，再將整個目錄用 `tar` 打包、複製到新位置並解開。將 `repository` 改成新路徑，沿用原本的 repository 密碼。只有確認有殘留的舊鎖時，才執行 `sudo backupctl repo unlock`。

在新主機上安裝 backupctl，將 `repository` 指向同一個 repository，讓 `password_file` 指向存有原密碼的檔案，並設定新主機自己的 `host_id`。下列指令中的 `OLD` 是舊主機的 `host_id`，`SERVICE` 是要還原的服務名稱。

```bash
sudo backupctl snapshots --from-host OLD
sudo backupctl restore SERVICE --from-host OLD --yes
```

下載後依原本的還原流程檢查服務設定再套用。套用時會保留原有權限與數字 UID、GID，不會依新主機的帳號重新對應。

## 災難復原必要設定

封存內容為 `restic-password`、`config.yaml`，以及存在時的 `rclone/rclone.conf` 與
`repository.env`。還原會整個替換 `/etc/homelab-backup`。

在要保存 archive 的目錄執行（Git 模式需為 private Git repository 的工作目錄，例如
本專案的 private fork）：

```bash
sudo backupctl config export
```

Git 保存模式只在該目錄建立並提交加密 archive：

```text
configs/homelab-backup-configs.zip.age
```

另一模式在同一目錄產生 `homelab-backup-configs-YYYYMMDD-HHMMSS.zip.age`。

此指令只允許 root 執行。明文只會在 `/run` 的 root 專用暫存目錄中封裝，
離開暫存目錄前會先用貼入的 `ssh-ed25519` 或 `ssh-rsa` 公鑰經 `age`
加密，並先確認 `/run` 確實位於 tmpfs。Git 模式只提交密文，另一模式會產生
timestamped 密文。

`backupctl config export` 與 `backupctl config import` 是 binary 內建的子指令（1.1.0
之前的 release 以 `backup-configs.sh` 與 `restore-configs.sh` 提供，選項、提示與 exit
code 相同）。ZIP 封裝與驗證在同一程序內完成，需以輸出使用者身分執行的步驟（讀取、
發布、移除 archive）則以 `runuser` 執行同一個 binary；發布狀態不確定時 exit code 為
75。指令執行期間持有該 release 的 lease，主機不需要 Python。

邊界：這是全新專案，只支援目前的加密 archive，不包含舊明文設定或舊 archive
遷移流程。全域設定、`backup.yaml` 與 snapshot inventory 都使用目前唯一的
`version: 1`；不處理升級或舊版 fallback。

從預設加密檔（目前目錄的 `configs/homelab-backup-configs.zip.age`）放回系統，依提示
貼入 SSH 私鑰並解密：

```bash
sudo backupctl config import
```

非互動執行時需明確加上 `--yes`：

```bash
sudo backupctl config import --yes \
  /safe/path/configs.zip.age
```

換 KEY 不必重新讀取目前系統設定。輸入舊私鑰解密，接著貼入新公鑰：

```bash
sudo backupctl config export --rotate configs/homelab-backup-configs.zip.age
```

指令會先以舊私鑰解密並驗證 archive 內容，再以新 age KEY 加密並原子替換。
私鑰只直接傳給 `age`，不放入參數、環境變數或一般磁碟。

## 支援與安全邊界

- 僅支援 Linux；path source 可位於 Linux 可存取、包含 NTFS 在內的 filesystem。Compose／volume 模式需要
  本機 rootful Docker 或 Podman；`files` 為純檔案模式。
- 受 root 保護的本機 `backup.yaml` 授權其中宣告的確切 path；控制路徑不可經過
  symlink，資料來源以固定 descriptor 開啟且拒絕 nested mount。資料樹可由容器
  UID/GID 擁有。
- NTFS 能保存的 UID/GID、mode、ACL、xattr、symlink 與 hardlink 語意取決於驅動
  與掛載選項，不保證能完整重建 POSIX metadata。
- 支援普通檔案、目錄、symlink、ACL、xattr 與 payload 內 hardlink。來源目錄內的 FIFO、
  socket 與 device node 會原樣複製，不會讓備份失敗；socket 還原後不會重建，由服務啟動時
  自行產生。來源路徑本身必須是檔案、目錄或 symlink；單一檔案來源同樣保留 ACL 與 xattr。
  Path source 還原會保留原始數字 UID/GID、mode、mtime、ACL 與 xattr。例外是 Compose files 與
  `compose.env_file` 這類控制檔：一律發布為 root:root，保留 snapshot 的 mode（去除
  group／world write 與 setuid／setgid／sticky）與 mtime；`--restore-manifest` 發布的
  `backup.yaml` 固定為 root-only `0600`。
- 以 ext4 與 Btrfs 為支援對象；staging、restore 與資料路徑不依 filesystem 類型阻擋，
  其他 filesystem 能否完整保存 metadata 取決於該 filesystem 本身。
- `stop`、`hooks`、`external` 會拒絕已知 Docker writer；`live`、`files`
  與未完整受 Btrfs snapshot 保護的來源只提供 `best-effort` 一致性。
- 不支援 remote/rootless 容器引擎與來源內 nested mount。NFS、autofs、FUSE、ZFS
  等非 Btrfs filesystem 可作一般 file-level、best-effort path source；斷線或
  automount 尚未就緒時不保證可用，metadata 與 POSIX 語意取決於 filesystem
  及 mount options，且不提供 snapshot consistency。
- 所有 Compose YAML、`compose.env_file`、Restic 密碼、rclone 設定與 `repository_env_file` 必須是
  root-owned、不可 group/world write 的普通檔案，且不可為 symlink。Compose
  不載入隱含 `.env` 或外部 `COMPOSE_*` 設定；需要插值時必須在 manifest 明確設定：

  ```yaml
  compose:
    files: [compose.yaml]
    env_file: compose.env
  ```
- Actions 依 `actions.backup`／`actions.restore` 分組；每項必須擇一使用不經
  shell 的 `command` argv，或由 `/bin/bash -euo pipefail -c` 執行的 inline
  `script`，並指定 `run_as`。密碼或 token 不可放入 argv。
  `actions.backup` 可選的 `skip_if_not_running: <容器名稱>`（或名稱清單）會在
  執行前檢查容器；只有確定容器不存在或未執行時才略過該 action 並記錄警告，備份照常
  進行但標記為 best-effort，例如服務已停用時的 `docker exec ... pg_dump`。無法判斷
  容器狀態（例如 Docker daemon 無回應）時仍會執行 action 並警告。`actions.restore`
  不接受此欄位。
  完整欄位、writer 判定與 Btrfs 限制請見網頁介面的指南。

## 單檔加密備份

在 Linux 上下載對應架構的 `backupctl` 執行檔後，可直接建立、查看及解開備份。這三個指令不需要安裝、設定檔或外部工具，也不要求 root。若要讀取受保護的檔案，或在還原時保留原始 UID、GID 並建立裝置檔，請使用 `sudo`。

```bash
sudo ./backupctl archive create /mnt/photos /home/me/notes.txt -o photos.tar.gz.age
sudo ./backupctl archive extract photos.tar.gz.age --to /tmp/out
./backupctl archive list photos.tar.gz.age
```

建立時須在終端機輸入兩次相同的通關密語，查看及解開時各輸入一次。備份檔須使用新檔名，解開的目的地須為新目錄或空目錄。絕對路徑會移除開頭的 `/`，例如 `/mnt/photos` 會還原到 `/tmp/out/mnt/photos`。

備份採用標準的 age 加密與 tar.gz 格式。如果還原主機只有 `age` 和 GNU `tar`，可在空目錄裡執行下列指令。GNU tar 預設只還原 `user.*` 延伸屬性。如需還原其他延伸屬性（包含 POSIX ACL），請加上 `--xattrs-include='*'` 並使用具備所需權限的帳號。 [GNU tar 手冊](https://www.gnu.org/software/tar/manual/html_node/Extended-File-Attributes.html)

```bash
age -d photos.tar.gz.age | tar --xattrs -xzpf -
```

## 手動備份與空間保護

```bash
sudo backupctl backup minecraft
sudo backupctl backup advent-of-ascension-plus-2026
```

Palworld 零停機範例可參考 `examples/palworld.backup.yaml`。若其中宣告的資料 path
本身是 Btrfs subvolume，`snapshot` 會從唯讀 filesystem snapshot staging；若只是
普通目錄，仍會直接 staging，偵測到 writer 時整份備份會標為 `best-effort`。

非 Docker 服務或一般主機檔案可使用明確的純檔案模式；完整範例見
`examples/files.backup.yaml`：

```yaml
consistency:
  mode: files

actions:
  backup:
    before:
      - name: quiesce-service
        command: [/usr/local/sbin/example-backup-quiesce]
        timeout: 60
        required: true
        run_as: root
    finally:
      - name: resume-service
        command: [/usr/local/sbin/example-backup-resume]
        timeout: 60
        required: true
        run_as: root

sources:
  paths:
    - id: data
      path: /srv/example
  volumes: []
```

`files` 禁止 `compose` 與 Docker volume，不執行 Docker writer 偵測。Actions
仍依各自的 backup／restore 生命週期執行，但 inventory 一律保守標示為
`best-effort`。Files mode 不啟停外部服務且不可搭配 `--start`；若 actions
協調外部服務，命令必須自行保存並恢復原始狀態。

備份會在來源靜止後保守估算 path 與 Docker volume 的 staging 大小，並要求
staging filesystem 至少保留 1 GiB。空間不足時預設中止；只有人工操作可明確
放行，排程 `run-due` 不會自動略過保護：

```bash
sudo backupctl backup minecraft --allow-low-space
```

## 還原全部服務

現有部署已有受保護的本機 manifest 時，可互動選取並直接套用：

```bash
sudo backupctl restore --apply --start
```

非互動式套用所有既有服務：

```bash
sudo backupctl restore --all \
  --restore-manifest --apply --start --yes
```

安全政策：只要 stdin 不是 TTY，所有 `restore`（包含只下載、不加
`--apply`）都必須明確指定 `--yes`。

還原前會列出完整 plan，包含每個 path target、Docker volume 與
existing/rebuild mode。`--yes` 只確認執行，不授權新路徑，也不會略過空間保護。
現有部署必須通過本機 manifest 交叉驗證；snapshot manifest 不能改寫目標。

只有實際 `restore --apply` 或 `backupctl restore apply` 會執行
`actions.restore`；只下載 snapshot 不執行。固定順序為
`before → 還原資料 → after → finally → 恢復服務 → on_success`，失敗則在
`finally` 後執行 `on_failure`，再停止 action 額外啟動的 containers 並完成
rollback／服務狀態協調。資料已寫回後若 required action 失敗，Compose 應用
維持停止，避免以半還原狀態重新接受寫入。

PostgreSQL 不停機 logical dump 與自動 `pg_restore` 的完整設定見
`examples/postgres.backup.yaml`。

全新服務必須使用兩階段流程。先只下載，審核 `_meta/backup.yaml`，再將它以
root-only 權限安裝到 `services_root` 下的預定服務目錄：

```bash
sudo backupctl restore minecraft

sudo install -d -o root -g root -m 0700 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml

sudo backupctl validate
sudo backupctl restore apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes
```

若 `_meta/inventory.json` 中有 `present: true` 的 Compose volume，請核對其
`actual_name` 與還原的 Compose 設定。套用時會先發布已驗證的 Compose files，
再以 `docker compose config --format json` 解析實際名稱、`driver`、
`driver_opts` 與 labels。工具只執行 `docker volume create` 建立需要還原的
named volume，補上 Compose identity 與本次操作 ownership labels，驗證結果
與 snapshot inventory 一致後才還原資料；這個階段不建立 image、container
或 network。

`external: true` 的 volume 不由 Compose 建立，而且無法納入 rebuild 的安全
rollback，因此不支援由這個流程直接覆寫；請將它視為獨立管理的 exact `name`
來源，審核其還原與失敗復原方式後另行處理。

請以實際輸出的 restore ID 與審核後選定的服務目錄取代範例值。只有部分 target
存在的混合狀態一律拒絕。歷史 snapshot、刪除與 restore workspace 清理方式請見
網頁介面的指南。災難復原所需的步驟都寫在本 README，主機無法開啟網頁時也能照做。

## 安裝器與 Release 發布

Release 另附 `homelab-backup-X.Y.Z.tar.gz` 與其 `SHA256SUMS`，供 `backupctl upgrade`
使用。手動使用 archive 時，先在下載目錄執行 `sha256sum --check SHA256SUMS`，
解壓後進入 `homelab-backup-X.Y.Z`，再執行 `sudo ./install.sh`。此腳本會依主機架構
選擇 archive 內的 binary 並執行 `install`。從 Git checkout 安裝請走[開發與建置](webui/README.md#開發與建置)流程。

`backupctl install` 會：

1. 確認 `systemctl` 可用，再用支援的套件管理工具補裝缺少的必需與建議工具；
2. 在 `/usr/local/lib/homelab-backup/releases/release.XXXXXX` 組出新的 release：
   複製正在執行的 binary 本身並確認其 `--version`，寫入 `.lease`、嵌入的 helper
   Dockerfile 和 per-release helper image 標籤（`volume-helper-image`）。
   容器引擎可用時會嘗試建置並測試 image；失敗時會在首次使用具名 volume 時重試；
3. 建立 `/etc/homelab-backup` 等目錄、產生 restic 密碼與 `config.yaml.example`；
4. 先換上 systemd units，再把 `/usr/local/sbin/backupctl` 原子改成指向新 release
   binary 的 symlink，最後原子切換 `current`（舊 release 成為 `previous`）；
5. 清除既不是 `current` 也不是 `previous`、且沒有程序持有 lease 的舊 release 與其
   helper image。

`backupctl` 從 release 目錄執行時會自行對該 release 的 `.lease` 取得 shared
`flock`，並使用該 release 的 helper image 標籤與 Dockerfile；helper image 被
`docker image prune -a` 清掉時會自動重建。因此升級途中已在執行的 `backupctl`
（包含舊版 Python 實作）不受影響，其 release 會保留到它結束後的下一次安裝。

維護者推送與 `internal/version/version.go` 的 `Version` 相同的 `vX.Y.Z` 標籤後，
GitHub Actions 會在 CI 全數通過時建置兩種架構的 binary、以
`scripts/build-release-archive.sh` 組出 archive，自動建立 Release、產生 release
notes，並附上 archive 與 `SHA256SUMS`、兩個 binary 與 `backupctl-SHA256SUMS`。
binary 的 checksum 另放一個檔案，因為 1.1.0 的 `backupctl upgrade` 只接受恰好一筆
archive 記錄的 `SHA256SUMS`。一般 push 與 pull request 只執行 CI，不會發布。

升版時修改 `internal/version/version.go` 的 `Version`。提交並確認 CI
通過後，建立完全相同版本的 `vX.Y.Z` tag 並推送；Release workflow 會拒絕 tag 與
`Version` 或 binary `--version` 不一致的發布。
