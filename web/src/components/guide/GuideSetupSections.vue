<template>
  <section id="goal">
    <h2>1. 目標與架構</h2>
    <div class="box ok">
      <strong>服務編排維持原樣，備份以單份 manifest 為交易邊界。</strong>
      每個服務在自己的目錄放置一份 <code>backup.yaml</code>，宣告穩定服務 ID、排程、保留策略、來源與一致性方式；純檔案服務（<code>files</code> 模式）亦可直接備份主機目錄而不依賴容器引擎。
    </div>
    <pre class="flow" v-pre>服務目錄中的 backup.yaml
↓ backupctl 每 5 分鐘掃描到期工作（systemd timer）
依一致性模式停服、執行 hook 或建立 Btrfs 唯讀快照
↓
本機 staging（所有來源完成且空間檢查通過後才提交）
↓
Restic 加密、去重、快照（自動保存 _meta/backup.yaml 與 inventory）
↓
任何 Restic repository（本機磁碟、SFTP、rest-server、S3、B2、rclone remote…）</pre>
    <table>
      <thead><tr><th>元件</th><th>用途</th></tr></thead>
      <tbody>
        <tr><td><code>backupctl</code> 靜態執行檔</td><td>內建備份／還原、Web UI、安裝器、<code>config export/import</code> 與免設定單檔 <code>archive</code>。</td></tr>
        <tr><td>Docker／Podman Compose</td><td>執行需要備份的容器服務（支援 Docker、Snap Docker 與 rootful Podman；<code>files</code> 模式不需要）。</td></tr>
        <tr><td><code>backup.yaml</code></td><td>每個服務自己的排程、保留規則、來源清單與五階段 actions。</td></tr>
        <tr><td>Restic</td><td>加密、去重、snapshot、forget、prune、check 與 restore。</td></tr>
        <tr><td>rclone（選用）</td><td>讓 Restic 使用 OneDrive、Google Drive 等 <code>rclone:</code> backend。</td></tr>
        <tr><td>systemd timers &amp; web</td><td>定時執行備份、維護、檢查與狀態回報，並提供內建管理介面。</td></tr>
      </tbody>
    </table>
  </section>

  <section id="setup">
    <h2>2. 安裝與首次設定</h2>
    <h3>系統與套件需求</h3>
    <ul>
      <li>使用 systemd 的 Linux（<code>x86_64</code> 或 <code>aarch64</code>），具備 <code>sudo</code> 權限。</li>
      <li>安裝器依序尋找 <code>apt-get</code>、<code>dnf</code>、<code>zypper</code> 或 <code>pacman</code>，自動補裝 <code>rsync</code>、<code>restic</code>（必需）及 <code>rclone</code>、<code>age</code>、<code>btrfs</code>、<code>findmnt</code>、<code>runuser</code>、<code>ca-certificates</code>（建議）；工具皆已在 <code>PATH</code> 時略過套件安裝。</li>
      <li>純檔案備份（<code>files</code> 模式）不需容器引擎。Compose／volume 模式需本機 <strong>rootful</strong> Docker 或 Podman；Snap Docker 可設 <code>docker_command: /snap/bin/docker</code>，rootful Podman 可設 <code>docker_command: podman</code>（Podman Compose 需選用 Docker Compose provider）。不支援 remote 或 rootless 容器引擎。</li>
    </ul>
    <p>
      從 GitHub Releases 下載對應架構的靜態執行檔（<code>backupctl-linux-amd64</code> 或 <code>backupctl-linux-arm64</code>）、
      以 <code>SHA256SUMS</code> 核對後執行 <code>sudo ./backupctl-linux-&lt;arch&gt; install</code>，完整指令見
      <a href="https://github.com/flier268/homelab-backup#全新安裝">README 的「全新安裝」</a>。
    </p>
    <h3>啟動網頁介面並執行首次設定</h3>
    <pre v-pre><code>sudo backupctl web passwd
sudo systemctl enable --now homelab-backup-web.service
sudo backupctl web url</code></pre>
    <p>管理員密碼至少 12 個字元。服務預設僅監聽 <code>127.0.0.1:8765</code>；若瀏覽器在另一台電腦，請先建立 SSH tunnel 再開啟 <code>http://localhost:8765/</code>：</p>
    <pre v-pre><code>ssh -N -L 8765:127.0.0.1:8765 使用者@備份主機</code></pre>
    <ol>
      <li>登入後在儀表板開啟 <a href="#/setup">首次設定</a>，依精靈設定 <code>host_id</code>、<code>services_root</code> 與備份目的地（<code>config.yaml</code>）。</li>
      <li>設定 Restic 密碼檔與所需憑證（S3／B2 環境變數或 rclone remote 精靈），按「測試連線」確認；只有全新 repository 需要按「初始化 repository」。</li>
      <li>在 <a href="#/guide/directories">服務目錄</a>建立服務資料與目錄後，到設定編輯器建立第一份 <code>backup.yaml</code> 並「儲存到伺服器」。</li>
      <li>回到首次設定按「立即備份」，成功後再到快照頁執行「下載還原」檢查測試結果。</li>
      <li>最後在首次設定按「啟用排程」開啟 <code>homelab-backup.timer</code>。</li>
    </ol>
  </section>

  <section id="directories">
    <h2>3. 服務目錄與權限</h2>
    <p>服務清單預設掃描 <code>/srv/stacks</code>（可在 <code>config.yaml</code> 以 <code>services_root</code> 指定其他路徑），支援多層分類目錄，目錄名稱不影響穩定 <code>service</code> ID：</p>
    <pre v-pre><code>/srv/stacks/&lt;分類&gt;/&lt;顯示用目錄名稱&gt;/backup.yaml</code></pre>
    <p>專供 root 存取的控制目錄使用 <code>0700</code>，<code>backup.yaml</code> 與秘密檔案必須為 <code>root:root</code>、<code>0600</code>（路徑含空白時請加引號）：</p>
    <pre v-pre><code>sudo install -d -o root -g root -m 0700 \
  /srv/stacks \
  "/srv/stacks/Minecraft" \
  "/srv/stacks/Minecraft/Advent of Ascension Plus-2026"
sudo install -o root -g root -m 0600 /dev/null "/srv/stacks/Minecraft/Advent of Ascension Plus-2026/backup.yaml"</code></pre>
    <div class="box warn">
      <code>backup.yaml</code> 可宣告以 root 執行的 actions，因此控制目錄與設定檔不可 group／world writable，也不可經過 symlink。既有容器資料子樹請保留服務原本的 UID／GID 與權限，勿遞迴修改。
    </div>
    <pre v-pre><code>/srv/stacks/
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
        └── content/</code></pre>
    <div class="box">
      Compose 不會自動載入隱含 <code>.env</code> 或外部 <code>COMPOSE_*</code> 變數。需要插值時必須在 <code>compose.env_file</code> 明確指定，且所有控制檔不可為 symlink；env 檔存放秘密，必須是 root-only <code>0600</code>。可選將 Compose 與非機密腳本放入 private Git 保存，但切勿提交 <code>.env</code>、Restic 密碼或 rclone token。
    </div>
  </section>
</template>
