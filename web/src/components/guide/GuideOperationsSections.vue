<template>
  <section id="validate">
    <h2>16. 驗證並初始化 repository</h2>
    <pre v-pre><code>sudo backupctl services
sudo backupctl validate</code></pre>
    <p>驗證內容包括：</p>
    <ul>
      <li>全域 YAML、所有 manifest 與全域唯一 service ID。</li>
      <li>控制目錄 ownership、權限、symlink 與 filesystem 邊界。</li>
      <li>Compose 設定、required paths 與 Docker volumes。</li>
      <li>Cron、retention、consistency、helper image、Restic、rsync，以及 rclone repository 需要的 rclone。</li>
    </ul>
    <h3>第一次建立 repository</h3>
    <pre v-pre><code>sudo backupctl repo test   # exit 10 表示位置可連線但尚未初始化
sudo backupctl repo init</code></pre>
    <div class="box warn"><code>repo init</code> 只在 repository 尚不存在時執行；重建主機並連回既有 repository 時不要執行。</div>
  </section>

  <section id="first-backup">
    <h2>17. 執行首次備份</h2>
    <pre v-pre><code>sudo backupctl backup advent-of-ascension-plus-2026
sudo backupctl snapshots advent-of-ascension-plus-2026</code></pre>
    <p>
      指定服務時，snapshots 也會依目前 manifest 顯示唯讀 retention preview 與保留原因；
      不會執行 forget 或 prune。
    </p>
    <h3>刪除指定 snapshot</h3>
    <pre v-pre><code>sudo backupctl snapshots delete advent-of-ascension-plus-2026 01234567
sudo backupctl snapshots delete advent-of-ascension-plus-2026 01234567 --prune --yes</code></pre>
    <h3>備份全部啟用服務</h3>
    <pre v-pre><code>sudo backupctl backup</code></pre>
    <p>批次工作會隔離單一服務錯誤；只有所有來源 staging 完成後才提交 snapshot，最後統一回報失敗摘要。</p>
    <p>空間不足時預設中止；只有人工操作可加上：</p>
    <pre v-pre><code>sudo backupctl backup advent-of-ascension-plus-2026 --allow-low-space
sudo backupctl status</code></pre>
    <div class="box warn">人工放行不代表複製一定成功；遇到 <code>ENOSPC</code> 仍會失敗並清除半成品 staging。</div>
  </section>

  <section id="restore-test">
    <h2>18. 還原、選取與一次還原全部服務</h2>
    <p>不指定 ID 時會列出 repository 內的服務並開啟互動選單，所有項目預設勾選：</p>
    <pre v-pre><code>sudo backupctl restore</code></pre>
    <table>
      <thead><tr><th>按鍵</th><th>功能</th></tr></thead>
      <tbody>
        <tr><td>↑／↓</td><td>移動游標</td></tr>
        <tr><td>Space</td><td>切換目前服務</td></tr>
        <tr><td>A</td><td>全選或全部取消</td></tr>
        <tr><td>Enter</td><td>確認</td></tr>
        <tr><td>Q／Esc</td><td>取消</td></tr>
      </tbody>
    </table>
    <h3>批次與指定 snapshot</h3>
    <pre v-pre><code>sudo backupctl restore --all
sudo backupctl restore --all --apply --start --yes
sudo backupctl restore minecraft ghost --apply
sudo backupctl restore minecraft --snapshot 01234567 --apply</code></pre>
    <p>
      還原其他主機寫入的快照：<code>sudo backupctl snapshots --from-host OLD</code> 與
      <code>sudo backupctl restore SERVICE --from-host OLD --yes</code>（<code>OLD</code> 是舊主機的 <code>host_id</code>）。
    </p>
    <p>非 TTY 的所有 restore 都必須明確加入 <code>--yes</code>；空間不足則需另加 <code>--allow-low-space</code>。</p>
    <h3><code>backup.yaml</code> 還原規則</h3>
    <ul>
      <li><strong>現有部署：</strong>受保護的本機 manifest 決定所有 path 與 volume target，並須與 snapshot inventory 相符。</li>
      <li><strong>全新重建：</strong>先只下載並審核 snapshot manifest，再安裝為受保護的本機 manifest，完成 validate 後使用 <code>backupctl restore apply</code>。</li>
      <li><strong>混合狀態：</strong>只有部分 target 存在時一律拒絕，不猜測身分或覆寫。</li>
      <li>snapshot manifest 只描述備份內容，不能單獨授權 root 寫入；<code>--yes</code> 也只確認執行。</li>
      <li><code>--restore-manifest</code> 只允許安全投影一致的 manifest；<code>--keep-manifest</code> 保留本機版本。</li>
      <li>只下載 snapshot 不執行 action；只有 apply 會執行 <code>actions.restore</code>。</li>
    </ul>
    <h3>Restore actions</h3>
    <p>
      順序固定為 before、資料還原、after、finally、服務狀態協調、on_success；
      失敗時先執行 finally／on_failure，再停止 action 額外啟動的 containers
      並完成 rollback 或服務狀態協調。after 適合在 dump 已發布、應用尚未重啟時
      執行資料庫匯入。資料已修改後 required action 失敗會維持 fail-closed。
    </p>
    <h3>全新服務的兩階段重建</h3>
    <pre v-pre><code>sudo backupctl restore minecraft

