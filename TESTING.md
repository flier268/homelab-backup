# Testing

## Go 測試與建置

macOS 開發機不需安裝 Go；所有 Go 指令都經 `scripts/go-test.sh` 在固定版本的
`golang` container 內以非 root 執行。指令清單（`go-test.sh`、`fmt`、`build`、任意 `go test` 參數）見 `DEVELOPMENT.md`。另有：

```bash
scripts/go-test.sh deps     # go get -u ./... && go mod tidy，更新 go.mod／go.sum
parity/run.sh verify --binary dist/backupctl-linux-amd64   # parity harness，見 parity/README.md
```

開發時可直接執行 `dist/backupctl-linux-amd64`（或在 Linux 上 `go run ./cmd/backupctl`）。
只有從 `/usr/local/lib/homelab-backup/releases/release.*/backupctl`（即
`/usr/local/sbin/backupctl` 指向的位置）執行時，binary 才會取得 release lease 並
使用 release 的 helper image；其他位置一律視為開發執行，不讀
`current`、不改環境變數。

`go test ./...` 也包含 `internal/shelltest`：`scripts/*.sh`、systemd units、
helper Dockerfile、CI workflow 與文件 app 的 repository 合約。
`backupctl install`／`uninstall` 的測試在 `internal/install`（以 fake runner 取代
`apt-get`、`dnf`、`zypper`、`pacman`、`docker`／`podman`、`systemctl`，於暫存 root 下執行完整安裝、rollback、pruning 與 lease
檢查），`backupctl config export`／`import` 的測試在 `internal/configops`（真實的
`age`、`ssh-keygen` 與 `git`，或注入失敗的假 `age`），網頁後端／任務執行器／TOTP／Passkey 測試在 `internal/web` 與 `internal/web/auth`，免設定單檔備份測試在 `internal/archive`。需要 root 或 `runuser` 的案例
在非 root 時明確 skip，於 VM 內以 root 執行。

Rootful Docker 與 Btrfs 真實整合測試為 opt-in（root、Linux 上的 Go）：

```bash
sudo HOMELAB_BACKUP_INTEGRATION=1 \
  HOMELAB_BACKUP_BTRFS_ROOT=/path/on/btrfs \
  HOMELAB_BACKUP_VOLUME_HELPER_IMAGE=homelab/volume-rsync:TAG \
  go test -count=1 -run TestIntegration ./internal/btrfs ./internal/security ./internal/storage
```

未設定時會安全跳過；Btrfs 測試只在明確指定的 Btrfs root 下建立並刪除測試
subvolume。`./vm-test.sh test` 與 `./vm-test.sh e2e gounit` 會以 root 執行它們。

Release workflow 以 `scripts/build-release-assets.sh VERSION REV BIN_DIR OUT_DIR`
產生 release assets（兩個 binary、`SHA256SUMS` 與 `VERSION`）。`backupctl upgrade`
的下載、驗證與安裝流程由 `internal/upgrade` 的單元測試與 parity 的 `upgrade-*`
情境涵蓋。

## Web UI 測試與建置

在 `web/` 目錄執行前端型別檢查、Vitest 單元測試與正式打包（輸出複製至 `webui/dist/`）：

```bash
cd web
pnpm install --frozen-lockfile
pnpm run check
```

Vitest 測試涵蓋 YAML 解析與 schema 驗證、inventory 分組、檔案編輯器、儀表板、任務、排程、儲存與 rclone 精靈、首次設定精靈、session 逾時、TOTP 與 Passkey／只用 Passkey 登入等模組。若要驗證帶有內嵌 Web UI 的完整靜態執行檔建置，先執行 `pnpm run build` 再於 repo 根目錄執行 `HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build`。

## rclone 相容性

Web UI 的 rclone 精靈依賴 rclone 的內部行為。`.github/workflows/rclone-compat.yml` 每年 1、7 月
（及手動觸發）以 `scripts/rclone-compat.sh` 對最新與最舊支援的 rclone 版本驗證。

## 靜態檢查

CI 對每個 tracked shell 腳本（`git ls-files '*.sh'`）執行 `bash -n` 與
`shellcheck`。

## 涵蓋範圍

