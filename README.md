# Kachingo

[![CI](https://github.com/KachiNn/Kachingo/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/KachiNn/Kachingo/actions/workflows/ci.yml)

Kachingo 是一个用 Go 构建的轻量级项目任务协作服务。它提供用户注册、会话认证、项目成员角色和项目内任务管理，适合本地运行、阅读代码和作为后端工程实践项目。

## 项目背景

课程作业、竞赛和毕业设计常靠群聊与共享表格协调。讨论、分工和截止时间混在消息里，组员很难在开会或交付前确认谁在做什么、哪些任务已经完成。Kachingo 把任务、负责人、截止日期和任务讨论放在同一个项目中，让组员打开看板就能查看进度。

主要面向做课程设计、竞赛或毕业设计的大学生小组，也适合需要轻量任务看板的小团队。组长可以添加已注册的同学并分配角色，组员通过浏览器更新状态、调整分工和留言。

## 开发分工与质量控制

仓库记录的交付工作包括梳理小组协作流程，搭建 Go API 和 SQLite 持久化，接入网页看板与实时推送，以及补齐测试、文档和 CI。贡献按实际提交核对。[提交记录](https://github.com/KachiNn/Kachingo/commits/main/)

| 交付内容 | 可复核提交 |
| --- | --- |
| 内嵌网页工作台与项目看板 | `499373b`、`b4acda5` |
| 登录限流、SQLite 备份恢复和旧数据导入 | `8a230bf`、`ceb5dbb`、`5896a07` |
| 项目成员撤权、WebSocket 票据和站内通知 | `1a12c9f`、`5f732bc` |
| 容器冒烟检查 | `a635b86` |

V2.0 工程化改动、技术难点和验收结果见 [核心 Go 文件审查](V2-REVIEW.md)。

开发过程中使用 AI 辅助实现和补充测试。验收以代码差异和可重跑的结果为准。权限、任务版本冲突和数据恢复用 Go 测试验证，网页主流程用浏览器操作验证，竞态和容器启动交给 CI。浏览器曾发现发布评论后实时刷新会收起评论区，调整刷新逻辑后重新验证了评论可见且面板保持展开。[网页工作台提交](https://github.com/KachiNn/Kachingo/commit/499373b20b4c1030d71c047c8928777402a4ebaa)

## 技术取舍

| 选择 | 原因 |
| --- | --- |
| Go 标准库 HTTP | Go 1.22 的路由支持方法和路径参数，直接使用标准库便于阅读、测试和分发。 |
| SQLite 与纯 Go 驱动 | 项目和成员关系可用事务及外键约束，本地启动只需数据文件，常规构建无需 CGO。 |
| 原生网页与 go:embed | 页面随服务发布，组员打开浏览器即可使用，本地运行无需前端构建工具。 |
| WebSocket | 把任务更新通知送到在线成员的页面，减少协作时手动刷新。广播依赖单实例内存。 |
| Docker 与 GitHub Actions | 让提交自动经过测试、竞态检查和容器启动验证，便于复查。 |

## 可验证的成果

- 从浏览器完成注册登录、创建项目和任务、移动任务状态并发布评论。用下方快速开始即可复现。
- Go 测试覆盖项目成员权限、看板、连接中移除成员后的广播隔离，以及 SQLite 备份恢复。可以运行 `go test -count=1 ./...` 复查。
- V2.0 工程改动提交 `55ff621` 的 `verify` 和 `race` 均已通过，容器冒烟测试实际启动镜像并访问服务。[GitHub Actions 运行记录](https://github.com/KachiNn/Kachingo/actions/runs/47838842147)

## 功能

- 邮箱注册与登录；密码使用 bcrypt 哈希，网页使用 HttpOnly 会话 Cookie，API 客户端可使用 Bearer 凭证，数据库仅保存会话凭证摘要
- 项目创建与成员邀请，角色分为 owner、editor、viewer
- 项目任务增删改查，支持状态、关键词、分页和优先级
- SQLite 持久化，外键约束、索引和按版本执行的 SQL migration
- 项目资源按成员关系隔离；viewer 只读
- **WebSocket 实时协作**：任务创建、更新和删除及评论实时推送给项目在线成员；评论保持展开时同步刷新，服务端每 30 秒 ping，60 秒无响应断开。握手使用 30 秒、一次性连接 ticket，不再把长期 session token 放进 URL
- **站内通知**：收到任务指派或作为负责人收到评论时通知；UTC 截止前一天及首次逾期提醒各一次。可查看未读数、标记已读并跳转任务，不接邮件
- 旧版 `/api/tasks` JSON 文件接口默认关闭；设置 `ENABLE_LEGACY_TASK_API=true` 才启用，以兼容既有部署
- 内嵌网页看板支持任务拖拽、状态按钮、按项目统计、任务活动时间线、评论和成员管理。窄屏布局支持触屏操作。
- HTTP 服务超时、请求体大小限制、健康检查和优雅关闭

## 架构概览

Kachingo 保持 Go 单体服务和 SQLite 存储。HTTP handler 负责协议解析、身份与项目访问前置检查及响应映射；应用 Service 负责任务用例、字段规则和 PATCH 合并；Repository 执行 SQLite 查询及事务。任务状态、活动和通知在一个写事务内提交，实时广播在提交后发送。仓储的写事务再次确认成员角色，避免权限检查与数据库更新之间的撤权竞态。

```mermaid
flowchart LR
    UI[嵌入式网页] --> H[HTTP Handler / REST]
    WS[WebSocket ticket gateway] --> H
    H --> S[应用 Service]
    H --> P[项目与认证 Repository]
    S --> T[任务 Repository]
    S --> N[通知 Repository]
    P --> DB[(SQLite)]
    T --> DB
    N --> DB
    S -->|事务提交后| WS
```

任务列表、看板、详情、评论、活动和通知读取均按当前项目成员关系过滤。旧版 JSON API 与新版 SQLite 项目 API 分离，默认关闭。

## 快速开始

要求 Go 1.22 或更新版本。SQLite 驱动为纯 Go 实现，常规构建不需要 CGO 或 GCC。

```sh
ADDR=127.0.0.1:8080 COOKIE_SECURE=false go run .
```

PowerShell 中可先设置 `$env:ADDR = '127.0.0.1:8080'` 和 `$env:COOKIE_SECURE = 'false'`，再运行 `go run .`。打开 `http://localhost:8080`，注册后即可创建项目和任务。服务默认监听 `:8080`，SQLite 数据默认保存到 `data/kachingo.db`。首次启动会自动创建数据库并运行 `migrations/` 中尚未应用的迁移。

| 环境变量 | 默认值 | 用途 |
| --- | --- | --- |
| `ADDR` | `:8080` | HTTP 监听地址 |
| `DATABASE_FILE` | `data/kachingo.db` | 新版协作 API 的 SQLite 数据库 |
| `DATA_FILE` | `data/tasks.json` | 旧版 `/api/tasks` 接口的数据文件 |
| `ENABLE_LEGACY_TASK_API` | `false` | 设为 `true` 才注册旧版匿名 `/api/tasks` 接口；该兼容接口与新版项目 API 分离，应只在受信网络启用 |
| `COOKIE_SECURE` | `true` | Cookie 的 Secure 属性；仅本地 HTTP 开发设置为 `false` |
| `PUBLIC_ORIGIN` | 空 | 反向代理/TLS 终止部署时设为浏览器可见的 origin（如 `https://tasks.example.com`），用于校验 Cookie 请求及 WebSocket 握手的 Origin |
| `LOGIN_RATE_LIMIT` | `10` | 每个客户端 IP 每分钟允许的失败登录次数（1-10000） |

登录接口按 TCP 客户端 IP 统计失败次数，超过阈值返回 `429` 和 `Retry-After`；成功登录后清零。计数仅存于进程内，服务重启后清空；不读取 `X-Forwarded-For` 等代理头。该实现适用于单实例部署，多实例环境应在可信反向代理或共享存储层实现限流。

将旧版 JSON 任务导入新版 SQLite 项目任务时，先确保目标项目和 owner/editor 账号已存在，然后执行：

```sh
go run . import-legacy --project-id 1 --actor-id 1
```

默认读取 `DATA_FILE` 与 `DATABASE_FILE` 指定的文件，也可用 `--file`、`--database` 覆盖。导入需要明确指定项目和操作者；viewer 或非项目成员不能执行。`done` 映射为 `done`，未完成任务映射为 `open`，优先级设为 `normal`，描述为空，任务创建时间尽量保留。任务 ID 由 SQLite 分配，导入操作者会写入任务创建活动。整个文件在一个事务中导入，出错会回滚；源 JSON 不会被修改。相同源文件内容再次导入同一项目会被拒绝，避免重复创建任务；修改后的文件内容会被视为另一次导入。此工具不会改变旧版 `/api/tasks` 的读写行为。

## API

`GET /healthz` 检查进程存活；`GET /readyz` 通过有时限的数据库 Ping 检查服务是否可接收流量，数据库不可用时返回 503。新版业务接口统一使用 `/api/v1`。受保护的 HTTP 接口接受 `Authorization: Bearer <token>` 或网页会话 Cookie。Bearer 仍是登录默认响应。网页登录带上 `X-Kachingo-Auth: cookie` 和同源 `Origin`，响应设置有效期 24 小时的 HttpOnly 会话 Cookie 与供网页脚本读取的 CSRF Cookie，两者均使用 SameSite=Strict。Cookie 写请求必须同时提供同源 `Origin` 和与 CSRF Cookie 匹配的 `X-CSRF-Token`。升级后，旧网页会话首次打开页面时自动尝试轮换，沿用原有效期并撤销旧凭证。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/api/v1/auth/register` | 注册用户；字段 `email`、`name`、`password` |
| `POST` | `/api/v1/auth/login` | 登录，默认返回 24 小时 Bearer 会话，网页可选择 Cookie |
| `POST` | `/api/v1/auth/cookie-session` | 同源请求，将旧网页 Bearer 会话轮换为 Cookie |
| `POST` | `/api/v1/auth/logout` | 撤销当前会话，网页同时清除会话和 CSRF Cookie |
| `POST` | `/api/v1/auth/ws-ticket` | 使用当前会话换取有效期 30 秒的一次性 WebSocket ticket |
| `GET` | `/api/v1/notifications` | 分页查看通知与未读数（`limit`、`offset`） |
| `PATCH` | `/api/v1/notifications/{notificationID}` | 将本人仍可访问项目中的通知标为已读 |
| `POST` | `/api/v1/notifications/read-all` | 将本人所有可见通知标为已读 |
| `POST` | `/api/v1/auth/logout` | 撤销当前 session |
| `GET` | `/api/v1/me` | 获取当前用户 |
| `GET` / `POST` | `/api/v1/projects` | 列出已加入项目 / 创建项目 |
| `PATCH` | `/api/v1/projects/{projectID}` | owner 重命名项目 |
| `GET` | `/api/v1/projects/{projectID}/members` | 列出项目成员及角色 |
| `POST` | `/api/v1/projects/{projectID}/members` | owner 按邮箱添加 editor 或 viewer |
| `PATCH` | `/api/v1/projects/{projectID}/members/{userID}` | owner 修改成员角色；项目 owner 角色受保护 |
| `DELETE` | `/api/v1/projects/{projectID}/members/{userID}` | owner 移除成员；项目 owner 不可移除 |
| `GET` | `/api/v1/projects/{projectID}/board` | 按 open/in_progress/done 分列返回项目任务；`limit` 控制每列最多返回数量 |
| `GET` / `POST` | `/api/v1/projects/{projectID}/tasks` | 列出 / 创建项目任务 |
| `GET` | `/api/v1/projects/{projectID}/tasks/{taskID}` | 获取单个项目任务及当前 `version` |
| `PATCH` / `DELETE` | `/api/v1/projects/{projectID}/tasks/{taskID}` | 更新 / 删除项目任务 |
| `GET` | `/api/v1/projects/{projectID}/tasks/{taskID}/events` | 项目成员查看任务创建与状态流转历史 |
| `GET` / `POST` | `/api/v1/projects/{projectID}/tasks/{taskID}/comments` | 项目成员查看评论 / owner 和 editor 发布评论 |

注册请求示例：

```sh
curl -X POST http://localhost:8080/api/v1/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"email":"dev@example.com","name":"Dev","password":"change-this-password"}'
```

创建项目并添加任务需要先登录，在请求头中使用登录响应里的 `token`：

```sh
curl -X POST http://localhost:8080/api/v1/projects \
  -H 'Authorization: Bearer <token>' -H 'Content-Type: application/json' \
  -d '{"name":"Interview Prep"}'

curl -X POST http://localhost:8080/api/v1/projects/1/tasks \
  -H 'Authorization: Bearer <token>' -H 'Content-Type: application/json' \
  -d '{"title":"Review Go concurrency","priority":"high"}'
```

任务状态为 `open`、`in_progress` 或 `done`；优先级为 `low`、`normal` 或 `high`。可选负责人必须是项目成员，截止日期使用 `YYYY-MM-DD`。任务列表支持 `status`、`q`、`assignee_id`、`unassigned=true`、`overdue=true`、`limit`（1-100）和 `offset`。`q` 对标题和描述执行不区分大小写的子串搜索，`%`、`_` 等字符按字面匹配。任务响应包含 `version`；更新时必须提交刚读取到的版本，成功后版本递增，过期版本返回 409，缺少版本返回 428。PATCH 中 `assignee_id: null` 或 `due_date: null` 可清除对应字段；移除成员会自动清除其项目任务指派。任务创建和状态变化会原子记录操作者与状态前后值，活动历史按发生顺序读取。任务评论限制为 1-5000 个 Unicode 字符，按创建顺序返回；viewer 只读，删除任务时评论一并清理。没有项目成员关系时，项目返回 404；viewer 写入返回 403。

**WebSocket 实时推送**：客户端先用当前会话调用 `POST /api/v1/auth/ws-ticket`，再用返回的 30 秒一次性 ticket 建立 `GET /ws?ticket=<ticket>` 连接。长期 bearer token 不作为 WebSocket 查询参数接受；ticket 成功使用一次后即失效，logout 后未使用的 ticket 也会失效；每个 session 最多有 8 张未消费 ticket，服务单实例最多持有 4096 张有效 ticket。服务端每 30 秒发送 ping，客户端需响应 pong。任务创建、更新、删除和评论事件发给项目成员；`notification_created` 仅发送给该通知的接收者。消息使用 JSON：`{"type": "task_created"|"task_updated"|"task_deleted"|"comment_created"|"notification_created", "project_id": <id>, "data": <resource>}`。内嵌网页断线后按退避间隔申请新 ticket，连接恢复后重新加载项目、当前看板和通知。服务收到退出信号时关闭实时连接并等待 HTTP 请求和通知任务退出。

## 代码结构

- `main.go`：HTTP 服务启动关闭与显式启用的旧版兼容 API
- `server_v1.go`：新版路由、HTTP 参数解析、访问前置检查与响应映射
- `task_service.go`：任务创建、更新、评论用例及字段业务校验
- `auth_project_repository.go`、`project_task_repository.go`：项目/成员及任务 SQLite 查询与事务
- `migrations/`：版本化 SQLite schema 和查询索引
- `database.go`：SQLite 初始化、migration 执行和响应模型
- `auth.go`：密码校验及 session token 生成
- `http_middleware.go`：request ID 和 HTTP 访问日志
- `migrations/`：数据库结构变更脚本，按序号执行
- `*_test.go`：旧接口测试和新版 HTTP/SQLite 集成测试

## 校验

```sh
go test ./...
go vet ./...
go test -race ./...
go build -o kachingo .
```

`-race` 需要 CGO 和可用的 C 编译器；其他命令不需要 GCC。

## 本地容器运行

安装 Docker Compose 后，在仓库根目录运行：

```sh
docker compose up --build
```

此 Compose 配置把 HTTP 端口发布到本机回环地址，并为本地演示关闭 Cookie 的 Secure 属性。对外部署使用 HTTPS，设 `COOKIE_SECURE=true` 和浏览器可见的 `PUBLIC_ORIGIN`。容器以非 root 用户运行，Docker healthcheck 通过 `/readyz` 检查数据库连接，数据保存在命名卷 `kachingo-data`。停止服务使用 `docker compose down`；保留数据卷。

## 协作演示

[观看 20 秒 V2.0 演示视频](docs/kachingo-v2-demo.mp4)。视频使用测试数据，展示桌面看板和手机通知。

1. 打开两个独立的浏览器会话，分别注册组长与协作者。组长创建项目，并按邮箱添加协作者为 editor。
2. 组长创建任务并指派给协作者。协作者打开通知，从新任务指派通知跳转到看板。
3. 协作者把任务移到「进行中」，组长查看自动刷新的看板。组长在任务下留言，协作者收到评论通知。
4. 在桌面拖动任务卡片更新状态，查看项目统计和卡片里的「活动记录」。在手机上可用卡片按钮移动状态。
5. 刷新页面确认会话仍有效，然后退出登录，确认回到登录页。

## 备份与恢复

在线备份命令示例：

    docker compose run --rm kachingo backup --file /data/backups/kachingo-$(date +%Y%m%d-%H%M%S).db

备份使用 SQLite online backup API，可在服务运行时执行；输出文件必须不存在。恢复前停止服务。将主数据库及存在的 `-wal`、`-shm`、`-journal` 同名旁文件备份/重命名；不要删除未知文件。恢复程序检测到目标旁文件时会拒绝写入。指定一个没有主库或旁文件的数据库路径：

    docker compose stop kachingo
    docker compose run --rm --entrypoint sh kachingo -c 'stamp=$(date +%Y%m%d-%H%M%S); for suffix in "" -wal -shm -journal; do file="/data/kachingo.db$suffix"; if [ -e "$file" ]; then saved="$file.before-restore-$stamp"; if [ -e "$saved" ]; then echo "refusing to overwrite $saved" >&2; exit 1; fi; mv "$file" "$saved"; fi; done'
    docker compose run --rm kachingo restore --file /data/backups/kachingo-YYYYMMDD-HHMMSS.db --database /data/kachingo.db
    docker compose up -d

恢复会先检查备份完整性，拒绝覆盖已有主库或发现旧 SQLite 旁文件，并保留拒绝覆盖的文件不变。安全移动主库与 sidecar 后恢复，再启动服务、按需执行数据库迁移并抽查业务数据。将备份另存到独立存储，避免与数据卷故障同时丢失。

## 安全审计

服务日志用 `security_audit` 标识审计事件，并用 `request_id` 与 HTTP 请求日志关联。记录登录结果、CSRF 校验拒绝、会话轮换和退出，以及成员加入、角色变更和移除的结果与相关数字 ID。成员写操作成功后才记录成功事件。审计日志采用进程日志的存储和保留策略，部署时可通过容器日志收集。记录中省略邮箱、密码、会话凭证和 CSRF token。

## API 契约与 CI

OpenAPI 3.1 契约位于 `openapi.yaml`。GitHub Actions 在 Go 1.22 上执行测试、`go vet` 和构建，并构建 Docker 镜像、校验 Compose 配置。CI 还会检查网页脚本语法并启动镜像，验证 SQLite 就绪、HTTP 服务可达、Cookie 登录、缺失 CSRF token 时返回 403，以及退出后旧会话失效。

## 数据与边界

当前以单体 Go 服务和本地 SQLite 文件支撑单实例部署，适合校内小组和教学演示。SQLite 文件应纳入备份。多实例部署规划包括 PostgreSQL、跨实例事件分发和共享限流，需要分别验证数据访问和实时通知。旧版 JSON API 与新版 SQLite API 各自存储，迁移旧任务需要运行上文的导入命令。

| 范围 | 当前边界与改进方向 |
| --- | --- |
| 网页会话 | 会话 Cookie 使用 HttpOnly，默认启用 Secure。Cookie 写请求校验同源 Origin 与绑定会话的 CSRF token。 |
| 实时连接 | WebSocket 使用短时一次性 ticket 查询参数，避免长期 session token 泄露；ticket 仍应通过 HTTPS 领取，并避免代理、监控记录完整查询字符串。 |
| 限流与部署 | 登录限流计数随进程重启清空。多实例可使用共享存储或可信网关统一限流。公开部署还需配置 HTTPS 反向代理和监控告警。 |
| 网页与 API | 组长可在网页成员列表切换编辑和只读角色。组长和编辑成员可在创建任务时指定负责人，也可在任务卡片上改派或清空负责人。只读成员可以查看分工。项目成员可在看板勾选「仅看逾期」，按 UTC 日期筛选已过截止日且未完成的任务，结果按列分页。 |
| 通知与提醒 | 站内通知目前覆盖任务指派、负责人收到的新评论、截止前一天及首次逾期。worker 每分钟按 UTC 日期扫描，通知按接收人/任务/阶段/截止日唯一去重；不发送邮件。多副本部署前需把 worker 改为单领锁或共享任务调度。 |
| 产品规划 | 面向未注册成员的邮件邀请与邮件通知、附件、更多任务筛选、管理员管理、找回密码均在待实现范围。 |

## 开发记录

本仓库的阶段性变更记录见 [CHANGELOG.md](CHANGELOG.md)。
