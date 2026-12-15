# 網頁介面、設定檔編輯器與存取安全

`backupctl` 內建 Vue 3 + Element Plus 網頁介面，預設只監聽 `127.0.0.1:8765`。

## 啟動與連線

在備份主機設定至少 12 個字元的管理員密碼，啟動服務並查看網址：

```bash
sudo backupctl web passwd
sudo systemctl enable --now homelab-backup-web.service
sudo backupctl web url
```

若瀏覽器在另一台電腦，請在該電腦建立 SSH tunnel（將帳號與主機換成實際值），保持連線並開啟 <http://localhost:8765/>：

```bash
ssh -N -L 8765:127.0.0.1:8765 使用者@備份主機
```

## 功能頁面

- **首次設定精靈**：`config.yaml` 尚未建立或仍是安裝時寫入的範例時，引導填寫 `host_id`、`services_root` 與備份目的地、設定 Restic 密碼與憑證、測試連線並視需要執行 `repo init`、建立第一個服務、執行首次備份與啟用排程。
- **儀表板**：顯示主機與 repository 摘要、全域鎖狀態、各服務的排程／上次結果／下次執行／「逾期未成功」警示，以及四個 systemd timers 與網頁服務的狀態開關和最近 journal；`homelab-backup.timer` 需至少有一個服務成功備份過才能從網頁啟用，未啟用時會顯示醒目提醒。
- **快照**：依服務篩選並列出主機在 Restic repository 中的 snapshots。本機沒有 `backup.yaml` 的服務快照也會列出並標示「缺少 backup.yaml」，勾選「只顯示缺少 backup.yaml」可只看這些快照（災難復原時用來找出要從快照重建的服務）。查詢時使用 `--no-lock`、不取得全域鎖，因此備份進行中也能瀏覽；同時只會執行一個查詢，逾時為 60 秒。可對單一快照執行「下載還原」或「刪除」（可選擇立即 `prune`）。
- **任務**：從網頁啟動固定清單的維護任務，包含立即備份（全部或指定服務）、`validate`、測試／初始化／檢查 repository、`repo maintain`、`repo unlock` 與「下載還原」（只下載到 `restore_root`，不覆寫服務資料）。可即時查看輸出及取消執行中的任務。
- **還原**：列出已下載到 `restore_root` 的還原複本，可執行「套用」（覆寫服務資料，並可勾選套用後啟動 Compose stack，相當於 `restore apply --start`）或「刪除」（相當於 `restore clean`）。本機還沒有 `backup.yaml` 的服務會標示「缺少 backup.yaml」並提供「審核 backup.yaml」：先顯示快照裡 `_meta/backup.yaml` 的完整內容、安裝位置與 SHA-256，勾選已檢查並確認後才安裝（相當於 `restore install-manifest --sha256`，不會覆寫既有檔案），之後即可套用。
- **排程**：集中查看並修改各服務的 `cron`、啟用狀態、`retry_after` 與 `max_lateness`，並預覽接下來 5 次執行時間（依伺服器時區計算）；儲存時只改寫 `schedule:` 區塊，保留 `backup.yaml` 其餘內容與註解。各服務的「立即執行」可手動備份，即使服務排程或 `homelab-backup.timer` 停用也能使用。
- **儲存**：設定 Restic 密碼檔（只寫入密碼檔，不會變更現有 repository 金鑰，適合接回既有 repository）、`repository_env_file` 的環境變數憑證（S3、B2 等）及 `rclone` remote。這些秘密只能寫入，網頁讀不回內容，只會顯示已設定的 key 名稱或 remote 名稱。
- **通知**：新增、測試、修改、停用與刪除 `alert.webhooks` 中的 webhook，全部在這一頁完成。填好類型與網址後可先「傳送測試通知」，測試只使用畫面上的內容，不會寫入任何檔案，備份進行中也能測試；確認收到後再儲存，會一次寫好網址檔（root 擁有、`0600`）與 `config.yaml` 中的這一個 webhook。網址與選填的 HTTP 標頭（例如 `Authorization`）是祕密，寫入後讀不回內容；編輯時網址留空即沿用原本的網址檔。
  - 儲存只改寫這一個 webhook 的區塊，`config.yaml` 的其他設定與註解都會保留（被修改的 webhook 區塊內的註解除外），舊版本保留為 `.bak`。因此其他分頁同時修改別的設定不會互相覆蓋；同一個 webhook 若已在別處改過，則會拒絕寫入。
  - **healthchecks** 也在這一頁設定：填入 ping 網址、測試後儲存，會寫好 `alert.notify_url_file` 與網址檔。測試送到 `/log` 端點，只在該檢查留下一筆 Log，不改變檢查狀態、也不觸發告警；沒有此端點的舊版自架服務會顯示測試失敗，仍可直接儲存。
  - webhook 若以單行寫法（`webhooks: [{…}]`）撰寫，網頁無法就地修改，也不會寫入任何內容；請先在設定編輯器開啟 `config.yaml` 並儲存一次，改寫成一般格式（註解會消失）。
