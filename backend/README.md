# IMchat

Go 即时聊天后端。HTTP 使用 Gin，长连接使用 Gorilla WebSocket，MySQL 通过 GORM 保存业务数据，Redis 缓存在线状态。

## Windows 启动

1. 在仓库中找到 `backend/` 目录，该目录包含 `go.mod`。
2. 确认已安装 Go 1.23 或更新版本，并已启动 MySQL 8.0 和 Redis。默认端口分别为 3306 和 6379。已有服务可以直接使用。若电脑已安装 Docker Desktop，可用 `docker run -d --name imchat-redis -p 127.0.0.1:6379:6379 redis:7` 启动本地 Redis。
3. 通过 MySQL 客户端执行以下语句。若使用非 root 账号，请为该账号授予对 `chat_db` 的迁移及读写权限。

```sql
CREATE DATABASE IF NOT EXISTS chat_db CHARACTER SET utf8mb4;
```

4. 在 PowerShell 中运行以下命令。将 MySQL 密码替换为本机实际值。Redis 有密码时设置 `$env:IMCHAT_REDIS_PASSWORD`。其他连接设置见 `config/config.yaml`，例如可用 `IMCHAT_DATABASE_USER` 覆盖数据库账号。

```powershell
Set-Location backend
go version
$env:IMCHAT_DATABASE_PASSWORD = '替换成你的 MySQL 密码'
$secretBytes = New-Object byte[] 32
$rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
$rng.GetBytes($secretBytes)
$rng.Dispose()
$env:IMCHAT_JWT_SECRET = [Convert]::ToBase64String($secretBytes)
go mod tidy
go test ./...
go run ./cmd/server
```

首次启动由 GORM 创建用户、会话、消息、房间、成员和通知表及其索引。服务默认监听 `127.0.0.1:8080`。本次 PowerShell 会话生成的 JWT 密钥只在当前会话中有效，下次使用新密钥启动时需要重新登录。

## 验证私聊

保持服务运行，在另一个 PowerShell 窗口执行。每次运行都会创建两个独立的测试账号。

```powershell
$base = 'http://127.0.0.1:8080'
Invoke-RestMethod "$base/health"
function New-ChatAccount([string]$prefix) {
    $name = $prefix + [Guid]::NewGuid().ToString('N').Substring(0, 8)
    $password = 'local-test-password'
    $register = @{ username = $name; email = "$name@example.test"; password = $password } | ConvertTo-Json
    $null = Invoke-RestMethod "$base/api/register" -Method Post -ContentType 'application/json' -Body $register
    $login = @{ username = $name; password = $password } | ConvertTo-Json
    (Invoke-RestMethod "$base/api/login" -Method Post -ContentType 'application/json' -Body $login).data
}
$alice = New-ChatAccount 'alice'
$bob = New-ChatAccount 'bob'
$aliceHeaders = @{ Authorization = "Bearer $($alice.token)" }
$bobHeaders = @{ Authorization = "Bearer $($bob.token)" }

$body = @{ receiver_id = $bob.user.id; type = 'text'; content = 'Hello Bob' } | ConvertTo-Json
$msg = (Invoke-RestMethod "$base/api/messages" -Method Post -Headers $aliceHeaders -ContentType 'application/json' -Body $body).data
(Invoke-RestMethod "$base/api/messages?target_id=$($alice.user.id)" -Headers $bobHeaders).data
(Invoke-RestMethod "$base/api/notifications/unread" -Headers $bobHeaders).data

# 若要验证离线补发，可先按下文连接 Bob 的 WebSocket，再执行标记已读。
Invoke-RestMethod "$base/api/messages/$($msg.id)/read" -Method Patch -Headers $bobHeaders
(Invoke-RestMethod "$base/api/notifications/unread" -Headers $bobHeaders).data
```

## WebSocket 与聊天室

使用支持自定义请求头的 WebSocket 客户端连接 `ws://127.0.0.1:8080/ws`，设置 `Authorization: Bearer <token>`。连接需要有效会话。同源浏览器请求可通过 Origin 校验，客户端须支持在握手时设置鉴权请求头。本项目的 WebSocket 协议由携带请求头的客户端验证。

| 操作 | 客户端 JSON 帧 |
| --- | --- |
| 应用层心跳 | `{"type":"ping"}` |
| 私聊 | `{"type":"message","to":2,"content":"hello","client_msg_id":"a1"}` |
| 群聊 | `{"type":"message","room_id":1,"content":"hello","client_msg_id":"a2"}` |

