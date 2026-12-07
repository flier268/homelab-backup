<template>
  <section id="storage">
    <h2>6. 備份目的地與憑證</h2>
    <p><code>repository</code> 直接交給 Restic，任何 Restic backend 都可以使用：</p>
    <table>
      <thead><tr><th>目的地</th><th><code>repository</code> 範例</th><th>額外設定</th></tr></thead>
      <tbody>
        <tr><td>本機磁碟、NAS 掛載</td><td><code>/mnt/backup/restic/server-a</code></td><td>無</td></tr>
        <tr><td>sftp</td><td><code>sftp:backup@nas.lan:/srv/restic/server-a</code></td><td>root 的 <code>~/.ssh</code> 金鑰與 <code>known_hosts</code></td></tr>
        <tr><td>rest-server</td><td><code>rest:https://nas.lan:8000/server-a</code></td><td>無（帳密可寫在 URL，輸出會遮蔽）</td></tr>
        <tr><td>S3 相容、B2、Azure、GCS、Swift</td><td><code>s3:https://s3.example.com/bucket/server-a</code></td><td><code>repository_env_file</code></td></tr>
        <tr><td>rclone remote（OneDrive 等）</td><td><code>rclone:onedrive:Backups/restic/server-a</code></td><td><code>rclone_config</code></td></tr>
      </tbody>
    </table>
    <h3>在網頁設定憑證與 rclone remote</h3>
    <p>
      在 <a href="#/storage">儲存</a> 頁可直接寫入 Restic 密碼檔、<code>repository_env_file</code> 的憑證鍵值，以及透過互動精靈新增 <code>rclone</code> remote（支援貼回 <code>http://localhost:53682/?code=…</code> OAuth 回呼網址，備份主機不需瀏覽器；也可改貼 <code>rclone config show NAME</code> 輸出，需 rclone 1.56+）。
    </p>
    <h3>使用 CLI 設定憑證（S3／B2／rclone）</h3>
    <pre v-pre><code>sudo install -o root -g root -m 600 /dev/null /etc/homelab-backup/repository.env
sudoedit /etc/homelab-backup/repository.env   # 每行一個 KEY=VALUE，不可設定 RESTIC_*、PATH、LD_*

sudo rclone config --config /etc/homelab-backup/rclone/rclone.conf
sudo chmod 600 /etc/homelab-backup/rclone/rclone.conf</code></pre>
    <p>設定檔中 <code>rclone_config: /etc/homelab-backup/rclone/rclone.conf</code> 與 <code>repository_env_file: /etc/homelab-backup/repository.env</code> 須使用絕對路徑，放入 <code>/etc/homelab-backup/</code> 才會隨 <code>config export</code> 一起封存。</p>
  </section>

  <section id="global-config">
    <h2>7. 全域設定 <code>config.yaml</code></h2>
    <p>全域設定位於 <code>/etc/homelab-backup/config.yaml</code>，<code>backupctl install</code> 會在初次安裝時建立範例檔案：</p>
    <pre v-pre><code>version: 1
host_id: server-a
repository: /mnt/backup/restic/server-a

check:
  read_data_subset: 5%</code></pre>
    <p>
      只有 <code>host_id</code> 與 <code>repository</code> 必填；<code>services_root</code>、<code>password_file</code>、<code>staging_root</code>、<code>restore_root</code>、<code>state_root</code>、<code>cache_root</code>、<code>lock_file</code> 與 <code>volume_helper_image</code> 省略時使用 <code>config.yaml.example</code> 註解中的預設值。
    </p>
    <pre v-pre><code># 使用 rclone remote 時
repository: rclone:onedrive:Backups/restic/server-a
rclone_config: /etc/homelab-backup/rclone/rclone.conf
rclone:
  bwlimit: ""

# Snap Docker 或 rootful Podman（預設為 docker）
docker_command: /snap/bin/docker   # 或 podman

# 選填：healthchecks 告警與 webhook 事件通知
alert:
  max_success_age: 36h
  max_lock_age: 13h
  notify_url_file: /etc/homelab-backup/notify-url
  webhooks:
    - name: ops-discord
      type: discord       # discord、slack、teams、telegram、ntfy、gotify、generic、cloudevents、custom
      url_file: /etc/homelab-backup/webhook-ops-discord.url
      min_level: warning  # info、warning（預設）、error
    - name: teams-errors
      type: teams
      url_file: /etc/homelab-backup/webhook-teams-errors.url
      min_level: error
      events: [backup.failed, unit.failed]</code></pre>
    <p>本機 repository 不可與 <code>staging_root</code>、<code>restore_root</code> 重疊。全域設定只接受文件列出的欄位（舊版的 <code>trusted_data_roots</code> 與 <code>alert.renotify_after</code> 已退場）；多台主機可共用儲存空間，但建議使用獨立 repository 與各自的 <code>host_id</code> 隔離 lock 與維護操作。</p>
  </section>

  <section id="manifest">
    <h2>8. 服務設定 <code>backup.yaml</code></h2>
    <div class="box ok"><code>backup.yaml</code> 會自動保存到 snapshot 的 <code>_meta/backup.yaml</code>，不必加入 <code>sources.paths</code>。</div>
    <table>
      <thead><tr><th>項目</th><th>用途與規則</th></tr></thead>
      <tbody>
        <tr><td><code>service</code></td><td>穩定唯一 ID，用於 CLI、tag、state、staging 與 restore；只能含英數與 <code>._-</code>，不可含空白，跨分類目錄仍須唯一。</td></tr>
        <tr><td><code>name</code></td><td>可選顯示名稱，單字間允許單一空白，不影響備份身分。</td></tr>
        <tr><td><code>enabled</code></td><td>控制是否參與 <code>backup</code> 與排程；停用的 manifest 仍參與 ID 重名檢查。</td></tr>
        <tr><td><code>schedule</code></td><td>標準 5 欄 Cron（<code>分 時 日 月 週</code>）、可選 <code>enabled</code>、失敗重試間隔 <code>retry_after</code>（如 <code>30m</code>）與容許延遲 <code>max_lateness</code>（如 <code>2h</code>）。</td></tr>
        <tr><td><code>retention</code></td><td><code>keep_last</code>、<code>keep_hourly</code>、<code>keep_daily</code>、<code>keep_weekly</code>、<code>keep_monthly</code>、<code>keep_yearly</code> 採聯集保留；只留最新 N 份請只設 <code>keep_last</code>。</td></tr>
      </tbody>
    </table>
    <pre v-pre><code>version: 1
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
  volumes: []</code></pre>
    <p>排程器每 5 分鐘掃描一次到期服務；執行期間經過的時點不排隊。全域 <code>flock</code> 確保同時只有一項備份、還原或維護作業寫入 repository。</p>
  </section>
</template>