- **rclone remote 精靈**：依 `rclone` 自己的非互動設定問題逐題引導填寫，支援所有 backend。需要 OAuth 的服務（如 OneDrive、Google Drive）開啟授權網址登入後，瀏覽器會停在打不開的 `http://localhost:53682/?code=…`，把整段網址貼回網頁即可，備份主機本身不需安裝瀏覽器。需要 `rclone` 1.56 以上；也可改貼 `rclone config show NAME` 的輸出。
- **設定**：開啟內建設定檔編輯器（見下一節）。
- **稽核紀錄**：可在設定頁前往查看登入、任務執行、設定與秘密檔寫入（記錄舊版本備份檔名，不記內容）與 timer 切換紀錄（`/var/lib/homelab-backup/web/audit.log`）。
- **帳號與安全**：在「設定」頁變更管理員密碼（其他已登入的瀏覽器會登出），以及設定兩步驟驗證（TOTP）與 Passkey。

## 設定檔編輯器

設定檔編輯器可建立、修改與驗證全域 `config.yaml` 及各服務的 `backup.yaml`（涵蓋 Cron、retention、六種一致性模式 `stop`、`hooks`、`external`、`live`、`snapshot`、`files`、path／volume sources，以及 `actions.backup` 與 `actions.restore` 五階段指令、inline Bash script 與安全說明）。

編輯器提供兩種模式：

- **伺服器設定**：進入頁面時載入主機上的檔案清單。開啟服務的 `backup.yaml` 後，編輯器可掃描該服務目錄，讓你選擇 Compose 檔案並在「備份來源與分組」按下「從伺服器檔案建立」挑選目錄與規則；也可手動輸入 Compose 路徑，伺服器寫入前會檢查填寫的 Compose 檔案與環境檔是否可用。選取 Compose 控制檔時，來源分組會建立精確的檔案來源。`backup.yaml` 會自動保存於 snapshot 的 `_meta/backup.yaml`。儲存前會預覽差異；**整份存檔會移除 YAML 註解**，若只想調整排程與重試設定，建議改用「排程」頁。
  - **擁有者與權限**：開啟或儲存時若 `services_root`、服務目錄或控制檔的擁有者／權限不安全，會以對話框一次列出需要執行的 `chown`／`chmod` 指令，執行後可按「重試」。伺服器不會自行變更權限；`services_root` 的上層目錄可能與其他程式共用，不提供指令。
  - **從 Compose 帶入**：新建 `backup.yaml` 時，會依服務目錄的 Compose 檔案（含 override 與 `.env` 的 `COMPOSE_FILE`）預先填入 Service ID、Compose files、環境檔、服務目錄內的 bind mount／設定檔與 named volumes。Path source 依類別命名：`compose` 是 Compose 檔案；`config` 是服務目錄第一層的掛載檔案、`*.env` 與路徑含 `config` 的項目；其餘為 `data`。每個 source 只能有一個路徑；有多個 `config` 或 `data` 時，同類全部命名為 `<類別>-<服務名稱>`（如 `data-db`）：只有一個 Docker 服務使用時用該服務名稱，專案的環境檔與多個服務共用的項目則用這份設定的 Service ID。同一個服務有多個同類項目時再加上檔案或目錄名稱（如 `data-web-uploads`）；仍重複才加編號。編輯既有設定時，來源路徑與 volumes 會有輸入建議，也可按「從 Compose 加入缺少的來源」。伺服器只靜態解析檔案、不呼叫 Docker；`include`、`extends`、匿名 volume、服務目錄外的路徑與無法解析的變數不會帶入，頁面會列出；`build` context 也不會自動加入。
  - **多個 Compose 檔案與服務**：一份 `backup.yaml` 對應一個 Compose project；`compose.files` 可列多個檔案依序合併，專案內所有服務一起處理。各自獨立的 project 請放在不同目錄並各建一份 `backup.yaml`。