sudo install -d -o root -g root -m 0700 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml

sudo backupctl validate
sudo backupctl restore apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes</code></pre>
    <p>請以實際 restore ID 與審核後選定的 <code>services_root</code> 子目錄取代範例值。</p>
    <div class="box warn">
      若 <code>_meta/inventory.json</code> 有 <code>present: true</code> 的 Compose volume，
      請核對 <code>actual_name</code> 與還原的 Compose 設定。套用時會先發布
      Compose files，再以 <code>docker compose config --format json</code> 解析實際名稱、
      driver、driver options 與 labels。工具只執行 <code>docker volume create</code>
      建立需要還原的 named volume，補上 Compose identity 與本次操作 ownership labels；
      此階段不建立 image、container 或 network。<code>external: true</code> 不屬於
      自動建立與安全 rollback 的範圍，必須另行管理與還原。
    </div>
    <p>只下載時資料保留在 <code>/var/lib/homelab-backup/restores/&lt;service&gt;/&lt;timestamp&gt;</code>；可清理：</p>
    <pre v-pre><code>sudo backupctl restore clean minecraft/20260717-120000-000000001 --yes
sudo backupctl restore clean --all --yes</code></pre>
    <div class="box warn">上線前至少實際執行一次 <code>restore --apply</code>；成功上傳不等於能成功還原。</div>
  </section>

  <section id="enable">
    <h2>19. 啟用自動排程</h2>
    <p>先確認 validate、每個服務首次備份、實際還原測試與主機外的加密設定備援均已完成。</p>
    <pre v-pre><code>sudo systemctl enable --now homelab-backup.timer
sudo systemctl enable --now homelab-backup-maintenance.timer
sudo systemctl enable --now homelab-backup-check.timer
sudo systemctl enable --now homelab-backup-status.timer

systemctl list-timers 'homelab-backup*'
systemctl status homelab-backup.timer</code></pre>
    <p>每 5 分鐘 timer 執行 <code>backupctl run-due</code>，只備份當下到期的服務。每週 maintenance 執行 retention 與 prune，check timer 另外執行 <code>restic check</code>。</p>
    <p>告警只支援 healthchecks（<code>https://hc-ping.com/&lt;uuid&gt;</code>，或路徑含 <code>/ping/</code> 的自架 healthchecks），本機不保存任何告警狀態；何時通知、是否重複通知都由 healthchecks 決定。將 ping URL 寫入 <code>alert.notify_url_file</code> 指向的檔案（root 擁有、0600、https），並在 healthchecks 端把該 check 設為 period 6 小時、grace 至少 1 小時。</p>
    <ul>
      <li>status timer 每 6 小時執行 <code>backupctl status --notify</code>（不等全域鎖），是唯一會送出成功 ping 的指令，而且只在一切正常時送出。</li>
      <li>下列任一情況會改送 <code>/fail</code> 並附上每個問題一行的說明：服務太久沒有成功備份、全域鎖被持有超過 <code>alert.max_lock_age</code>（預設 13h）、status 本身出錯、有排程的服務最近一次備份失敗、或 backup／maintenance／check unit 仍被 systemd 標記為 failed。</li>
      <li><code>status</code> 的結束碼不變：服務過期或鎖卡住時回傳 2，status 本身出錯回傳 1；後兩種情況只影響 ping，不影響結束碼。</li>
      <li>任一 service 失敗都會觸發 <code>homelab-backup-notify@</code>：一律在 journal 記錄 ALERT，並送出含 unit 名稱、systemd 結果與該 unit 最後 30 行 journal 的 <code>/fail</code>。重複失敗每次都會 ping，check 已經是 down 時 healthchecks 不會重複通知。</li>
      <li>問題排除後，check 要到下一次 status 執行才會恢復（最多 6 小時），也可手動執行 <code>sudo systemctl start homelab-backup-status.service</code>。</li>
      <li>未設定 URL、或 URL 不是 healthchecks ping URL 時只會印出 WARNING 並略過 ping，journal 的 ALERT 與結束碼照常。</li>
    </ul>
    <p>通知內容會離開主機，請使用自己的 healthchecks 專案或信任的自架服務。</p>
  </section>

  <section id="monitor">
    <h2>20. 監控與 repository 維護</h2>
    <pre v-pre><code># 服務紀錄