自動化測試涵蓋 manifest schema 與路徑安全、Cron 解析、staging 清理、
staging symlink 防護、managed-leaf control parent、控制路徑與工作 root 隔離、hook／精確服務重啟、壞
manifest／排程的逐服務隔離、單次停服後同步的 slot 清理、同步時產生的 path inventory、
hook 動態產生 required path，以及 hook 前拒絕缺少的 required named volume、
retention 錯誤彙總、maintenance 後 repository check、snapshot host 範圍、現有部署／全新重建 restore preflight、
required／excluded sources、file／directory 型別漂移、volume 防清空、manifest
原子替換、非 TTY restore 確認政策、設定 archive 的 age 加密、
成員白名單、非 tmpfs fail-closed、跨 UID ciphertext 發布、設定 bundle rollback、
錯誤 KEY 的 rotation rollback，以及
安裝後 launcher。跨 UID 案例需 root 與 `runuser`，條件不符時會明確 skip。
另涵蓋 argv before／finally／success／failure action 的 timeout／required／cleanup
政策、failure reason 環境變數、live writer 降級、Btrfs pinned-FD 建立、
version-1 snapshot state machine、crash recovery、完整身分比對、orphan journal
maintenance、finally 清理與 capture inventory 驗證。
也涵蓋每個 action 強制 `run_as`、supplementary group 清除、root executable
信任檢查，以及 root staging／Docker volume helper 不降權，確保備份與還原能保存
數字 UID/GID、mode、ACL、xattr 與 hardlink。

仍需在實際主機（或真實互動操作）確認的項目：

1. `sudo backupctl validate`、`sudo backupctl repo test` 與測試 snapshot 備份
2. 執行 `sudo backupctl restore <service>`，確認只下載到 private restore workspace，
   不會發布或修改 live manifest／Compose／payload
3. 在隔離環境準備所有 target 均不存在的狀態，執行兩階段重建（`restore apply --start --yes`），確認資料
   完成後才發布 Compose files 與 manifest；並以 `--from-host` 驗證跨主機還原
4. 執行互動式 `sudo backupctl restore`，確認預設全選與鍵盤操作
5. 透過瀏覽器驗證 Web UI：首次設定精靈、儀表板啟用／停用 timers、設定編輯器儲存、rclone OAuth 精靈、TOTP／Passkey 註冊與登入、破壞性操作再確認
6. 執行 `sudo backupctl archive create/extract/list`，確認免設定單檔加密備份與還原
7. 以測試 SSH key 執行 `sudo backupctl config export`、`sudo backupctl config import` 與
   `sudo backupctl config export --rotate`

## 一次性 QEMU VM

若 host 已安裝 `qemu-system-x86_64`、`qemu-img`、`genisoimage`、`curl`、
`ssh` 與 `rsync`，可建立隔離的 Ubuntu 24.04 VM 並執行完整測試：

```bash
./vm-test.sh all
```

腳本會下載官方 cloud image 並以官方 `SHA256SUMS` 驗證，建立 32 GiB sparse
qcow2 root overlay，以及一顆只供測試格式化的 8 GiB Btrfs 虛擬磁碟。Guest
內會安裝 rootful Docker、建立 helper image，然後以 root 執行全部單元測試及
Docker/Btrfs opt-in integration tests。Host 專案透過 SSH 複製；不會掛載 host
Docker socket 或 host filesystem。

常用操作：

```bash
./vm-test.sh test
./vm-test.sh start
./vm-test.sh ssh
./vm-test.sh stop
./vm-test.sh reset
```

`test`（以及預設的 `all`）每次都會先停止現有 VM，刪除並重建 root overlay、
Btrfs 測試磁碟與 cloud-init seed，再執行測試，最後關機。因此前一次執行留下的
檔案、Docker container/volume/image、Btrfs subvolume 或套件不會
影響下一次測試。已驗證且設為唯讀的 Ubuntu base image 與專用 SSH key 會保留，
它們不包含測試執行時產生的狀態。

若 `/dev/kvm` 可讀寫會自動使用 KVM，否則退回較慢的 TCG。VM 狀態保存在
git ignored 的 `.vm-test/`；`reset` 只移除 writable disks 與產生的 seed，保留
已驗證的 base image 和專用 SSH key。