- **本機 YAML**：可在瀏覽器獨立建立、匯入及下載 `config.yaml` 或 `backup.yaml` 草稿。需要從檔案清單分組時，可在目標主機的服務目錄執行 `backupctl inventory`（不需 root 權限），再貼上或匯入輸出的 JSON Lines；來源分組會讀取並更新現有的 Path sources。`inventory` 只輸出相對路徑和檔案類型，不讀取內容，也不跟隨 symlink。

### 資料庫備份還原腳本

新建 `backup.yaml` 時預設使用 `live` 模式，並依 Compose 的 image 為下列資料庫加入 `actions.backup.before`（dump）與 `actions.restore.after`（匯入）。既有設定可在「模式與執行指令」按「加入資料庫備份還原腳本」，不會變更原本的模式。

| 資料庫 | 支援的 image | 內容與限制 |
|---|---|---|
| PostgreSQL | `postgres`、`postgis/postgis`、`pgvector/pgvector` | 角色與所有資料庫（`pg_dump`）；各資料庫分別一致 |
| MySQL／MariaDB | `mysql`、`mariadb` | 所有資料庫與帳號（不含 root 與 MariaDB roles）；MyISAM 等非交易式資料表不保證一致。root 使用隨機密碼時，改用應用程式帳號，只備份它能存取的資料庫，不含帳號 |
| MongoDB | `mongo` | 所有資料庫與使用者；`mongodump` 期間若持續寫入，不保證是同一時點 |
| SQL Server | `mcr.microsoft.com/mssql/server` | 所有使用者資料庫與 SQL logins；不含 server roles、Agent jobs 與 TDE 憑證 |
| Redis／Valkey | `redis`、`valkey/valkey`（有掛載 `/data` 時） | 備份前執行 `BGSAVE`，再複製 `/data`，還原不需腳本。密碼須在容器環境變數 `REDISCLI_AUTH`、`REDIS_PASSWORD` 或 `VALKEY_PASSWORD`；失敗只警告並標為 `best-effort`。啟用 AOF 時請改用 `stop` |

- Dump 存放在服務目錄的 `backup-dumps/<Docker 服務名稱>/`，並加入 path source `database-dumps`。資料庫的原始資料目錄或 volume 不再列入來源（Redis／Valkey 除外），避免還原到不一致的檔案。若同一個 volume 或目錄還有其他服務的資料，只排除資料庫的子目錄。
- 還原到新主機時，會依備份時的擁有者與權限重建服務目錄內的資料庫 bind mount；服務目錄外的請先自行建立。PostgreSQL 自訂 tablespace 需自行處理。
- 還原會刪除並重建 dump 內的資料庫；備份後才新增的資料庫會保留。
- 帳密只在容器內從環境變數或 `*_FILE` 讀取，不會寫入 `backup.yaml`。備份時資料庫容器必須執行中，否則備份失敗。資料庫名稱只支援英數、`.`、`_`、`-`。
- 其他資料庫 image（Bitnami、LinuxServer、TimescaleDB、Immich 的 PostgreSQL 等）不會產生腳本，頁面會提醒；請自行加入 actions 或改用 `stop`。
- 腳本內含 Compose 檔名；變更 `compose.files` 或 `compose.env_file` 後，請刪除這些 actions 再重新加入。若刪除後不再使用腳本，請在「備份來源與分組」按「從 Compose 加入缺少的來源」，恢復備份原始資料檔。正式使用前請先測試一次還原。

瀏覽器無法驗證主機檔案權限、filesystem 邊界、Compose 插值、Docker volume 或 action executable。儲存後可在目標主機執行驗證：

```bash
sudo backupctl validate
```

### 寫入保護機制

從網頁寫入設定檔時：

