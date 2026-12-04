<template>
  <section id="consistency">
    <h2>11. 一致性模式</h2>
    <table>
      <thead><tr><th>模式</th><th>行為</th><th>適用情境</th></tr></thead>
      <tbody>
        <tr><td><code>stop</code></td><td>停止原本運行的 Compose services，完成備份後重啟。</td><td>持續寫入檔案、raw database volume。</td></tr>
        <tr><td><code>hooks</code></td><td>由 <code>actions.backup.before/finally</code> 產生一致資料並清理。</td><td>SQL dump、RCON save、應用快照。</td></tr>
        <tr><td><code>external</code></td><td>不控制服務，要求 writer 已由外部停止。</td><td>外部編排器已靜止的服務、唯讀資料。</td></tr>
        <tr><td><code>live</code></td><td>直接同步；偵測到 writer 時標成 <code>best-effort</code>。</td><td>可接受 fuzzy copy 的可重建內容。</td></tr>
        <tr><td><code>snapshot</code></td><td>對 Btrfs subvolume 建唯讀 snapshot，其餘來源直接同步。</td><td>需要低停機時間的檔案型服務。</td></tr>
        <tr><td><code>files</code></td><td>只同步 path sources，不呼叫 Docker；inventory 保守標為 <code>best-effort</code>。</td><td>主機檔案與由 Actions 協調的非 Docker 服務。</td></tr>
      </tbody>
    </table>
    <div class="box warn">不確定時先使用 <code>stop</code>。它最保守，也最容易實際驗證還原結果。</div>
    <h3>Stop 與 hooks</h3>
    <pre v-pre><code>consistency:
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
    finally: []</code></pre>
    <h3>純檔案模式</h3>
    <pre v-pre><code>consistency:
  mode: files

