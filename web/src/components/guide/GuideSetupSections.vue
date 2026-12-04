<template>
  <section id="goal">
    <h2>1. 目標與架構</h2>
    <div class="box ok">
      <strong>服務仍由 Docker Compose 管理。</strong>
      每個服務在自己的目錄放一份 <code>backup.yaml</code>，宣告穩定服務 ID、排程、保留策略、來源與一致性方式。
    </div>
    <div class="flow">服務目錄中的 backup.yaml
↓ backupctl 每 5 分鐘遞迴掃描
停止服務或執行 hook
↓
本機 staging
↓
Restic 加密、去重、快照
↓
Restic repository（本機、sftp、S3、rclone remote…）</div>
    <table>
      <thead><tr><th>元件</th><th>用途</th></tr></thead>
      <tbody>
        <tr><td>Docker Compose</td><td>執行 Minecraft、Palworld、Ghost 等服務。</td></tr>
        <tr><td><code>backup.yaml</code></td><td>每個服務自己的排程、保留策略與來源清單。</td></tr>
        <tr><td><code>backupctl</code></td><td>掃描 manifest、建立 staging、控制 Compose、執行 Restic。</td></tr>
        <tr><td>Restic</td><td>加密、去重、snapshot、forget、prune、check、restore。</td></tr>
        <tr><td>rclone（選用）</td><td>讓 Restic 使用 OneDrive 等 rclone remote 作為 repository backend。</td></tr>
        <tr><td>systemd timer</td><td>每 5 分鐘檢查到期工作，並週期性維護 repository。</td></tr>
      </tbody>
    </table>
  </section>

  <section id="editor">
    <h2>設定檔編輯器</h2>
    <p>
      指南與設定編輯器是 <code>backupctl</code> 內建網頁介面的一部分（<code>sudo backupctl web url</code> 顯示網址）。
      使用「編輯伺服器設定」可開啟主機上的設定、掃描服務目錄、預覽差異並儲存。「本機 YAML 編輯器」可獨立匯入、修改和下載 YAML。
    </p>
    <ul>
      <li>新增或匯入全域 <code>config.yaml</code> 與服務 <code>backup.yaml</code>。</li>
      <li>編輯排程、保留策略、來源、一致性模式與 backup／restore 五階段 actions。</li>
      <li>在服務根目錄執行 <code>backupctl inventory</code>（不需要 root），將輸出貼入或匯入編輯器，把項目標成備份、排除或不納入，再整理成 source 群組。</li>
      <li>清單只有相對路徑及類型，不讀取檔案內容，也不跟隨 symlink；檔名含非 UTF-8 位元組時命令會中止並指出該名稱。</li>
    </ul>
    <div class="box warn">
      瀏覽器無法檢查主機 ownership、filesystem、Compose 插值、Docker volume 或 executable。
      儲存設定後可在主機執行 <code>sudo backupctl validate</code>。
    </div>
  </section>

  <section id="requirements">
    <h2>2. 前置條件</h2>
    <ul>
      <li>使用 systemd 的 Linux（x86_64 或 aarch64）。安裝器可用 apt-get、dnf、zypper 或 pacman 補裝 rsync、restic 等相依工具。</li>
      <li>目前登入帳號具備 <code>sudo</code> 權限。</li>
      <li>在每台需要備份的主機各自安裝。Compose／volume 模式需要本機 rootful Docker 或 Podman；純檔案備份（<code>files</code> 模式）不需要。</li>
      <li>一個備份目的地：本機磁碟、NAS、sftp 主機、S3 相容儲存，或 rclone 支援的雲端空間。</li>
      <li>服務可以短暫停止，或能透過 hook 產生一致性快照。</li>
    </ul>
    <pre v-pre><code>cat /etc/os-release
uname -a
id
sudo -v</code></pre>
  </section>

  <section id="docker">
    <h2>3. 安裝或確認容器引擎</h2>
    <p>先檢查：</p>
    <pre v-pre><code>docker --version