### 端對端測試

先以 `scripts/go-test.sh build` 產生 `dist/backupctl-linux-amd64`（有
`webui/dist` 時會嵌入網頁介面），再執行：

```bash
./vm-test.sh e2e-clean                 # 全新 VM、全部 phase，最後關機
./vm-test.sh e2e                       # 沿用執行中的 VM
./vm-test.sh e2e crossrestore rebuild  # 只跑指定 phase
./vm-test.sh e2e gounit                # Go 單元測試：真 root 與 tester 各跑一次

HOMELAB_VM_OLD_TREE=/path/old-tree.tar.gz \
  ./vm-test.sh e2e-clean upgrade                       # 從 Python 版安裝升級
```

`vm-guest-e2e.sh` 在 guest 內安裝 Go 版：把 `dist/backupctl-linux-amd64` 單獨
複製到空目錄，以 `./backupctl install` 安裝（單檔安裝，並確認目錄內只有該
binary）。接著檢查 release 目錄、`/usr/local/sbin/backupctl`
symlink、lease、helper image 標籤、網頁介面服務 unit，以及 units 與 helper
Dockerfile 和 `systemd/`、`Dockerfile.volume-rsync` 完全相同。安裝與之後的每個
Go 指令都在 PATH 最前面放一組 `python3` tripwire：呼叫會被記錄，phase 結束時若有
紀錄即判定 `FAIL`。

整個執行期間 guest 的 `/usr/bin/python3.N` 會被一個記錄每次啟動與其 process
ancestry 的 wrapper 取代（Python sentinel）；每個 phase 結束時，若有本專案的
binary（含尚未改名的 `backupctl-linux-*`）或腳本直接或間接啟動 Python，即判定 `FAIL`。啟用時會先以一個 canary
確認 sentinel 確實能偵測到。測試 driver 自己的輔助程式 `vm-e2e-helper.py`（樹
比對）與 JSON 小工具使用 guest 系統的 `python3 -I`，不算在內。`upgrade` phase
在舊 Python 版的 `install.sh` 執行期間暫時移除 sentinel（dpkg 無法替換被 bind
mount 覆蓋的直譯器），在只剩 Go 版執行的時點重新啟用並再次以 canary 確認。

每個 phase 的斷言都是絕對性的：直接檢查已安裝的 `backupctl` 的輸出、檔案與外部
指令，不與其他實作比對。

接著建立 files、stop、hooks、live、Btrfs snapshot 等真實 Docker Compose 服務與
本機 restic repository，逐項驗證：唯讀指令、Web UI 冒煙測試（啟動 `homelab-backup-web.service`、登入、寫入 `config.yaml` 與服務排程並檢查 `.bak`／`If-Match`、讀取 unit journal 與儲存狀態、執行任務並以密碼再確認清理還原）、備份內容與 inventory、服務狀態、
交叉還原與重建、鎖、排程、maintenance、`run_as` 身分、SIGINT、每個 systemd unit
的 `systemctl start`、`backupctl config export`／`import`（timestamped archive、
還原、`--rotate` 換 KEY 與錯誤 KEY、被竄改的 archive 被拒）、launcher（重新安裝時
執行中的 `backupctl` 持有 lease，其 release 保留、helper image 被刪後自動重建），
以及 `backupctl uninstall`（有 lease holder 時拒絕、沒有時完整移除並保留設定與
資料，重新安裝後再以 `--purge` 移除本機設定、state 與 cache，但保留 `/srv` 與
repository）。

`upgrade` phase 不在預設清單：它先以 `HOMELAB_VM_OLD_TREE`（例如
`git archive 64a1cda^`，即 install.sh 改為安裝 Go binary 之前的最後一個 commit；之後的 commit 已不再安裝 Python 版）安裝舊的 Python 版並備份，在舊版 `backupctl` 執行中
以單檔方式安裝新版，確認舊程序正常結束、timers 與 state 沿用、Go 版
能讀取並還原舊版的 snapshot。

每項斷言印出 `PASS`／`FAIL`（另有不影響結果的 `NOTE`）。
結果累積在 guest 的 `/var/tmp/e2e/results.txt`，任何 `FAIL` 都會讓腳本以非零結束。
