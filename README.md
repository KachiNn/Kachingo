# Kachingo

[![CI](https://github.com/KachiNn/Kachingo/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/KachiNn/Kachingo/actions/workflows/ci.yml) [![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Kachingo 是一个用 Go 和 SQLite 写的项目任务看板。打开浏览器就能建项目、给组员分配任务和查看进度。它适合课程项目和需要自托管的小团队，单个进程即可运行。

- 项目有组长、编辑和只读三种角色。组长按邮箱添加已注册的成员。
- 看板支持拖拽、负责人、截止日期、评论和活动记录。
- 任务指派、收到评论和截止提醒进入站内通知。在线页面通过 WebSocket 接收更新。

[观看 20 秒演示](docs/kachingo-v2-demo.mp4)

## 快速开始

源码兼容 Go 1.22。构建用于部署的二进制时使用 Go 1.27.4 或更新的受支持版本。常规构建使用纯 Go SQLite 驱动。

~~~sh
ADDR=127.0.0.1:8080 COOKIE_SECURE=false go run .
~~~

PowerShell

~~~powershell
$env:ADDR = '127.0.0.1:8080'
$env:COOKIE_SECURE = 'false'
go run .
~~~

打开 <http://localhost:8080>，注册账号后即可建项目。默认数据库是 `data/kachingo.db`，首次启动会自动迁移。`COOKIE_SECURE=false` 用于本机 HTTP。

### Docker Compose

~~~sh
docker compose up --build
~~~

默认配置只向本机开放 8080，SQLite 数据保存在 `kachingo-data` 卷。对外运行前请配置 HTTPS 和 `PUBLIC_ORIGIN`。服务配置、探针、备份恢复和旧数据导入见 [运行手册](docs/OPERATIONS.md)。

## API

新版 HTTP API 从 `/api/v1` 开始。网页登录使用 HttpOnly Cookie，命令行客户端登录后可以使用 Bearer token。WebSocket 使用单独签发的一次性票据。

| 入口 | 用途 |
| --- | --- |
| `POST /api/v1/auth/register` | 注册账号 |
| `POST /api/v1/auth/login` | 登录并建立会话 |
| `GET /api/v1/projects` | 查看已加入的项目 |
| `GET /api/v1/projects/{projectID}/board` | 按状态查看看板 |
| `GET /healthz`、`GET /readyz` | 存活和就绪检查 |

[API 使用说明](docs/API.md) · [OpenAPI 3.1 契约](openapi.yaml)

## 代码结构

| 位置 | 职责 |
| --- | --- |
| `main.go`、`server_v1.go` | 启动、路由、HTTP 参数与响应 |
| `task_service.go` | 任务校验和 PATCH 合并 |
| `auth_project_repository.go`、`project_task_repository.go` | 会话、项目、成员和任务的 SQLite 查询与事务 |
| `notification_repository.go`、`websocket.go` | 通知存储、提醒与实时推送 |
| `migrations/`、`web/` | 数据库迁移与嵌入式网页 |

[架构和数据关系](docs/ARCHITECTURE.md) · [核心 Go 文件审查](V2-REVIEW.md)

## 测试

~~~sh
gofmt -l .
go test ./...
go vet ./...
go build ./...
node --check web/app.js
~~~

`go test -race ./...` 需要 CGO 和可用的 C 编译器。GitHub Actions 会执行竞态检测、容器构建和登录冒烟测试，并检查 Go 1.22 的兼容性。[CI 工作流](.github/workflows/ci.yml)

## 许可证

[MIT](LICENSE)。版本改动见 [CHANGELOG](CHANGELOG.md)。