1. 透過 ETag（`If-Match`）偵測併發變更：檔案載入後若已被 CLI、其他分頁或瀏覽器修改，會拒絕覆寫並保留草稿。編輯 `config.yaml` 時可按「併入最新變更並比對」：別處改過的欄位採用伺服器上的值，只有你改過的欄位保留草稿，兩邊都改過的欄位保留草稿並列出供確認；webhook 與 healthchecks 一律以伺服器上的為準（在「通知」頁管理）。
2. 內容必須通過伺服器端驗證才會寫入。
3. 備份、檢查或維護任務正持有全域鎖時，寫入 `config.yaml`、服務的 `backup.yaml` 與儲存憑證會拒絕覆寫（瀏覽器會保留編輯器草稿並於鎖釋放後重試）；只改排程（啟用、停用或 cron）不需等待全域鎖，因為排程不影響快照內容與還原。
4. 寫入前會將舊版本備份至同目錄的 `檔名.bak.時間`（保留最新 5 份），新檔以 `0600` 原子寫入。

### 破壞性操作確認

在快照頁刪除快照（`snapshots delete`）或於還原頁套用還原（`restore apply`）／安裝審核過的 backup.yaml（`restore install-manifest`）／刪除已下載還原（`restore clean`）時，必須重新驗證管理員身分（輸入管理員密碼或使用 Passkey），並輸入對應服務名稱（刪除已下載還原則輸入 `delete`）作為確認。

## 任務執行機制

網頁觸發的任務預設透過 `systemd-run` 啟動為獨立 transient unit（`homelab-backup-task-<ID>.service`，需要 systemd 240 以上），重新啟動或升級 `homelab-backup-web.service` 不會中斷執行中的任務；取消任務等同於終端機按 `Ctrl-C`，CLI 會照常執行清理與 rollback。

- 網頁只能啟動預先定義的固定任務，不接受任意指令或參數。
- 同時只允許一個會寫入或取得全域鎖的任務執行（`validate` 與 `repo test` 除外）；`repo check` 與 `repo maintain` 一律帶 `--no-wait`，不會排在執行中的備份後面。
- 另一個備份、檢查或維護正在持有全域鎖時，會寫入的任務會直接拒絕，不會在背景排隊。
- 任務紀錄與稽核日誌存放於 `/var/lib/homelab-backup/web/`（`tasks/` 保留最近 200 筆或 30 天；`audit.log` 滿 1 MiB 輪替一次）。
- 沒有 systemd 的環境（例如容器內測試）可改用 `sudo backupctl web serve --task-backend=child`；此時任務為網頁程序的子程序，停止網頁服務時會先送出中斷訊號並最多等待 20 秒讓任務清理結束。

## 網頁設定檔（`web.yaml`）與反向代理

網頁服務設定檔位於 `/etc/homelab-backup-web/web.yaml`（檔案或目錄不存在時使用預設值）。它與管理員密碼雜湊、2FA/Passkey 設定放在獨立目錄，因為 `backupctl config import` 會整個替換 `/etc/homelab-backup`。

```yaml
listen: 127.0.0.1:8765
idle_timeout: 15m        # 1m～24h；背景輪詢不算使用者活動
session_max_age: 12h     # 登入後最長有效時間（最長 720h）
allow_remote: false      # 非 loopback 位址需 true（HTTPS），或明確寫 insecure（不加密）
tls_cert_file: ""        # 沒有可用憑證時自動改用自簽憑證
tls_key_file: ""
trusted_hosts: []        # 瀏覽器使用的 Host 名稱或 IP（反向代理、0.0.0.0 時必填）；其他 Host 一律回 421
trusted_proxies: []      # 反向代理的 IP 或 CIDR，例如 [127.0.0.1]
```

- **自動重新載入憑證**：TLS 憑證檔案更新（例如 ACME 自動續期）後會自動重新載入，不必重啟服務；若新憑證無法載入會沿用舊憑證並於 journal 記錄錯誤。
- **自簽憑證**：`allow_remote: true` 且監聽非 loopback 位址時一律使用 HTTPS。未設定憑證，或設定的憑證檔不存在、無法載入或已過期時，會自動改用自簽憑證；憑證檔恢復正常後自動切回，不必重啟。只監聽 loopback 且未設定憑證時維持 HTTP，供 SSH tunnel 與反向代理使用。
  - 自簽憑證與私鑰存放於 `/etc/homelab-backup-web/self-signed.pem`（root、`0600`），效期 2 年，到期前 30 天內自動更新，`trusted_hosts` 或 `listen` 新增名稱時也會重新產生。
  - 瀏覽器會顯示憑證警告；接受前請核對 SHA-256 指紋與 `sudo journalctl -u homelab-backup-web.service` 中的紀錄一致。
  - 瀏覽器可能拒絕在有憑證警告的頁面使用 Passkey；只用 Passkey 登入時請使用受信任的憑證，或改由 SSH tunnel 連線並以 `sudo backupctl web passwd` 設定密碼。
  - 曾以正式憑證連線的瀏覽器會記住 HSTS，憑證失效改用自簽憑證後可能無法略過警告，需修復正式憑證或改用 SSH tunnel。