将示例 ID 换成实际用户或房间 ID。服务器也发送 WebSocket 协议级 Ping，客户端需要响应 Pong。消息事件包含 `data.id`、`data.sender_id`、内容和时间。发件人自己的连接也会收到消息事件。收件人事件包含 `notification_id`。重连会重发未读通知，补发事件包含 `offline: true`。客户端可按 `notification_id` 去重，并通过通知接口分页查询未读补发窗口以外的历史记录。默认 WebSocket 入站帧限制为 512 字节，HTTP 消息正文最多 2000 字符。

| 方法与路径 | 参数或作用 |
| --- | --- |
| GET `/health` | 查询 MySQL 和 Redis 连通性 |
| POST `/api/register`、`/api/login` | 注册、登录并获取 JWT |
| POST `/api/messages` | 传入 `receiver_id` 或 `room_id`、`content`，可选 `type`、`client_msg_id` |
| GET `/api/messages` | 传入 `target_id` 或 `room_id`。使用 `before_id=0` 取最新一页，并用返回的 `next_before_id` 请求更早的消息。可指定 `page_size`，原 `page` 参数仍可用 |
| PATCH `/api/messages/:id/read` | 按消息 ID 标记当前用户的通知已读 |
| POST `/api/rooms` | 传入 `name`、可选 `description`，创建公开房间 |
| GET `/api/rooms`、`/api/rooms/:id` | 查询已加入房间、房间详情 |
| POST `/api/rooms/:id/join` | 加入公开房间 |
| DELETE `/api/rooms/:id/leave` | 退出房间，房主保留成员身份 |
| GET `/api/notifications`、`/api/notifications/unread` | 分页查询通知、查询未读数量 |
| PATCH `/api/notifications/:id/read` | 按通知 ID 标记当前用户已读 |
| GET `/api/presence/online`、`/api/presence/:id` | 查询当前连接用户和指定用户状态 |
| PUT `/api/presence` | 已连接用户可传入 `{"status":"away"}` 或 `{"status":"online"}` |

除健康检查、注册和登录外，其余入口需要 Bearer Token。群聊可用两个账号验证。用 Alice 创建房间，先用 Bob 验证未加入时发送和查询群聊返回 403，再加入并重试。房间消息按发送时的成员名单投递，已读按收件人记录。`image` 和 `file` 类型通过 HTTP 接收字符串内容，由调用方提供附件地址，项目范围包括消息传输与存储。

## 幂等与跨实例投递

客户端为每次发送生成一个 `client_msg_id`，重试时沿用该值和原始内容。键长 1–64 字符，允许小写英文字母、数字、下划线和连字符。键按发送者隔离。相同内容的重试返回原消息，同一个键用于不同内容、类型或目标时，HTTP 返回 409，WebSocket 返回错误帧。带键的 WebSocket 发送成功会收到 `message_ack`，其 `data.id` 是已入库的消息 ID。

消息、通知和待投递事件在同一个 MySQL 事务中写入。分发任务为已提交事件分配顺序号。每个网关按顺序读取事件，再推送给本实例上的连接。首次启动多实例部署时，先启动一个实例完成数据库迁移，再启动其他实例。各实例使用同一 MySQL、Redis 和 JWT 密钥。可给部分实例传入 `-dispatch=false`，只读取事件和服务客户端。至少有一个实例启用分发时，待投递事件会继续处理。历史投递记录目前保留在 MySQL 中。

实时推送和重连补发可能发送重复事件，客户端可用消息 ID 去重。连接和在线状态由各实例维护，同一个用户可以在一个实例建立多个连接，在线状态接口反映当前实例的连接。

## gRPC 投递

支持用独立 gRPC 进程分发 Outbox。网关订阅同一个 gRPC 服务，并向自己持有的 WebSocket 连接推送事件。每个订阅按序号读取已提交记录，连接中断后从上一次处理成功的序号续传。网关进程重启后，客户端通过已有的未读补发和历史接口恢复。

在配置好 MySQL、Redis 和密钥后，可以在三个终端分别运行：

```powershell
go run ./cmd/delivery -listen 127.0.0.1:9090
```

```powershell
$env:IMCHAT_SERVER_PORT = '18080'
go run ./cmd/server -dispatch=false -delivery-grpc=127.0.0.1:9090
```

