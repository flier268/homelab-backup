# 設定與安全邊界

本文件說明全域設定 `config.yaml`、服務清單 `backup.yaml`、備份目的地、六種一致性模式、支援範圍與安全邊界。

## 備份目的地與全域設定

`repository` 直接交給 Restic，支援所有 Restic backend：

| 目的地 | `repository` 範例 | 額外設定 |
|---|---|---|
| 本機磁碟、NAS 掛載 | `/mnt/backup/restic/server-a` | 無 |
| sftp | `sftp:backup@nas.lan:/srv/restic/server-a` | root 的 `~/.ssh` 金鑰與 `known_hosts` |
| rest-server | `rest:https://nas.lan:8000/server-a` | 無（帳密可寫在 URL，輸出時會遮蔽） |
| S3 相容、B2、Azure、GCS、Swift | `s3:https://s3.example.com/bucket/server-a` | `repository_env_file` |
| rclone remote（OneDrive 等） | `rclone:onedrive:Backups/restic/server-a` | `rclone_config` |

### `config.yaml` 欄位與預設值

全域設定位於 `/etc/homelab-backup/config.yaml`，目前 `version` 固定為 `1`，僅 `host_id` 與 `repository` 為必填；下列路徑與設定省略時採用預設值（完整註解見 [config.yaml.example](../config.yaml.example)）：

| 欄位 | 預設值／說明 |
|---|---|
| `services_root` | `/srv/stacks` |
| `password_file` | `/etc/homelab-backup/restic-password` |
| `staging_root` | `/var/lib/homelab-backup/staging` |
| `restore_root` | `/var/lib/homelab-backup/restores` |
| `state_root` | `/var/lib/homelab-backup/state` |
| `cache_root` | `/var/cache/homelab-backup/restic` |
| `lock_file` | `/run/homelab-backup/backupctl.lock` |
| `volume_helper_image` | `homelab/volume-rsync:1`（安裝器建立的 release 會依各版本加上 release tag） |
| `docker_command` | `docker`；使用 Snap Docker 可設為 `/snap/bin/docker`，rootful Podman 可設為 `podman` |
| `repository_env_file` | 選填；存放 S3、B2 等環境變數憑證，每行一個 `KEY=VALUE`，不處理引號或變數展開，必須為 root-owned `0600`。`RESTIC_*`（密碼與 repository）、`RCLONE_CONFIG`、`PATH`、`LD_*` 等敏感變數不可在此設定。建議放在 `/etc/homelab-backup/repository.env`，`backupctl config export` 才會一併封存 |
| `rclone_config` | 選填；僅 `rclone:` repository 需要。可以 `sudo rclone config --config /etc/homelab-backup/rclone/rclone.conf` 或於 Web UI 精靈建立，remote 名稱需與 `repository` 一致 |
| `rclone.bwlimit` | 選填；傳給 rclone 的頻寬限制字串 |
| `check.read_data_subset` | 建議設為 `5%` 等抽樣比例，供 `repo check` 驗證資料塊 |
| `alert` | 選填；`max_success_age`、`max_lock_age`（預設 `13h`，高於 12 小時 unit timeout）、`notify_url_file`（root-owned `0600` 的 https healthchecks ping URL）與 `webhooks`（事件通知，見下方） |

注意事項：

- 本機 repository（`/path` 或 `local:/path`）不可與 `staging_root`、`restore_root` 重疊，也不可被 path source 涵蓋。
- 使用 Podman 管理 Compose 服務時，請為 `podman compose` 選用 Docker Compose provider。
- 設定完成後以 `sudo backupctl repo test` 測試連線（exit `0` 表示已初始化且可用，`10` 表示位置可連線但尚未初始化，`1` 表示連線失敗或密碼錯誤）。
- 從 1.2.1 或更早版本回滾時請留意欄位預設值差異，詳見[版本升級與遷移指南](migration.md)。

### Webhook 事件通知（`alert.webhooks`）

`alert.webhooks` 是清單，可設定任意多個 webhook，每個各自篩選要收到的事件：

