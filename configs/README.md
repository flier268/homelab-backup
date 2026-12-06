# Encrypted disaster recovery configuration

在 repository 根目錄執行 `sudo backupctl config export` 時，Git 模式只會在此建立：

- `homelab-backup-configs.zip.age`

檔案內含 `restic-password` 與 `config.yaml`，以及存在時的 `rclone/rclone.conf` 與
`repository.env`，先封裝為 ZIP，再以 `age` 加密。明文設定不會寫入此目錄。
不含 `rclone.conf` 的 archive 無法由 1.2.x 以前的版本還原（preflight 會在安裝任何檔案前失敗，詳見[版本升級與遷移指南](../docs/migration.md#回滾至-121-或更早版本前的檢查)）。

指令會先確認 `/run` 是 tmpfs 才建立明文暫存檔。操作步驟見主 README 的[災難復原速查](../README.md#災難復原速查)與[災難復原必要設定](../docs/backup-and-restore.md#加密備份設定config-export--config-import)。

功能邊界：只支援貼入 `ssh-ed25519` 或 `ssh-rsa` 公鑰；age 私鑰於還原或換 KEY
時從標準輸入直接交給 `age`，本專案不管理 SSH agent、金鑰生命週期或遠端
祕密管理服務。換 KEY 時 archive 必須由執行 `sudo` 的非 root 使用者擁有，
路徑的讀取與原子替換皆以該使用者權限執行。加密檔仍建議只放在受控的
private repository。