docker compose version</code></pre>
    <p>
      若兩者都能正常輸出，可以直接前往下一章。只備份主機檔案（<code>files</code> 模式）時可跳過本章。
      Snap Docker 或 rootful Podman 請在 <code>config.yaml</code> 設定 <code>docker_command</code>
      （例如 <code>/snap/bin/docker</code> 或 <code>podman</code>）；Podman 管理 Compose 服務時，請為 <code>podman compose</code> 選用 Docker Compose provider。
      Debian／Ubuntu／Linux Mint 可安裝 Docker 官方套件：
    </p>
    <pre v-pre><code>sudo apt update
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
| sudo tee /etc/apt/sources.list.d/docker.list &gt; /dev/null

sudo apt update
sudo apt install -y docker-ce docker-ce-cli containerd.io \
  docker-buildx-plugin docker-compose-plugin
sudo systemctl enable --now docker</code></pre>
    <h3>讓目前帳號可操作 Docker</h3>
    <pre v-pre><code>sudo usermod -aG docker "$USER"</code></pre>
    <p>登出後重新登入，再執行 <code>docker run --rm hello-world</code> 測試。</p>
    <div class="box warn">加入 <code>docker</code> 群組實質上等同授予高權限，不應加入不受信任的帳號。</div>
  </section>

  <section id="directories">
    <h2>4. 建立 Compose 服務目錄</h2>
    <p>Compose 專案放在 <code>services_root</code>，可依用途使用多層分類目錄：</p>
    <pre v-pre><code>/srv/stacks/&lt;分類&gt;/&lt;顯示用目錄名稱&gt;</code></pre>
    <p>若用 <code>/srv/stack</code> 或其他清單根目錄，請在全域設定指定 <code>services_root</code>。專供 root 存取的目錄用 <code>0700</code>，保留進入和掃描所需的 <code>x</code> 權限；manifest 與秘密檔用 root:root、<code>0600</code>。路徑含空白時要加引號。</p>
    <pre v-pre><code>sudo install -d -o root -g root -m 0700 \
  /srv/stacks \
  "/srv/stacks/Minecraft" \
  "/srv/stacks/Minecraft/Advent of Ascension Plus-2026"
sudoedit "/srv/stacks/Minecraft/Advent of Ascension Plus-2026/backup.yaml"
sudo chmod 0600 "/srv/stacks/Minecraft/Advent of Ascension Plus-2026/backup.yaml"</code></pre>
    <div class="box warn">
      <code>backup.yaml</code> 可宣告以 root 執行的 hooks，因此控制目錄與設定檔不可
      group/world writable。容器資料子樹保留服務所需的 UID/GID 與權限。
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
      Compose 不會自動載入隱含 <code>.env</code>。需要環境插值時，必須在
      <code>compose.env_file</code> 明確指定；控制檔不可為 symlink。
    </div>
  </section>

  <section id="git">
    <h2>5. 可選：用 Git 保存 <code>/srv/stacks</code></h2>
    <p>
      可以把 Compose、Dockerfile、Caddyfile 與非機密 scripts 放入 private Git。
      這是版本管理的加分項，不是災難復原必要條件。
    </p>
    <div class="box warn">不要把公開 Git 當成 secrets 儲存位置；<code>.env</code>、Restic 密碼與 rclone token 不應公開。</div>
  </section>

  <section id="install">
    <h2>6. 首次設定</h2>
    <p>
      安裝與升級步驟（下載 <code>backupctl-linux-amd64</code> 或 <code>backupctl-linux-arm64</code>、
      核對 <code>SHA256SUMS</code>、執行 <code>sudo ./backupctl-linux-amd64 install</code>）請見
      <a href="https://github.com/flier268/homelab-backup#全新安裝">README 的「全新安裝」</a>。
      執行檔已內建網頁介面、systemd units 和設定範例。
    </p>
    <h3>啟動並開啟網頁</h3>
    <pre v-pre><code>sudo backupctl web passwd
