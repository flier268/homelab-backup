<template>
  <section id="backup-and-snapshots">
    <h2>12. 驗證、備份與快照管理</h2>
    <p>在 Web UI 可由「任務」或「排程」觸發驗證、測試儲存庫與立即備份；於主機 CLI 執行：</p>
    <pre v-pre><code>sudo backupctl services
sudo backupctl validate
sudo backupctl repo test    # exit 10 表示位置可連線但尚未初始化
sudo backupctl repo init    # 僅全新 repository 需要；接回既有 repository 勿執行</code></pre>
    <p>執行備份與檢視、刪除快照：</p>
    <pre v-pre><code>sudo backupctl backup minecraft
sudo backupctl backup                                          # 備份全部啟用服務
sudo backupctl backup minecraft --allow-low-space              # 略過 staging 1 GiB 空間保護（run-due 不略過）
sudo backupctl snapshots minecraft                             # 含唯讀 retention preview
sudo backupctl snapshots --from-host OLD                       # 查詢其他主機快照
sudo backupctl snapshots --missing-manifest                    # 只列出本機沒有 backup.yaml 的服務快照
sudo backupctl snapshots delete minecraft 01234567 --prune --yes</code></pre>
    <p>所有來源 staging 完成才提交 Restic snapshot，任一來源失敗即跳過該服務並清除半成品；成功後立即清除 staging，不在本機保留副本。</p>
  </section>

  <section id="restore-test">
    <h2>13. 還原與跨主機還原</h2>
    <p>Web UI 可在「快照」頁按「下載還原」，再到「還原」頁確認身分後「套用」（可勾選啟動 Compose stack）或「刪除」。CLI 執行不帶參數的 <code>restore</code> 會開啟全選互動選單：</p>
    <pre v-pre><code>sudo backupctl restore --apply --start
sudo backupctl restore --all --restore-manifest --apply --start --yes
sudo backupctl restore minecraft --snapshot 01234567 --apply --yes
sudo backupctl restore minecraft --from-host OLD --yes         # 下載其他主機的快照</code></pre>
    <div class="box warn">非 TTY 一律必須加 <code>--yes</code>；若 <code>restore_root</code> 空間預估不足 1 GiB 須另加 <code>--allow-low-space</code>。<code>--yes</code> 不會略過空間檢查或授權新路徑。</div>
    <h3>還原規則與兩階段全新重建</h3>
    <ul>
      <li><strong>現有部署</strong>：受保護的本機 <code>backup.yaml</code> 決定所有 target 並與 snapshot inventory 交叉驗證；部分 target 存在的混合狀態一律拒絕。</li>
      <li><strong>全新重建</strong>：先只下載、審核 <code>_meta/backup.yaml</code>，再用 <code>restore install-manifest</code> 以 <code>0600</code> 安裝到 <code>services_root</code>（不覆寫既有檔案）並 <code>validate</code>，最後用 <code>restore apply</code> 套用。網頁「還原」頁的「審核 backup.yaml」可完成同樣的審核與安裝：</li>
    </ul>
    <pre v-pre><code>sudo backupctl restore minecraft
sudo less /var/lib/homelab-backup/restores/minecraft/RESTORE_ID/_meta/backup.yaml
sudo backupctl restore install-manifest minecraft /var/lib/homelab-backup/restores/minecraft/RESTORE_ID --yes
sudo backupctl validate
sudo backupctl restore apply minecraft /var/lib/homelab-backup/restores/minecraft/RESTORE_ID --start --yes</code></pre>
    <p>
      只有套用階段會執行 <code>actions.restore</code>（順序：<code>before → 資料還原 → after → finally → 恢復服務 → on_success</code>，失敗則執行 <code>finally → on_failure</code> 並停止多餘容器）。Compose volume 會以 <code>docker compose config --format json</code> 解析後僅建立 volume（不建 image／container／network）；<code>external: true</code> volume 無法納入安全 rollback，須獨立管理。未自動刪除的下載暫存可用 <code>sudo backupctl restore clean --all --yes</code> 清理。
    </p>
  </section>

  <section id="schedule-and-monitor">
    <h2>14. 自動排程、告警與維護</h2>
    <p>可在儀表板直接切換四個 timers（<code>homelab-backup.timer</code> 須至少有一個服務成功備份過才能由網頁啟用），或以 CLI 操作：</p>
    <pre v-pre><code>sudo systemctl enable --now homelab-backup.timer              # 每 5 分鐘執行 run-due
sudo systemctl enable --now homelab-backup-maintenance.timer  # 每週執行 repo maintain
sudo systemctl enable --now homelab-backup-check.timer        # 每週執行 repo check
sudo systemctl enable --now homelab-backup-status.timer       # 每 6 小時執行 status --notify

