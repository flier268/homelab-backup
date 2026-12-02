# Testing

## Go 實作（安裝與執行的實作）

macOS 開發機不需安裝 Go；所有 Go 指令都經 `scripts/go-test.sh` 在固定版本的
`golang` container 內以非 root 執行：

```bash
scripts/go-test.sh          # gofmt 檢查、go vet ./...、go test ./...
scripts/go-test.sh build    # dist/backupctl-linux-{amd64,arm64}，靜態連結
scripts/go-test.sh deps     # go get -u ./... && go mod tidy，更新 go.mod／go.sum
parity/run.sh verify --binary dist/backupctl-linux-amd64
```

開發時可直接執行 `dist/backupctl-linux-amd64`（或在 Linux 上 `go run ./cmd/backupctl`）。
只有從 `/usr/local/lib/homelab-backup/releases/release.*/backupctl`（即
`/usr/local/sbin/backupctl` 指向的位置）執行時，binary 才會取得 release lease 並
使用 release 的 helper image 與 `GUIDE.html`；其他位置一律視為開發執行，不讀
`current`、不改環境變數。

`go test ./...` 也包含 `internal/shelltest`：shell 腳本、systemd units、helper
Dockerfile、CI workflow 與文件 app 的 repository 合約，以及在 bash 中 source
config 腳本後以 stub 工具執行的行為測試（測試會先 build 一個 `./cmd/backupctl`
放在腳本副本旁的 `dist/`，或使用 `HOMELAB_BACKUP_TEST_BINARY` 指定的 binary）。
需要 root 或 `runuser` 的案例在非 root 時明確 skip，於 VM 內以 root 執行。

Rootful Docker 與 Btrfs 真實整合測試為 opt-in（root、Linux 上的 Go）：

```bash
sudo HOMELAB_BACKUP_INTEGRATION=1 \
  HOMELAB_BACKUP_BTRFS_ROOT=/path/on/btrfs \
  HOMELAB_BACKUP_VOLUME_HELPER_IMAGE=homelab/volume-rsync:TAG \
  go test -count=1 -run TestIntegration ./internal/btrfs ./internal/security ./internal/storage
```

未設定時會安全跳過；Btrfs 測試只在明確指定的 Btrfs root 下建立並刪除測試
subvolume。`./vm-test.sh test` 與 `./vm-test.sh e2e gounit` 會以 root 執行它們。

Release archive 與 workflow 使用同一支 `scripts/build-release-archive.sh VERSION REV
GUIDE_HTML BIN_DIR OUT_DIR`（需 GNU tar 與 git）。

## Python 實作（移除前）

Shell 腳本測試（`tests/test_shell_scripts.py`）會透過 `config-ops-runtime.sh`
執行 Go binary 的 `config-ops`，因此跑 Python 單元測試前要先
`scripts/go-test.sh build` 產生 `dist/`。

已執行下列靜態與 smoke tests：

- 先建立測試用虛擬環境：`python3 -m venv .venv`
- 安裝鎖定依賴：`.venv/bin/python -m pip install --require-hashes -r requirements.txt`
- 更新依賴時先在虛擬環境安裝 `pip-tools`，再執行
  `pip-compile --upgrade --generate-hashes --strip-extras --output-file=requirements.txt requirements.in`。
  `requirements.in` 只記錄直接依賴意圖；`requirements.txt` 是指令產生、包含各發布架構 wheel hash 的鎖檔，不手動增刪 hash。
- 以下 Python 指令請以 `.venv/bin/python` 執行。
- `python3 -m py_compile backupctl homelab_backup/*.py`
- `bash -n install.sh`
- `bash -n uninstall.sh`
- `bash -n backup-configs.sh`
- `bash -n restore-configs.sh`
- `bash -n config-ops-runtime.sh`
- `shellcheck install.sh uninstall.sh backup-configs.sh restore-configs.sh config-ops-runtime.sh scripts/build-release-archive.sh`
- `python3 -m unittest discover -s tests -v`（在 Linux container 內，例如
  `python:3.12-slim` 加 `rsync git acl attr` 與鎖定依賴、非 root、umask 022）
- repository 的 `./backupctl --help`、`./backupctl --version`

Python 單元測試依 package 元件拆分為 `test_schedule.py`、`test_config.py`、
`test_storage.py`、`test_backup.py`、`test_restore.py` 與 `test_cli.py`；共用測試
fixture 集中在 `tests/helpers.py`。

自動化測試涵蓋 manifest schema 與路徑安全、Cron 解析、staging 清理、
staging symlink 防護、managed-leaf control parent、控制路徑與工作 root 隔離、hook／精確服務重啟、壞
manifest／排程的逐服務隔離、單次停服後同步的 slot 清理、同步時產生的 path inventory、
hook 動態產生 required path，以及 hook 前拒絕缺少的 required named volume、
retention 錯誤彙總、maintenance 後 repository check、snapshot host 範圍、現有部署／全新重建 restore preflight、
required／excluded sources、file／directory 型別漂移、volume 防清空、manifest
原子替換、非 TTY restore 確認政策、設定 archive 的 age 加密、
成員白名單、非 tmpfs fail-closed、跨 UID ciphertext 發布、設定 bundle rollback、
錯誤 KEY 的 rotation rollback，以及
repository／安裝後 launcher。跨 UID 案例需 root 與 `runuser`，條件不符時會明確 skip。
另涵蓋 argv before／finally／success／failure action 的 timeout／required／cleanup
政策、failure reason 環境變數、live writer 降級、Btrfs pinned-FD 建立、
version-1 snapshot state machine、crash recovery、完整身分比對、orphan journal
maintenance、finally 清理與 capture inventory 驗證。
也涵蓋每個 action 強制 `run_as`、supplementary group 清除、root executable
信任檢查，以及 root staging／Docker volume helper 不降權，確保備份與還原能保存
數字 UID/GID、mode、ACL、xattr 與 hardlink。