journalctl -u homelab-backup.service -n 200 --no-pager
journalctl -u homelab-backup.service -f

# 狀態與快照
sudo backupctl status
sudo backupctl snapshots

# 預覽與正式維護
sudo backupctl repo maintain --dry-run
sudo backupctl repo maintain
sudo backupctl repo check</code></pre>
    <h3>非正常中斷後移除 stale lock</h3>
    <pre v-pre><code>sudo backupctl repo unlock</code></pre>
    <p>只有確認沒有其他 Restic process 執行時才能使用；本機 <code>flock</code> 會隨 process 自動釋放。</p>
  </section>

  <section id="secrets">
    <h2>21. 災難復原必要材料</h2>
    <table>
      <thead><tr><th>材料</th><th>用途</th></tr></thead>
      <tbody>
        <tr><td><code>backupctl</code> 執行檔</td><td>從 GitHub Releases 重新下載安裝。</td></tr>
        <tr><td><code>homelab-backup-configs.zip.age</code></td><td>加密保存 Restic 密碼、全域設定，以及有使用時的 rclone 設定與 backend 憑證。</td></tr>
        <tr><td>對應 SSH 私鑰</td><td>解密設定 archive；保存在 Bitwarden 或離線媒體。</td></tr>
        <tr><td>Restic repository（備份目的地）</td><td>保存服務資料、快照、Compose、manifest 與目錄 metadata。</td></tr>
      </tbody>
    </table>
    <div class="box ok">不必另外備份整個 <code>/srv/stacks</code>；private Git 只是額外版本管理。</div>
    <div class="box warn">遺失 Restic 密碼後，即使 repository 還在也無法解密。</div>
    <h3>單檔加密備份（不需設定檔）</h3>
    <p>
      <code>backupctl archive create/extract/list</code> 以通關密語把檔案或目錄封成單一加密 tar.gz，
      不需安裝或設定檔，適合臨時搬移或另存一份。用法與限制見 README 的「單檔加密備份」。
    </p>
  </section>

  <section id="disaster">
    <h2>22. 主機全毀後的最短重建流程</h2>
    <h3>1. 重新下載並安裝</h3>
    <p>依 README 的「全新安裝」從 GitHub Releases 下載並驗證 <code>backupctl</code>，再安裝：</p>
    <pre v-pre><code>sudo ./backupctl-linux-amd64 install   # aarch64 改用 backupctl-linux-arm64</code></pre>
    <h3>2. 放回必要設定</h3>
    <p>準備加密設定 archive（例如 clone 保存它的 private repository）與 Bitwarden 中的 SSH 私鑰，在該目錄執行：</p>
    <pre v-pre><code>cd ~/Apps/homelab-backup-private
sudo backupctl config import</code></pre>
    <h3>3. 測試 repository</h3>
    <pre v-pre><code>sudo backupctl repo test
sudo backupctl snapshots</code></pre>
    <div class="box warn">這是連回既有 repository，<strong>不要執行 <code>backupctl repo init</code></strong>。</div>
    <h3>4. 下載、審核並安裝各服務 manifest</h3>
    <pre v-pre><code>sudo backupctl restore --all

# 對每個服務審核 _meta/backup.yaml，安裝到 services_root 下的預定位置
sudo install -d -o root -g root -m 0700 /srv/stacks/minecraft
sudo install -o root -g root -m 0600 \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml \
  /srv/stacks/minecraft/backup.yaml
sudo backupctl validate</code></pre>
    <h3>5. 使用已安裝的本機 manifest 套用資料</h3>
    <pre v-pre><code>sudo backupctl restore apply minecraft \
  /var/lib/homelab-backup/restores/minecraft/RESTORE_ID \
  --start --yes</code></pre>
    <h3>6. 檢查服務，最後才開排程</h3>
    <pre v-pre><code>docker ps
cd "/srv/stacks/Minecraft/Advent of Ascension Plus-2026"
docker compose ps
docker compose logs --tail=200

sudo systemctl enable --now homelab-backup.timer
sudo systemctl enable --now homelab-backup-maintenance.timer
sudo systemctl enable --now homelab-backup-check.timer
sudo systemctl enable --now homelab-backup-status.timer</code></pre>
  </section>
</template>
