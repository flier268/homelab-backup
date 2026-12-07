<template>
  <section id="consistency">
    <h2>9. 一致性模式與 Actions</h2>
    <table>
      <thead><tr><th>模式</th><th>行為</th><th>適用情境</th></tr></thead>
      <tbody>
        <tr><td><code>stop</code></td><td>停止原本運行的 Compose services，完成 staging 後重啟。</td><td>持續寫入檔案、raw database volume。</td></tr>
        <tr><td><code>hooks</code></td><td>由 <code>actions.backup.before/finally</code> 產生一致資料並清理。</td><td>SQL dump、RCON save、應用快照。</td></tr>
        <tr><td><code>external</code></td><td>不控制服務，偵測到 Docker writer 時拒絕備份。</td><td>外部編排器已靜止的服務、唯讀資料。</td></tr>
        <tr><td><code>live</code></td><td>直接同步；偵測到 writer 時標成 <code>best-effort</code>。</td><td>編輯器新建設定的預設；資料庫須搭配 dump actions。</td></tr>
        <tr><td><code>snapshot</code></td><td>對 Btrfs subvolume 建唯讀 snapshot，其餘來源直接同步；有 writer 時非 subvolume 來源標為 <code>best-effort</code>。</td><td>需要低停機時間的檔案型服務。</td></tr>
        <tr><td><code>files</code></td><td>只同步 path sources，不呼叫 Docker；inventory 保守標為 <code>best-effort</code>。</td><td>主機檔案與由 Actions 協調的非 Docker 服務。</td></tr>
      </tbody>
    </table>
    <div class="box warn">編輯器新建的設定預設使用 <code>live</code>，並為 PostgreSQL、MySQL、MariaDB、MongoDB、SQL Server 與 Redis／Valkey 的官方 image 自動加入資料庫腳本。其他資料庫請自行加入 dump actions 或改用最保守的 <code>stop</code>。手寫設定省略 <code>mode</code> 時仍為 <code>stop</code>。<code>files</code> 模式禁止 <code>compose</code> 與 Docker <code>volumes</code>，不啟停外部服務且不可搭配 <code>--start</code>。</div>

    <h3>統一的 Backup／Restore actions</h3>
    <p>
      <code>actions.backup</code> 與 <code>actions.restore</code> 共用 <code>before</code>、<code>after</code>、<code>finally</code>、<code>on_success</code>、<code>on_failure</code> 五個階段。每項必須擇一使用不經 shell 的 <code>command</code> argv，或由 <code>/bin/bash -euo pipefail -c</code> 執行的 inline <code>script</code>，並指定 <code>run_as</code>（本機帳號或 <code>"UID:GID"</code>）。
    </p>
    <pre v-pre><code>actions:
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
          docker compose exec -T db restore-command &lt; ./backup/db.dump
        timeout: 600
        required: true
        run_as: root
    finally: []
    on_success: []
    on_failure: []</code></pre>
    <ul>
      <li>相對 executable 會被拒絕；<code>run_as: root</code> 的程式與父目錄必須由 root 擁有且不可由他人寫入。</li>
      <li><code>actions.backup</code> 可選設 <code>skip_if_not_running: &lt;容器名稱&gt;</code>（或名稱清單）：確定容器不存在或未執行時略過該 action 並記錄警告，備份照常進行但標記為 <code>best-effort</code>；無法判斷狀態時仍會執行。<code>actions.restore</code> 不接受此欄位。</li>
      <li><code>on_failure</code> script 會收到 <code>BACKUPCTL_FAILURE_TYPE</code> 與 <code>BACKUPCTL_FAILURE_REASON</code> 環境變數；密碼與 token 切勿放入 <code>command</code> argv。</li>
      <li><code>snapshot</code> 的暫存唯讀 subvolume 會放在來源外部、同一 Btrfs filesystem 且受 root 保護的 workspace 並以 journal 追蹤；多個 subvolume 依序建立，不保證跨 subvolume 原子性。</li>
    </ul>
  </section>

  <section id="sources">
    <h2>10. Bind mount 與 named volume</h2>
    <h3>Bind mount 與篩選規則</h3>
    <pre v-pre><code>sources:
  paths:
    - id: data
      path: ./data
      include:
        - world/**
        - config/**
        - server.properties
      exclude:
        - mods/cache/**</code></pre>
    <p><code>include</code> 是相對來源根目錄的 rsync 白名單，只適用於目錄；<code>exclude</code> 優先。空間預檢與原地還原使用相同規則，避免覆蓋未納入備份的現場資料。</p>
    <h3>路徑來源安全邊界</h3>
    <ul>
      <li>受 root 保護的本機 <code>backup.yaml</code> 授權其中宣告的確切 path；程式從 <code>/</code> 以固定 descriptor 逐層開啟來源與目標，中間 symlink 一律拒絕。</li>
      <li>來源本身可以是 NTFS 等 filesystem 的 mount point，但來源下方的 nested mount 一律拒絕；來源本身是 symlink 時只保存 link 與目標字串，不跟隨 referent。</li>
      <li>NFS、autofs、FUSE、ZFS、NTFS 等非 Btrfs／ext4 filesystem 可作 file-level、best-effort path source；metadata 與 POSIX 語意取決於驅動與掛載選項，不提供 snapshot consistency。</li>
      <li>保存普通檔案、目錄、symlink、ACL、xattr 與 hardlink；來源目錄內的 FIFO、socket 與 device node 會原樣複製，socket 還原後由服務啟動時自行重建。單一檔案來源同樣保留 ACL 與 xattr。</li>
      <li>Control file（Compose YAML、<code>compose.env_file</code>）還原時一律發布為 <code>root:root</code> 並移除 group／world write 與特殊權限位元；資料來源保留原始數字 UID／GID 與 mode。</li>
    </ul>
    <h3>Named volume 與匿名 volume</h3>
    <pre v-pre><code>sources:
  volumes:
    - id: database
      compose_volume: db-data     # Compose 頂層邏輯 key（透過 docker compose config 解析）
    - id: shared-data
      name: company_shared_data   # Docker 管理的外部 volume 確切名稱</code></pre>
    <p><code>name</code> 只接受 Docker 管理的 volume 名稱，不接受 host path 或 mount option。匿名 volume（例如 <code>- /data</code>）沒有穩定名稱，應改為 Compose named volume。</p>
  </section>

  <section id="examples">
    <h2>11. 服務範例</h2>
    <table>
      <thead><tr><th>檔案</th><th>模式與重點</th></tr></thead>
      <tbody>
        <tr><td><code>examples/minecraft.backup.yaml</code></td><td><code>stop</code>：停止服務後搭配 <code>include</code> 白名單備份 bind mount。</td></tr>
        <tr><td><code>examples/ghost.backup.yaml</code></td><td><code>hooks</code>：容器持續運作，透過 <code>mysqldump</code> 線上匯出與還原時自動匯入資料庫，並備份 <code>./content</code>。</td></tr>
        <tr><td><code>examples/palworld.backup.yaml</code></td><td><code>snapshot</code>：<code>before</code> 執行 RCON save，搭配 Btrfs subvolume 低停機快照。</td></tr>
        <tr><td><code>examples/files.backup.yaml</code></td><td><code>files</code>：不依賴 Docker，使用 Actions 協調外部服務並通報結果。</td></tr>
        <tr><td><code>examples/postgres.backup.yaml</code></td><td><code>hooks</code>：PostgreSQL 線上 <code>pg_dump</code> 與還原時自動 <code>pg_restore</code>。</td></tr>
        <tr><td><code>examples/stickersearchbot.backup.yaml</code></td><td><code>hooks</code>：PostgreSQL（<code>pg_dump</code> + <code>pg_dumpall</code>）與 Redis（<code>redis-cli --rdb</code>）線上不停機備份。</td></tr>
      </tbody>
    </table>
    <div class="box warn">資料庫強烈建議用 <code>hooks</code> 產生 logical dump；若備份 raw volume，還原環境須使用相同資料庫產品與 major version。</div>
  </section>
</template>