仍需在實際主機執行：

1. `sudo backupctl validate`
2. 建立測試 snapshot
3. 執行 `sudo backupctl restore <service>`，確認只下載到 private restore workspace，
   不會發布或修改 live manifest／Compose／payload
4. 在隔離環境準備所有 target 均不存在的狀態，執行 `restore --apply`，確認資料
   完成後才發布 Compose files 與 manifest
5. 執行互動式 `sudo backupctl restore`，確認預設全選與鍵盤操作
6. 在隔離環境測試 `--apply --start`
7. 以測試 SSH key 執行 `backup-configs.sh`、`restore-configs.sh` 與 `--rotate`

Rootful Docker 與 Btrfs 真實整合測試為 opt-in：

```bash
sudo HOMELAB_BACKUP_INTEGRATION=1 \
  HOMELAB_BACKUP_BTRFS_ROOT=/path/on/btrfs \
  python3 -m unittest tests.test_integration -v
```

未設定時會安全跳過；Docker 測試使用本機 helper image，Btrfs 測試只在明確指定
的 Btrfs root 下建立並刪除測試 subvolume。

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
檔案、Docker container/volume/image、Btrfs subvolume、套件或 Python venv 不會
影響下一次測試。已驗證且設為唯讀的 Ubuntu base image 與專用 SSH key 會保留，
它們不包含測試執行時產生的狀態。

若 `/dev/kvm` 可讀寫會自動使用 KVM，否則退回較慢的 TCG。VM 狀態保存在
git ignored 的 `.vm-test/`；`reset` 只移除 writable disks 與產生的 seed，保留
已驗證的 base image 和專用 SSH key。

### Python 與 Go 的端對端測試

先以 `scripts/go-test.sh build` 產生 `dist/backupctl-linux-amd64`，或以
`HOMELAB_VM_RELEASE_ARCHIVE` 指定 `scripts/build-release-archive.sh` 產生的
release archive，再執行：

```bash
./vm-test.sh e2e-clean                 # 全新 VM、全部 phase，最後關機
./vm-test.sh e2e                       # 沿用執行中的 VM
./vm-test.sh e2e crossrestore rebuild  # 只跑指定 phase
./vm-test.sh e2e gounit                # Go 單元測試：真 root 與 tester 各跑一次

HOMELAB_VM_RELEASE_ARCHIVE=/path/homelab-backup-X.Y.Z.tar.gz ./vm-test.sh e2e-clean
HOMELAB_VM_E2E_MODE=go ./vm-test.sh e2e-clean          # 只測 Go，不比對 Python
HOMELAB_VM_OLD_TREE=/path/old-tree.tar.gz \
  HOMELAB_VM_RELEASE_ARCHIVE=/path/homelab-backup-X.Y.Z.tar.gz \
  ./vm-test.sh e2e-clean upgrade                       # 從 Python 版安裝升級
```

`vm-guest-e2e.sh` 在 guest 內以 `install.sh` 安裝 Go 版：有 release archive 時
從解開的 archive 安裝（使用其中的預建 binary），否則從複製進去的 checkout 與
`dist/` 安裝，並檢查 release 目錄、`/usr/local/sbin/backupctl` symlink、lease 與
helper image 標籤。安裝與之後的每個 Go 指令、config 腳本都在 PATH 最前面放一組
`python3` tripwire：呼叫會被記錄，phase 結束時若有紀錄即判定 `FAIL`。

有兩種模式：

- `compare`（預設）：另以 checkout 的 Python 程式建立 venv 與
  `/usr/local/sbin/backupctl-py`，逐項比對兩個實作；
- `go`：只執行 Go，比對的兩邊都是已安裝的 `backupctl`。

接著建立 files、stop、hooks、live、Btrfs snapshot 等真實 Docker Compose 服務與
本機 restic repository，逐項驗證：唯讀指令、備份內容與 inventory、服務狀態、
交叉還原與重建、鎖、排程、maintenance、`run_as` 身分、SIGINT、每個 systemd unit
的 `systemctl start`、config 腳本（`backup-configs.sh`／`restore-configs.sh`，含被
竄改的 archive 被拒）、launcher（重新安裝時執行中的 `backupctl` 持有 lease，其
release 保留、helper image 被刪後自動重建），以及 `uninstall.sh`（有 lease
holder 時拒絕、沒有時完整移除，最後重新安裝）。

`upgrade` phase 不在預設清單：它先以 `HOMELAB_VM_OLD_TREE`（例如
`git archive origin/master`）安裝舊的 Python 版並備份，在舊版 `backupctl` 執行中
以新 archive 執行 `install.sh`，確認舊程序正常結束、timers 與 state 沿用、Go 版
能讀取並還原舊版的 snapshot。

每項斷言印出 `PASS`／`FAIL`；兩個實作共同、已記錄的 Python 行為印為 `KNOWN`。
結果累積在 guest 的 `/var/tmp/e2e/results.txt`，任何 `FAIL` 都會讓腳本以非零結束。