sudo backupctl status
sudo backupctl repo maintain --dry-run
sudo backupctl repo maintain
sudo backupctl repo check
sudo backupctl repo unlock   # 僅確認無其他 restic 程序執行時使用</code></pre>
    <p>
      告警只支援 healthchecks ping URL（<code>https://hc-ping.com/&lt;uuid&gt;</code> 或含 <code>/ping/</code> 的自架服務），設定於 <code>alert.notify_url_file</code>（root-owned <code>0600</code>），可在「通知」頁填寫網址並在儲存前測試；healthchecks 建議設 period 6 小時、grace 至少 1 小時。<code>status --notify</code> 僅在完全正常時送出成功 ping，發現逾期、卡鎖（超過 <code>alert.max_lock_age</code>）、上次失敗或 unit failed 時送出 <code>/fail</code>；任何 unit 失敗也會即時由 <code>homelab-backup-notify@</code> 記錄 <code>ALERT</code> 並送出最後 30 行 journal。
    </p>
    <p>
      另可在 <code>alert.webhooks</code> 設定多個 webhook（Discord、Slack／Mattermost、Microsoft Teams Workflows、Telegram、ntfy、Gotify、通用 JSON、CloudEvents，或以 <code>custom</code> 自訂方法、Content-Type 與內容範本），各自以 <code>min_level</code>（<code>info</code>／<code>warning</code>／<code>error</code>）與選填的 <code>events</code> 清單篩選。事件包括 <code>backup.success</code>／<code>backup.failed</code>、<code>maintenance.*</code>、<code>check.*</code>、<code>status.ok</code>／<code>status.alert</code> 與 <code>unit.failed</code>。網址寫在各自 root-owned <code>0600</code> 的 <code>url_file</code>，可在「通知」頁新增並在儲存前傳送測試，或執行 <code>sudo backupctl notify test [名稱]</code>。
    </p>
  </section>

  <section id="disaster">
    <h2>15. 災難復原與單檔備份</h2>
    <p>主機災難復原必要材料：<code>backupctl</code> 執行檔、加密封存 <code>homelab-backup-configs.zip.age</code>、對應 SSH 私鑰（另存於 Bitwarden 或離線媒體）與 Restic repository。</p>
    <pre v-pre><code># 備份、換 KEY 與放回 /etc/homelab-backup（明文只在 /run tmpfs 短暫存在）
sudo backupctl config export
sudo backupctl config export --rotate configs/homelab-backup-configs.zip.age
sudo backupctl config import   # 非互動加 --yes</code></pre>
    <p>全毀重建最短順序：下載安裝 <code>backupctl</code> → <code>sudo backupctl config import</code> → <code>sudo backupctl repo test</code>（<strong>勿執行 <code>repo init</code></strong>）與 <code>snapshots</code> → 兩階段還原審核 manifest 並 <code>restore apply --start --yes</code> → 檢查容器正常後啟用四個 timers。</p>
    <h3>免設定單檔加密備份（<code>archive</code>）</h3>
    <pre v-pre><code>sudo ./backupctl archive create /mnt/photos /home/me/notes.txt -o photos.tar.gz.age
sudo ./backupctl archive extract photos.tar.gz.age --to /tmp/out
./backupctl archive list photos.tar.gz.age
# 僅有 age 與 GNU tar 的主機也可解開：
age -d photos.tar.gz.age | tar --xattrs -xzpf -</code></pre>
  </section>

  <section id="upgrade">
    <h2>16. 升級、指令變更與解除安裝</h2>
    <pre v-pre><code>sudo backupctl upgrade                                          # 1.4.0+ 線上單檔升級
sudo /usr/local/lib/homelab-backup/previous/backupctl install   # 回到前一版（不降版請見注意事項）
sudo backupctl uninstall                                        # 移除服務與執行檔，保留 /etc 與 /var
sudo backupctl uninstall --purge                                # 一併清除本機設定、網頁設定、state 與 cache</code></pre>
    <div class="box warn"><strong>1.3.1 及更早版本</strong>無法以 <code>upgrade</code> 直接升級（舊版尋找已移除的 <code>.tar.gz</code> 發行檔），請重新下載新版靜態執行檔執行一次 <code>sudo ./backupctl-linux-&lt;arch&gt; install</code>。</div>
    <p>1.3 起指令依對象分組，下列舊名稱於 1.5 前仍會印出警告並代為執行（服務名稱恰為 <code>delete</code>／<code>apply</code>／<code>clean</code> 時請使用 <code>--</code>，例如 <code>backupctl snapshots -- delete</code>）：</p>
    <table>
      <thead><tr><th>舊名稱</th><th>新名稱</th><th>舊名稱</th><th>新名稱</th></tr></thead>
      <tbody>
        <tr><td><code>list</code></td><td><code>services</code></td><td><code>delete-snapshot</code></td><td><code>snapshots delete</code></td></tr>
        <tr><td><code>init</code></td><td><code>repo init</code></td><td><code>apply</code></td><td><code>restore apply</code></td></tr>
        <tr><td><code>repo-test</code></td><td><code>repo test</code></td><td><code>cleanup-restores</code></td><td><code>restore clean</code></td></tr>
        <tr><td><code>check</code></td><td><code>repo check</code></td><td><code>config backup</code></td><td><code>config export</code></td></tr>
        <tr><td><code>maintenance</code></td><td><code>repo maintain</code></td><td><code>config restore</code></td><td><code>config import</code></td></tr>
        <tr><td><code>unlock</code></td><td><code>repo unlock</code></td><td><code>docs</code></td><td><code>web url</code></td></tr>
      </tbody>
    </table>
  </section>
</template>
