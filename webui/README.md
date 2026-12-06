# Web UI

本目錄存放由 `assets.go`（`WebUI`）內嵌進 `backupctl` 執行檔的網頁介面靜態資產：

- `placeholder/`（已納入版控）：未建置前端時的佔位頁面，讓單純執行 Go 建置與測試時不需 Node.js。
- `dist/`（不納入版控，由 `web/` 執行 `pnpm run build` 產生）：正式 Web UI 產物，GitHub Release 建置時必須存在。

相關文件：

- 安裝、首次設定與遠端存取：見 [README.md](../README.md#全新安裝) 與 [docs/web-ui.md](../docs/web-ui.md)
- 前端本地開發、測試與建置流程：見 [DEVELOPMENT.md](../DEVELOPMENT.md#web-ui-development)
