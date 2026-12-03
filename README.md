# IMchat

一个支持私聊和群聊的即时通信项目。Go 后端提供 HTTP、WebSocket 和可选的 gRPC 内部消息投递服务。Web 前端支持文字、图片、语音、引用回复、退房提示和投递时间线。

## 启动项目

1. 按后端说明准备 MySQL 和 Redis。在仓库根目录打开 PowerShell，进入 `backend/` 并启动 Go 服务。[后端配置、接口与集成测试](backend/README.md)
2. 在另一个 PowerShell 窗口，从仓库根目录进入 `frontend/` 并执行 `node server.mjs`。前端使用 Node.js 20 或更新版本。[前端启动与体验说明](frontend/README.md)
3. 在浏览器打开 [IMchat 本地页面](http://127.0.0.1:3000/)。