sources:
  paths:
    - id: data
      path: /srv/example
  volumes: []</code></pre>
    <p>
      <code>files</code> 不允許 <code>compose</code> 或 Docker volume，也不偵測 writer。
      可使用 backup／restore Actions 協調外部服務；files mode 不會自行啟停外部
      服務，也不可使用 <code>--start</code>。
    </p>
    <h3>統一的 Backup／Restore actions</h3>
    <p>
      <code>actions.backup</code> 與 <code>actions.restore</code> 共用
      before、after、finally、on_success、on_failure 五個 phase。每個 action
      必須擇一使用不經 shell 的 command argv，或 inline Bash script。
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
    <p>
      每個 action 都要設定 <code>run_as</code>，可用本機帳號或 <code>"UID:GID"</code>。
      相對 executable 會被拒絕；root action 的程式及父目錄必須由 root 擁有且不可由他人寫入。
    </p>
    <p>
      <code>actions.backup</code> 的 action 可加 <code>skip_if_not_running: &lt;容器名稱&gt;</code>（或名稱清單）：
      只有確定容器不存在或未執行時才略過並記錄警告，備份照常進行但標記為 <code>best-effort</code>；
      無法判斷容器狀態時仍會執行。<code>actions.restore</code> 不接受此欄位。
    </p>
    <div class="box warn">
      Restic 成功後，required on-success action 即使失敗也無法撤回已提交的 snapshot。
      restore.after 失敗時應用維持停止。密碼與 token 不要放入 argv，應使用
      root-only 設定或 secret。
    </div>
    <p>
      <code>snapshot</code> 的暫存 subvolume 會放在來源外部、同一 Btrfs filesystem
      且受 root 保護的 workspace，並由 journal 追蹤與回收。若找不到安全且可見的
      共同父目錄就拒絕 snapshot；多個 subvolume 依序建立，不保證跨 subvolume 原子性。
    </p>
  </section>

  <section id="sources">
    <h2>12. Bind mount 與 named volume</h2>
    <h3>Bind mount 與篩選規則</h3>
    <pre v-pre><code># compose.yaml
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
        - mods/cache/**</code></pre>
    <p>
      <code>include</code> 是相對來源根目錄的 rsync 白名單，只適用於目錄；
      <code>exclude</code> 優先。空間預檢與原地還原使用相同規則，避免覆蓋未納入備份的現場資料。
    </p>
    <h3>路徑來源安全邊界</h3>
    <ul>
      <li>受 root 保護的本機 <code>backup.yaml</code> 授權其中宣告的確切 path。</li>
      <li>程式從 <code>/</code> 以固定 descriptor 逐層開啟來源與目標；中間 symlink 會被拒絕。</li>
      <li>來源本身可以是 NTFS 等 filesystem 的 mount point，但來源下方的 nested mount 一律拒絕。</li>
      <li>來源本身是 symlink 時只保存 link 與目標字串，不跟隨 referent。</li>
      <li>NTFS 的 UID/GID、mode、ACL、xattr、symlink 與 hardlink 保存能力取決於驅動與掛載選項。</li>
      <li>一般 path source 可位於 Linux 可存取的 filesystem；NFS、autofs、FUSE、ZFS 等非 Btrfs filesystem 也可作 file-level、best-effort 備份，但斷線或 automount 尚未就緒時不保證可用，metadata 與 POSIX 語意取決於 filesystem 和 mount options，且不提供 snapshot consistency。來源內 nested mount 不支援。</li>
      <li>保存普通檔案、目錄、symlink、ACL、xattr 與 hardlink；來源目錄內的 FIFO、socket 與 device node 會原樣複製，不會讓備份失敗；socket 還原後不會重建，由服務啟動時自行產生。來源路徑本身必須是檔案、目錄或 symlink。</li>
      <li>inventory 保存數字 UID/GID 與 mode，讓全新 rebuild 能重建正確的資料祖先。</li>
    </ul>
    <h3>Compose named volume</h3>
    <pre v-pre><code># compose.yaml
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
      compose_volume: db-data</code></pre>
    <p><code>compose_volume</code> 是 Compose 頂層邏輯 key，工具會透過 <code>docker compose config --format json</code> 解析實際名稱。</p>
    <h3>外部 named volume</h3>
    <pre v-pre><code>sources:
  volumes:
    - id: shared-data
      name: company_shared_data</code></pre>
    <p><code>name</code> 只接受 Docker 管理的 volume 名稱，不接受 host path 或 mount option。</p>
    <h3>Anonymous volume</h3>
    <p><code>/data</code> 這類 anonymous volume 沒有穩定名稱，應改成 Compose named volume 才適合宣告式備份。</p>
  </section>

  <section id="cron">
    <h2>13. Cron 排程</h2>
    <p>格式固定為標準五欄：<code>分鐘 小時 日期 月份 星期</code>。</p>
    <table>
      <thead><tr><th>表達式</th><th>意義</th></tr></thead>
      <tbody>
        <tr><td><code>0 2 * * *</code></td><td>每天 02:00</td></tr>
        <tr><td><code>0 2,8,14,20 * * *</code></td><td>每天 02:00、08:00、14:00、20:00</td></tr>
        <tr><td><code>*/15 * * * *</code></td><td>每 15 分鐘</td></tr>
        <tr><td><code>0 */6 * * *</code></td><td>每 6 小時整點</td></tr>
        <tr><td><code>30 3 * * mon-fri</code></td><td>週一到週五 03:30</td></tr>
      </tbody>
    </table>
    <p>排程器每 5 分鐘掃描，實際開始可能晚數分鐘。執行期間經過的時點不排隊；完成後等待下一個有效時點。</p>
    <ul>
      <li>systemd oneshot 不會同時啟動第二份相同 service。</li>
      <li>全域 <code>flock</code> 阻止備份、還原與維護重疊。</li>
      <li>多個到期服務依序執行，不平行寫入 repository。</li>
    </ul>
    <h3>失敗重試</h3>
    <pre v-pre><code>schedule:
  cron: "0 */6 * * *"
  retry_after: 30m
  max_lateness: 2h</code></pre>
    <p>失敗後至少等 30 分鐘；若該時點已遲到超過 2 小時，放棄並等待下一時點。</p>
  </section>

  <section id="retention">
    <h2>14. 每個服務的保留策略</h2>
    <pre v-pre><code>retention:
  keep_last: 8
  keep_daily: 14
  keep_weekly: 8
  keep_monthly: 12
  keep_yearly: 3</code></pre>
    <table>
      <thead><tr><th>欄位</th><th>意義</th></tr></thead>
      <tbody>
        <tr><td><code>keep_last</code></td><td>保留最新 N 份。</td></tr>
        <tr><td><code>keep_hourly</code></td><td>最近 N 個有 snapshot 的小時，各留一份。</td></tr>
        <tr><td><code>keep_daily</code></td><td>最近 N 個有 snapshot 的日期，各留一份。</td></tr>
        <tr><td><code>keep_weekly</code></td><td>最近 N 個有 snapshot 的週，各留一份。</td></tr>
        <tr><td><code>keep_monthly</code></td><td>最近 N 個有 snapshot 的月份，各留一份。</td></tr>
        <tr><td><code>keep_yearly</code></td><td>最近 N 個有 snapshot 的年份，各留一份。</td></tr>
      </tbody>
    </table>
    <div class="box warn">
      多個條件採聯集，符合任一規則就保留。若要嚴格只留最新 30 份，只設定 <code>keep_last: 30</code>。
    </div>
  </section>

  <section id="examples">
    <h2>15. 服務範例</h2>
    <table>
      <thead><tr><th>檔案</th><th>重點</th></tr></thead>
      <tbody>
        <tr><td><code>examples/minecraft.backup.yaml</code></td><td>停止服務後備份 bind mount。</td></tr>
        <tr><td><code>examples/ghost.backup.yaml</code></td><td>同時備份 bind mount 與 MySQL named volume。</td></tr>
        <tr><td><code>examples/palworld.backup.yaml</code></td><td>以 Btrfs snapshot 與 action 實作低停機備份。</td></tr>
        <tr><td><code>examples/files.backup.yaml</code></td><td>不依賴 Docker、使用 Actions 協調外部服務的純檔案備份。</td></tr>
        <tr><td><code>examples/postgres.backup.yaml</code></td><td>PostgreSQL 線上 logical dump 與自動 pg_restore。</td></tr>
      </tbody>
    </table>
    <div class="box warn">資料庫建議用 <code>hooks</code> 產生 logical dump；若備份 raw volume，還原環境應使用相同產品與 major version。</div>
  </section>
</template>