```powershell
$env:IMCHAT_SERVER_PORT = '18081'
go run ./cmd/server -dispatch=false -delivery-grpc=127.0.0.1:9090
```

三个进程使用同一 MySQL 数据库和 JWT 密钥。网关使用同一个 Redis 数据库。gRPC 从 JWT 密钥派生内部凭证，监听地址和连接地址均限制为本机回环地址。

## 集成测试

先准备独立的 `imchat_delivery_it` MySQL 数据库和 Redis 逻辑库 13，也可使用 `imchat_replies_it` 和 Redis 逻辑库 12。给数据库账号读写和迁移权限，确保没有其他运行中的分发实例连接该测试库，且本机端口 18081、18082、18083、18084、18087 和 18088 可用。设置启动时使用的 `IMCHAT_DATABASE_*`、`IMCHAT_REDIS_*` 和 `IMCHAT_JWT_SECRET` 环境变量，指向该测试环境。然后在 PowerShell 执行：

```powershell
go build -o .runtime/imchat-delivery.exe ./cmd/server
$env:IMCHAT_TEST_SERVER = (Resolve-Path .runtime/imchat-delivery.exe).Path
go test -count=1 -v ./integration
```

可另设 `IMCHAT_TEST_PREVIOUS_SERVER`，指向支持旧消息表的上一版服务端，以覆盖旧表迁移。测试创建独立账号和聊天记录，结束时关闭测试进程，记录保留在测试库。

运行 gRPC 故障恢复测试时，确保端口 18096、18097 和 19090 可用，再设置投递服务的可执行文件。

```powershell
go build -o .runtime/imchat-delivery-grpc.exe ./cmd/delivery
$env:IMCHAT_TEST_DELIVERY_SERVER = (Resolve-Path .runtime/imchat-delivery-grpc.exe).Path
go test -count=1 -v ./integration -run '^TestGRPCDeliveryResume$'
```

## 图片、语音与待发队列

上传附件时使用 `PUT /api/attachments/{upload_key}?kind=image` 或 `PUT /api/attachments/{upload_key}?kind=voice&duration_ms=1000`。请求体是原始文件字节，语音需要发送匹配的 `Content-Type`。图片支持 JPEG、PNG，最大 8 MiB，会另外生成长边不超过 480 像素的缩略图。语音支持 WebM、Ogg、MP4、WAV，最大 5 MiB，录音界面最长 60 秒。

上传返回附件 ID。发送消息时调用 `POST /api/messages`，设置 `type` 为 `image` 或 `voice`，同时传 `attachment_id` 和 `client_msg_id`。同一上传者使用相同上传键和文件重试时，返回原附件 ID。附件只可绑定一条消息，绑定和消息写入在同一事务中完成。消息事件含附件元数据，字节通过需要登录的 `GET /api/attachments/{id}` 下载。缩略图使用 `GET /api/attachments/{id}/thumbnail`。原文件支持 Range 请求。

附件字节和缩略图保存在独立的 MySQL 表中，共用数据库的服务实例可以直接读取。服务器定期清理超过 48 小时且未绑定消息的附件。大规模部署时可把附件字节和缩略图迁移到对象存储。

Web 前端会先把发送任务和附件保存到当前浏览器的 IndexedDB，恢复连接后继续发送。刷新后需要重新登录同一账号。页面打开并登录时会自动处理队列，关闭页面期间任务保留在本地。

## 引用回复、语音锚点与投递回执

发送时可带 `reply_to_id` 引用同一会话的消息。引用语音时可带从零开始的 `reply_at_ms`，其值需要小于录音时长。消息返回原消息的摘要，需读取或打开原消息时调用 `GET /api/messages/{id}`，访问权限与会话历史一致。使用相同 `client_msg_id` 重试时，引用和时间锚点也需保持一致。

收件客户端通过 `POST /api/messages/receipts` 提交 `{"message_ids":[123]}`，每次最多 50 条。回执只更新调用者自己的收件通知，重复请求保留首次时间。标记通知已读时会一并补上此前缺失的送达时间。历史读取和重连补发也可能让客户端先确认收到，分发时间始终以 Outbox 实际处理时间为准。

发送者可以调用 `GET /api/messages/{id}/timeline`，查看保存、分发、首个送达和首个已读时间，以及送达与已读的收件人数。较早的历史消息有些阶段没有时间记录。
