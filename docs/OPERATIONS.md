# 运行手册

## 环境变量

| 变量 | 默认值 | 用途 |
| --- | --- | --- |
| `ADDR` | `:8080` | HTTP 监听地址 |
| `DATABASE_FILE` | `data/kachingo.db` | SQLite 主库 |
| `DATA_FILE` | `data/tasks.json` | 旧版 JSON 数据文件 |
| `ENABLE_LEGACY_TASK_API` | `false` | 设为 `true` 才注册旧匿名 `/api/tasks` 接口 |
| `COOKIE_SECURE` | `true` | HTTPS 会话启用 Secure Cookie |
| `PUBLIC_ORIGIN` | 空 | 客户端访问服务的 HTTPS origin，例如 `https://tasks.example.com` |
| `LOGIN_RATE_LIMIT` | `10` | 同一个 TCP 客户端 IP 每分钟允许的失败登录次数，范围 1–10000 |

## 对外运行

使用单实例和持久存储，将 HTTPS 反向代理的 HTTP 与 WebSocket 流量转发给服务。设置 `COOKIE_SECURE=true` 和公网 `PUBLIC_ORIGIN`。Compose 的默认值用于回环地址上的本地 HTTP，对外运行时需覆盖这些设置。保留旧匿名接口的默认关闭状态。

应用限流按 TCP 对端计数，反向代理后的用户可能共享这一计数。公网入口可按真实客户端 IP 限制注册、登录和连接请求。访问日志应省略 WebSocket 握手查询串。身份及成员审计使用 `security_audit` 和 `request_id`，记录操作结果和数字 ID，保留周期由日志收集环境决定。

`GET /healthz` 检查进程存活。`GET /readyz` 检查 SQLite 是否可访问，失败时返回 503。

## 备份和恢复

SQLite 在线备份可在服务运行时执行，备份路径须为空闲文件名。将备份放到独立于数据库卷的存储。

~~~sh
docker compose run --rm kachingo backup --file /data/backups/kachingo-$(date +%Y%m%d-%H%M%S).db
~~~

恢复前停止服务。把原主库以及存在的 `-wal`、`-shm` 和 `-journal` 旁文件移到同一个保留位置，然后指定一个没有主库或旁文件的目标路径。恢复会先校验备份完整性并拒绝覆盖。启动后确认 `/readyz` 并抽查项目、成员和任务。

~~~sh
docker compose stop kachingo
docker compose run --rm kachingo restore --file /data/backups/kachingo-YYYYMMDD-HHMMSS.db --database /data/kachingo.db
docker compose up -d
~~~

## 导入旧任务

先在目标项目中建立 owner 或 editor 账号，再运行以下命令。ID 使用实际项目和操作者的值。

~~~sh
go run . import-legacy --project-id 1 --actor-id 1 --file data/tasks.json --database data/kachingo.db
~~~

导入保留源 JSON，按完整文件内容在同一项目中去重。已完成任务映射为 `done`，其余映射为 `open`。优先级为 `normal`，操作会在同一事务内写入任务活动。旧 JSON 接口和 SQLite 各自存储。
