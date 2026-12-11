<template>
  <section id="web-ui">
    <h2>4. 網頁介面與設定編輯器</h2>
    <p>內建 Web UI 提供日常維運與設定編輯所需的完整功能：</p>
    <table>
      <thead><tr><th>頁面</th><th>主要功能</th></tr></thead>
      <tbody>
        <tr><td>儀表板</td><td>主機與 repository 狀態、全域鎖、各服務排程／上次結果／逾期警示、四個 systemd timers 開關與 journal 檢視。</td></tr>
        <tr><td>快照</td><td>依服務篩選查詢 snapshots（使用 <code>--no-lock</code>，備份中也可瀏覽，60 秒逾時），並提供「下載還原」與刪除（可選 <code>prune</code>）。本機沒有 <code>backup.yaml</code> 的服務快照會標示「缺少 backup.yaml」，可勾選「只顯示缺少 backup.yaml」篩選。</td></tr>
        <tr><td>還原</td><td>檢視已下載至 <code>restore_root</code> 的複本，執行「套用」（可勾選啟動 Compose stack）或「刪除」。本機沒有 <code>backup.yaml</code> 的服務可先「審核 backup.yaml」：檢查快照內容後安裝，再套用。</td></tr>
        <tr><td>任務</td><td>即時查看與取消任務輸出；涵蓋立即備份、<code>validate</code>、repository 測試／初始化／檢查／維護／解鎖與下載還原。</td></tr>
        <tr><td>排程</td><td>修改各服務 <code>cron</code>、啟用狀態、<code>retry_after</code>、<code>max_lateness</code> 並預覽接下來 5 次執行時間（只改 <code>schedule:</code> 區塊、保留註解），支援單一服務「立即執行」。</td></tr>
        <tr><td>儲存</td><td>管理 Restic 密碼（接回既有 repository 用，不更改 repository 金鑰）、<code>repository_env_file</code> 憑證與 <code>rclone</code> remote 精靈。</td></tr>
        <tr><td>設定編輯器</td><td>編輯 <code>config.yaml</code> 與各服務 <code>backup.yaml</code>（含一致性模式、五階段 actions 與來源分組）。</td></tr>
        <tr><td>設定</td><td>變更管理員密碼、設定 TOTP 兩步驟驗證與 Passkey，並可前往稽核紀錄（<code>/var/lib/homelab-backup/web/audit.log</code>）。</td></tr>
      </tbody>
    </table>

    <h3>設定檔編輯器的兩種方式</h3>
    <ul>
      <li><strong>伺服器設定</strong>：列出主機的 <code>config.yaml</code> 與服務目錄；開啟服務的 <code>backup.yaml</code> 後可掃描目錄選擇 Compose 檔案，並在「備份來源與分組」按「從伺服器檔案建立」挑選目錄規則。新建時會依目錄內的 Compose 檔案預先填好服務、來源與 volumes，既有設定可按「從 Compose 加入缺少的來源」；一份 <code>backup.yaml</code> 對應一個 Compose project，可合併多個 Compose 檔案並包含多個服務。儲存前會預覽差異；整份存檔會移除 YAML 註解，只改排程請用「排程」頁。</li>
      <li><strong>本機 YAML</strong>：可在瀏覽器獨立建立、匯入或下載 YAML 草稿。需要分組時可在主機服務目錄執行 <code>backupctl inventory</code>（不需 root），再貼上或匯入輸出的 JSON Lines（只含相對路徑與類型，不跟隨 symlink）。</li>
    </ul>
    <div class="box warn">
      網頁寫入設定前會比對載入時的 ETag（<code>If-Match</code>）與驗證結果，全域鎖被佔用時會拒絕覆寫 <code>config.yaml</code>、<code>backup.yaml</code> 與儲存憑證並保留草稿（只改排程不受全域鎖阻擋）；寫入前在同目錄保留最新 5 份 <code>檔名.bak.時間</code>，以 <code>0600</code> 原子寫入。瀏覽器無法檢查主機權限、filesystem 與 Compose 插值，存檔後請執行 <code>sudo backupctl validate</code>。
    </div>
    <p>
      網頁任務預設以 <code>systemd-run</code> 啟動為獨立 transient unit（<code>homelab-backup-task-&lt;ID&gt;.service</code>，需 systemd 240+），重啟或升級網頁服務不中斷任務；無 systemd 環境可使用 <code>backupctl web serve --task-backend=child</code>。
    </p>
  </section>

  <section id="web-security">
    <h2>5. 遠端存取、反向代理與 2FA</h2>
    <p>
      網頁設定檔位於 <code>/etc/homelab-backup-web/web.yaml</code>（獨立於 <code>/etc/homelab-backup</code>，避免被 <code>config import</code> 覆蓋）：
    </p>
    <pre v-pre><code>listen: 127.0.0.1:8765
idle_timeout: 15m        # 1m～24h；背景輪詢不計入活動
session_max_age: 12h     # 登入後最長有效時間（最長 720h）
allow_remote: false      # 非 loopback 位址需 true（HTTPS），或明確寫 insecure（不加密）
tls_cert_file: ""        # 沒有可用憑證時自動改用自簽憑證
tls_key_file: ""
trusted_hosts: []        # 反向代理或 0.0.0.0 時必填；未列出的 Host 回傳 421
trusted_proxies: []      # 反向代理 IP 或 CIDR，例如 [127.0.0.1]</code></pre>
    <p>
      TLS 憑證檔案更新後會自動重新載入，不需重啟服務。對外監聽且沒有可用憑證（未設定、無法載入或已過期）時會自動使用自簽憑證；瀏覽器會顯示警告，接受前請核對 <code>homelab-backup-web.service</code> journal 中的 SHA-256 指紋，且可能無法使用 Passkey。放在 Caddy／Traefik／Nginx 後面時，<code>listen</code> 維持 <code>127.0.0.1:8765</code>，將對外網域加入 <code>trusted_hosts</code>、代理位址加入 <code>trusted_proxies</code>（僅信任代理送來的 <code>X-Forwarded-For</code> 與 <code>X-Forwarded-Proto</code>）。
    </p>
    <pre v-pre><code># Caddyfile 範例
backup.example.com {
    reverse_proxy 127.0.0.1:8765
}</code></pre>
    <div class="box warn">
      管理員密碼等同 root 權限，切勿將網頁直接暴露在網際網路。連續驗證失敗 5 次會暫時鎖定來源；重設密碼會強制登出所有瀏覽器。
    </div>
    <h3>兩步驟驗證（TOTP）與 Passkey</h3>
    <ul>
      <li><strong>驗證器 App（TOTP）</strong>：在「設定」頁掃描 QR code 並輸入 6 位數驗證碼啟用（容許前後 30 秒誤差，需確保主機與手機時間同步）。</li>
      <li><strong>Passkey</strong>：綁定建立時的主機名稱（<code>http://localhost:8765</code> 或反向代理 HTTPS 網域均可，<strong>不能使用 IP 位址</strong>或無 HTTPS 的區網名稱），可直接登入並作為身分再確認（5 分鐘內不重複詢問）。</li>
      <li><strong>只用 Passkey</strong>：註冊 Passkey 後可在設定頁「移除密碼」；移除密碼時無法刪除最後一把 Passkey。</li>
    </ul>
    <p>遺失手機或 Passkey 時，於主機執行清除（只用 Passkey 時需一併重設密碼）：</p>
    <pre v-pre><code>sudo backupctl web 2fa status
sudo backupctl web 2fa reset
sudo backupctl web passwd</code></pre>
  </section>
</template>