sudo systemctl enable --now homelab-backup-web.service
sudo backupctl web url</code></pre>
    <p>管理員密碼至少 12 個字元。若瀏覽器在另一台電腦，請在該電腦執行 SSH tunnel，然後開啟 <code>http://localhost:8765/</code>。</p>
    <pre v-pre><code>ssh -N -L 8765:127.0.0.1:8765 使用者@備份主機</code></pre>
    <h3>設定備份與排程</h3>
    <ol>
      <li>登入後，在儀表板點「開始首次設定」。設定主機識別、備份目的地、Restic 密碼和憑證，再測試連線。只有新 repository 需要初始化。</li>
      <li>在 <a href="#/guide/directories">服務目錄</a>放置服務資料及設定，再用「設定編輯器」新建 <code>backup.yaml</code>。填寫服務 ID、來源、一致性策略與保留規則，啟用服務的 cron 排程並儲存。</li>
      <li>回到首次設定按「立即備份」。成功後可在快照頁使用「下載還原」驗證備份資料。</li>
      <li>按「啟用排程」啟用備份 timer，再到儀表板確認服務的下次執行時間。備份 timer 每 5 分鐘檢查到期服務。</li>
    </ol>
  </section>

  <section id="storage">
    <h2>7. 選擇備份目的地</h2>
    <p><code>repository</code> 直接交給 Restic，任何 Restic backend 都可以使用：</p>
    <table>
      <thead><tr><th>目的地</th><th><code>repository</code> 範例</th><th>額外設定</th></tr></thead>
      <tbody>
        <tr><td>本機磁碟、NAS 掛載</td><td><code>/mnt/backup/restic/server-a</code></td><td>無</td></tr>
        <tr><td>sftp</td><td><code>sftp:backup@nas.lan:/srv/restic/server-a</code></td><td>root 的 <code>~/.ssh</code> 金鑰與 <code>known_hosts</code></td></tr>
        <tr><td>rest-server</td><td><code>rest:https://nas.lan:8000/server-a</code></td><td>無</td></tr>
        <tr><td>S3 相容、B2 等</td><td><code>s3:https://s3.example.com/bucket/server-a</code></td><td><code>repository_env_file</code></td></tr>
        <tr><td>rclone remote（OneDrive 等）</td><td><code>rclone:onedrive:Backups/restic/server-a</code></td><td><code>rclone_config</code></td></tr>
      </tbody>
    </table>
    <h3>需要憑證的 backend（S3、B2…）</h3>
    <pre v-pre><code>sudo install -m 600 /dev/null /etc/homelab-backup/repository.env
sudo editor /etc/homelab-backup/repository.env</code></pre>
    <pre v-pre><code>AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...</code></pre>
    <p>每行一個 <code>KEY=VALUE</code>，不處理引號或變數展開；在 <code>config.yaml</code> 設定 <code>repository_env_file: /etc/homelab-backup/repository.env</code>。</p>
    <h3>rclone remote（例如 OneDrive）</h3>
    <pre v-pre><code>sudo rclone config \
  --config /etc/homelab-backup/rclone/rclone.conf</code></pre>
    <ul>
      <li>選擇 <code>n</code> 建立 remote，名稱需與 <code>repository</code> 中的 remote 相同（例如 <code>onedrive</code>）。</li>
      <li>依提示選擇 storage 並完成授權。</li>
    </ul>
    <pre v-pre><code>sudo chmod 600 /etc/homelab-backup/rclone/rclone.conf
sudo rclone lsd onedrive: \
  --config /etc/homelab-backup/rclone/rclone.conf</code></pre>
    <p>並在 <code>config.yaml</code> 設定 <code>rclone_config: /etc/homelab-backup/rclone/rclone.conf</code>。本方案不使用 mount；Restic 直接透過 rclone 存取 remote。</p>
  </section>
</template>