```yaml
alert:
  webhooks:
    - name: ops-discord          # 必填；1–64 個英數字、.、_ 或 -，不可重複
      type: discord              # 必填；見下表
      url_file: /etc/homelab-backup/webhook-ops-discord.url  # 必填；root-owned 0600
      min_level: warning         # 選填；info、warning（預設）或 error
    - name: teams-errors
      type: teams
      url_file: /etc/homelab-backup/webhook-teams-errors.url
      min_level: error
      events: [backup.failed, unit.failed]   # 選填；只送這些事件（仍受 min_level 限制）
      enabled: false             # 選填；預設 true
```

| `type` | 網址來源與格式 |
| --- | --- |
| `discord` | 頻道設定 → 整合 → Webhook；以 embed 呈現，依等級顯示顏色 |
| `slack` | Slack Incoming Webhook；Mattermost、Rocket.Chat 的相容 incoming webhook 也可使用 |
| `teams` | Teams 頻道的 Workflows 範本「Post to a channel when a webhook request is received」產生的網址；送出 Adaptive Card（舊版 Office 365 Connector 已停用） |
| `telegram` | `https://api.telegram.org/bot<token>/sendMessage?chat_id=<chat>`，必須帶 `chat_id` |
| `ntfy` | 主題網址，例如 `https://ntfy.sh/<topic>`；需要驗證可加 `?auth=…`；等級對應 ntfy priority |
| `gotify` | `https://<host>/message?token=<app token>`；等級對應 Gotify priority |
| `generic` | 任意網址，POST JSON：`source`、`host`、`event`、`level`、`title`、`message`、`service`、`time` |
| `cloudevents` | 任意網址，POST [CloudEvents 1.0](https://cloudevents.io/) 結構化 JSON（`application/cloudevents+json`），`type` 為 `io.github.flier268.homelab-backup.<事件>`，內容在 `data` |
| `custom` | 自訂 HTTP 方法、Content-Type 與內容範本，見下方「自訂格式」 |

webhook 沒有統一的標準協議：各服務各自定義請求格式，內建類型涵蓋常見服務，`cloudevents` 是 CNCF 的通用事件格式，其他服務可用 `custom` 自行描述。

#### 自訂格式（`type: custom`）

```yaml
    - name: my-service
      type: custom
      url_file: /etc/homelab-backup/webhook-my-service.url
      method: POST                     # POST（預設）、PUT、PATCH 或 GET
      content_type: application/json   # 預設 application/json；GET 不送內容
      body: |                          # Go text/template；留空則送 generic 的 JSON
        {"title": {{json .title}}, "text": {{json .message}}, "severity": "{{.level}}"}
```

- 範本可用的欄位：`{{.title}}`、`{{.message}}`、`{{.event}}`、`{{.level}}`、`{{.host}}`、`{{.service}}`、`{{.time}}`、`{{.source}}`。
- 函式：`json`（輸出含引號與跳脫的 JSON 值，JSON 內的字串請一律使用）、`urlquery`、`pathescape`、`truncate N`、`upper`、`lower`、`printf`。
- 載入設定時會用範例事件試算範本，欄位打錯（例如 `{{.titel}}`）或函式不存在會直接拒絕整份設定。
- 網址也可以是範本，適合用 GET 傳訊息的服務，例如 `https://push.example/KEY/{{pathescape .title}}?level={{urlquery .level}}`；網址中的值請自行用 `pathescape`／`urlquery` 跳脫。
- `method`、`content_type`、`body` 只能用在 `custom`。

#### URL 檔與祕密標頭

URL 檔第一個非空白行是網址，之後每行一個 `Name: value` 會作為 HTTP 標頭送出，適合放 `Authorization: Bearer …` 這類 token（任何類型都可用；`Content-Type` 會覆寫預設值，`Host`、`Content-Length` 不可設定）：

```text
https://example.com/hook
Authorization: Bearer xxxxxxxx
X-Team: ops
```

事件與等級：

| 事件 | 等級 | 觸發時機 |
| --- | --- | --- |
| `backup.success` | info | 單一服務備份成功（`backup`、排程 `run-due` 與網頁任務） |
| `backup.failed` | error | 單一服務備份失敗，附錯誤訊息 |
| `maintenance.success`／`maintenance.failed` | info／error | `repo maintain` 完成或失敗（`--dry-run` 不通知） |
| `check.success`／`check.failed` | info／error | `repo check` 通過或失敗 |
| `status.ok` | info | `status --notify`（每 6 小時）確認一切正常 |
| `status.alert` | warning | `status --notify` 發現備份逾期、全域鎖卡住、上次備份失敗或 unit 仍為 failed |
| `unit.failed` | error | systemd 單元失敗（`homelab-backup-notify@`），附最後 30 行 journal |

- webhook 收到「等級 ≥ `min_level`」且（有設定 `events` 時）列在 `events` 中的事件。預設 `warning` 只收到失敗與告警；設為 `info` 才會收到成功事件。
- 同一次失敗可能產生多個事件：排程備份失敗會送出 `backup.failed`，接著 systemd 單元失敗再送出 `unit.failed`，`status.alert` 也會每 6 小時重複提醒直到恢復。可用 `events` 只保留需要的事件。
- 網址是祕密，只寫在 `url_file`（每行第一個非空白行，`http://` 或 `https://`；建議使用 https），不會出現在 config.yaml、輸出或錯誤訊息中。可在網頁「通知」頁寫入，或手動建立：

  ```bash
  sudo install -m 0600 -o root -g root /dev/null /etc/homelab-backup/webhook-ops-discord.url
  sudoedit /etc/homelab-backup/webhook-ops-discord.url
  sudo backupctl notify test ops-discord     # 省略名稱則測試全部 webhook
  ```

- 測試通知會忽略 `min_level`、`events` 與 `enabled`。網頁設定編輯器的每個 webhook 都有「傳送測試」按鈕，會以畫面上尚未儲存的設定（例如正在調整的範本）送到伺服器上已儲存的同名 webhook 的網址；通知頁也可對已儲存的設定測試。傳送失敗只會印出 `WARNING:`，不改變指令結束碼；每個 webhook 逾時 10 秒，多個 webhook 會同時送出。
- `config export` 的封存不包含 `notify_url_file` 與 webhook 的 URL 檔；`config import` 會整個替換 `/etc/homelab-backup`，還原後請重新寫入網址。

## 服務目錄與識別

`backupctl` 遞迴掃描 `services_root`（預設 `/srv/stacks`）下的 `backup.yaml`。服務 ID、顯示名稱與目錄位置彼此獨立：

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

- `service` 是用於 CLI、Restic tag 與本機 state 的穩定唯一 ID，與 Docker 服務名稱及容器啟停無關；只能包含英數、`.`、`_`、`-`；不同分類目錄下也不得重複。
- `name` 為選填顯示文字，可在單字間使用單一空白，不影響備份身分。
- 專供 root 存取的控制目錄建議使用 `0700`（讓 root 能進入），`backup.yaml` 與秘密檔案須為 `root:root`、`0600`。**既有容器資料請保留服務原本的 UID/GID 與權限，切勿遞迴更改。**
- 每份 `backup.yaml` 會自動保存到 snapshot 的 `_meta/backup.yaml`（附帶相對目錄資訊供人工重建參考），不需列入 `sources.paths`；repository 內的 manifest 本身不會自動取得 root 寫入授權。

## `backup.yaml` 結構與策略

### 排程與保留規則

- **`schedule`**：使用標準 5 欄 Cron（`分鐘 小時 日 月 星期`），可選 `enabled`（停用排程但不停用服務本身）、`retry_after`（失敗後重試間隔，如 `30m`）與 `max_lateness`（超過容許延遲如 `2h` 則放棄該次並等下一時點）。
- **`retention`**：支援 `keep_last`、`keep_hourly`、`keep_daily`、`keep_weekly`、`keep_monthly`、`keep_yearly`。多個條件採**聯集**（符合任一規則即保留）；若要嚴格只保留最新 N 份，只設定 `keep_last`。保留清理只在週期性 `repo maintain` 時執行，單次備份後不會執行 `forget`。

### 六種一致性模式

| 模式 | 行為 | 適用情境 |
|---|---|---|
| `stop` | 停止原本執行中的整個 Compose project，完成 staging 後重啟 | 持續寫入的服務、遊戲伺服器、raw database volume |
| `hooks` | 依賴 `actions.backup.before` / `finally` 產生一致性快照並清理 | SQL logical dump、RCON save、應用內建快照 |
| `external` | 不啟停容器，但若偵測到 Docker writer 則拒絕備份 | 已由外部編排器靜止的服務或唯讀資料 |
| `live` | 直接同步；若偵測到 Docker writer 會將該備份標為 `best-effort`，複製途中被服務刪除的檔案只記錄警告 | Web UI 新建設定的預設；資料庫須搭配 dump actions，不可只複製資料目錄 |
| `snapshot` | 若宣告的資料 path 本身是 Btrfs subvolume，從唯讀 filesystem snapshot staging；若只是普通目錄仍直接 staging，偵測到 writer 時標為 `best-effort` | 低停機需求的檔案型服務 |
| `files` | 純檔案模式；只備份 `sources.paths`，禁止 `compose` 與 Docker `volumes`，不呼叫 Docker、不偵測 writer，inventory 一律標為 `best-effort`。不啟停外部服務且不可搭配 `--start`；若搭配 Actions 協調外部服務，需自行保存與恢復原始狀態 | 非 Docker 服務、主機設定檔、一般目錄 |

Web UI 新建的 `backup.yaml` 會寫入 `mode: live`，並為偵測到的資料庫加入 dump／還原 actions（見[資料庫備份還原腳本](web-ui.md#資料庫備份還原腳本)）。手寫的 `backup.yaml` 省略 `consistency.mode` 時仍為 `stop`，既有設定的行為不變。

### Sources 與 Actions

- **`sources.paths`**：相對服務目錄或絕對路徑；目錄來源可使用 `include`（白名單）與 `exclude`（排除，優先權高於 `include`）。還原時使用相同篩選規則，避免覆蓋未納入備份的現場檔案。
- **`sources.volumes`**：支援 `compose_volume`（Compose 頂層邏輯 key，由 `docker compose config --format json` 解析實際名稱）或 `name`（Docker 管理的外部具名 volume）。匿名 volume 無法安全宣告。
- **`actions.backup` / `actions.restore`**：各有 `before`、`after`、`finally`、`on_success`、`on_failure` 五個階段。
  - 每項必須擇一使用不經 shell 的 `command` argv，或以 `/bin/bash -euo pipefail -c` 執行的 inline `script`。
  - 設定了 `docker_command` 時，action 可從環境變數 `BACKUPCTL_DOCKER_COMMAND` 取得。每個 action 皆須明確指定 `run_as`（本機帳號或 `"UID:GID"`）；不得將密碼或 token 直接寫入 `command` argv。
  - `actions.backup` 可選設定 `skip_if_not_running: <容器名稱>`（或名稱清單）：執行前先檢查容器狀態，僅在確定容器不存在或未執行時略過該 action 並記錄警告，備份照常進行但標記為 `best-effort`（例如服務停用時的 `docker exec ... pg_dump`）；若無法判斷容器狀態（例如 Docker daemon 無回應）仍會執行該 action 並發出警告。`actions.restore` 不接受此欄位。

## 服務範例

`examples/` 目錄提供六種典型情境的參考設定（皆納入自動化驗證測試）：

| 檔案 | 一致性模式 | 說明 |
|---|---|---|
| [minecraft.backup.yaml](../examples/minecraft.backup.yaml) | `stop` | 停止 Compose 服務後搭配 `include` 白名單備份指定目錄與設定檔 |
| [ghost.backup.yaml](../examples/ghost.backup.yaml) | `hooks` | 服務持續運作，透過線上 `mysqldump` 匯出與還原時自動匯入資料庫，並備份 `./content` |
| [palworld.backup.yaml](../examples/palworld.backup.yaml) | `snapshot` | `before` 執行 `rcon-cli Save`，搭配 Btrfs subvolume 低停機快照並排除 `Logs` |
| [files.backup.yaml](../examples/files.backup.yaml) | `files` | 不依賴 Docker 的純檔案模式，以 `command` argv action 協調外部服務 quiesce 與通報 |
| [postgres.backup.yaml](../examples/postgres.backup.yaml) | `hooks` | PostgreSQL 不停機 `pg_dump` 自訂格式匯出與還原自動 `pg_restore` |
| [stickersearchbot.backup.yaml](../examples/stickersearchbot.backup.yaml) | `hooks` | PostgreSQL（`pg_dump` + `pg_dumpall --globals-only`）與 Redis（`redis-cli --rdb`）線上一致性備份 |

## 支援與安全邊界

- **作業系統與容器引擎**：僅支援 Linux（`systemd`）。Compose／volume 模式需使用本機 rootful Docker 或 Podman；`files` 模式不需容器引擎。不支援 remote 或 rootless 容器引擎。
- **路徑授權與 symlink**：受 root 保護的本機 `backup.yaml` 授權其中宣告的確切 path；程式從 `/` 以固定 descriptor 逐層開啟來源與目標，中間 symlink 一律拒絕。資料來源本身可以是 mount point，但不允許來源下方的 nested mount。資料樹可由容器 UID/GID 擁有。
- **檔案系統與特殊檔案**：
  - 以 `ext4` 與 `Btrfs` 為主要支援對象；staging、restore 與資料路徑不依 filesystem 類型阻擋，其餘檔案系統保存 metadata 的能力取決於系統實作與掛載選項。
  - 支援 NTFS 作為一般 path source，但其 UID/GID、mode、ACL、xattr、symlink 與 hardlink 語意取決於驅動與掛載選項，不保證完整重建 POSIX metadata。
  - NFS、autofs、FUSE、ZFS 等非 Btrfs filesystem 可作為一般 file-level、best-effort path source；斷線或 automount 尚未就緒時不保證可用，且不提供 snapshot consistency。
  - 支援普通檔案、目錄、symlink（leaf symlink 只備份連結與目標字串，不跟隨 referent）、ACL、xattr 與 payload 內 hardlink。來源目錄內的 FIFO、socket 與 device node 會原樣複製而不會導致備份失敗；socket 還原後不會重建，由服務啟動時自行建立。來源路徑本身必須是檔案、目錄或 symlink；單一檔案來源同樣保留 ACL 與 xattr。
- **控制檔與還原權限**：
  - Path source 還原會保留原始數字 UID/GID、mode、mtime、ACL 與 xattr。
  - Compose YAML 與 `compose.env_file` 等控制檔在還原時一律發布為 `root:root`，保留 snapshot 的 mode（去除 group／world write 與 setuid／setgid／sticky）與 mtime；使用 `--restore-manifest` 發布的 `backup.yaml` 固定為 root-only `0600`。
  - 所有 Compose YAML、`compose.env_file`、Restic 密碼、rclone 設定與 `repository_env_file` 必須是 root-owned、不可 group/world write 的普通檔案，且不可為 symlink。
  - `compose.env_file` 與 `repository_env_file` 存放秘密，必須是 root-only `0600`（不可有任何 group／other 權限），否則備份、`validate` 與網頁讀取都會拒絕並提示 `sudo chmod 600 -- 路徑`。還原不檢查也不更改 env 檔權限，照常使用舊快照中的 env 檔，結束時若 env 檔不是 `0600` 會印出警告與修正指令。
  - Compose 不會自動載入隱含 `.env` 或外部 `COMPOSE_*` 環境變數；需要插值時必須在 manifest 明確指定：

    ```yaml
    compose:
      files: [compose.yaml]
      env_file: compose.env
    ```

- **Writer 與 Btrfs 限制**：
  - `stop`、`hooks`、`external` 模式會拒絕已知的 Docker writer；`live`、`files` 與未完整受 Btrfs snapshot 保護的來源只提供 `best-effort` 一致性。
  - Btrfs 暫存唯讀 snapshot 會建於來源外部、同一 Btrfs filesystem 且受 root 保護的 workspace，並透過 journal 追蹤及清理；多個 subvolume 依序建立，不保證跨 subvolume 原子性。完整細節亦可在 Web UI 的「指南」頁面查閱。