- **登入與閒置自動登出**：由伺服器端決定 session 生命週期，瀏覽器在 `idle_timeout` 內無使用者操作便會失效（背景輪詢不刷新活動時間）；前端依伺服器時間顯示倒數並在到期前提醒延長或登出。
- **安全警告**：管理員密碼等同 root 權限（`backup.yaml` 的 actions 可由 root 執行），請勿將網頁介面直接暴露在公網。連續驗證失敗 5 次會暫時鎖定該來源；重設密碼（`sudo backupctl web passwd`）會使所有已登入的瀏覽器登出。

### 反向代理範例

放在反向代理（Caddy、Traefik、Nginx 等）後面時，`listen` 建議維持 `127.0.0.1:8765`，將對外存取的網域名稱填入 `trusted_hosts`，代理伺服器 IP 或 CIDR 填入 `trusted_proxies`。只有來自 `trusted_proxies` 的請求才會採信 `X-Forwarded-For`（取最右邊不屬於信任代理的位址作為來源紀錄與節流依據）與 `X-Forwarded-Proto`（為 `https` 時為 session cookie 加上 `Secure` 並送出 HSTS）。

Caddy 範例：

```text
backup.example.com {
    reverse_proxy 127.0.0.1:8765
}
```

對應的 `/etc/homelab-backup-web/web.yaml`：

```yaml
trusted_hosts: [backup.example.com]
trusted_proxies: [127.0.0.1]
```

## 兩步驟驗證與 Passkey

在「設定」頁可設定以下登入保護：

- **驗證器 App（TOTP）**：使用 Google Authenticator、1Password、Bitwarden 等掃描 QR code，輸入一次 6 位數驗證碼確認後啟用。之後登入要先輸入管理員密碼，再輸入當下的驗證碼；每組驗證碼只能使用一次，容許前後 30 秒誤差，請確保主機與手機時間已透過 NTP 同步。
- **Passkey**：使用裝置指紋、臉部辨識、PIN 或硬體安全金鑰直接登入，不需密碼與 TOTP 驗證碼。Passkey 綁定建立時的主機名稱：可用 `http://localhost:8765`（SSH tunnel、`sudo backupctl web url` 顯示的網址）或反向代理的 HTTPS 網域，但**不能使用 IP 位址**（例如 `http://127.0.0.1:8765`），也不能使用沒有 HTTPS 的區網名稱；不同主機名稱需各自註冊 Passkey。

變更密碼、新增或移除 Passkey、啟用或停用兩步驟驗證、設定 restic 密碼以及執行破壞性操作前，皆需重新確認身分（輸入管理員密碼或驗證 Passkey）。確認後 5 分鐘內，同一瀏覽器不需重複確認。變更密碼或登入方式後，其他已登入的瀏覽器會強制登出。驗證碼與 Passkey 失敗次數與密碼錯誤共用同一個鎖定計數。

**只用 Passkey**：為目前主機名稱註冊 Passkey 後，可在設定頁按下「移除密碼」。之後只能以 Passkey 登入與確認身分，TOTP 驗證器也會一併關閉；沒有密碼時最後一把 Passkey 無法移除。若想恢復密碼，可在設定頁「設定密碼」（先用 Passkey 確認身分），或在主機上執行 `sudo backupctl web passwd`。

### 遺失裝置復原

登入方式設定存放在 `/etc/homelab-backup-web/factors.json`（root、`0600`）。手機或 Passkey 遺失時，可於主機查看狀態或全部清除；若先前已移除密碼，需一併重新設定密碼：

```bash
sudo backupctl web 2fa status
sudo backupctl web 2fa reset
sudo backupctl web passwd   # 僅限已移除密碼且 Passkey 遺失時
```
