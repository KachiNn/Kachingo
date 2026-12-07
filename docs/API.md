# API 使用说明

[OpenAPI 3.1 契约](../openapi.yaml)列出全部路径、参数和响应。以下命令针对本机默认地址。

## 注册与登录

~~~sh
base=http://localhost:8080
curl -fsS "$base/api/v1/auth/register"   -H 'Content-Type: application/json'   -d '{"email":"dev@example.test","name":"Dev","password":"local-example-password"}'

curl -fsS "$base/api/v1/auth/login"   -H 'Content-Type: application/json'   -d '{"email":"dev@example.test","password":"local-example-password"}'
~~~

默认登录返回有效期 24 小时的 `token`。后续在 `Authorization: Bearer <token>` 中传入。`POST /api/v1/auth/logout` 撤销当前会话。新版 API 响应带 `Cache-Control: no-store`。

浏览器可以用 `X-Kachingo-Auth: cookie` 和同源 `Origin` 登录。响应设置 HttpOnly 会话 Cookie 和可读的 CSRF Cookie，二者使用 SameSite=Strict。Cookie 写请求还需发送同源 `Origin` 和与 CSRF Cookie 对应的 `X-CSRF-Token`。旧网页会话可通过 `POST /api/v1/auth/cookie-session` 一次性轮换，沿用原过期时间。

## 创建和更新任务

先设置 `TOKEN` 为自己的登录凭证，再创建项目。

~~~sh
curl -fsS "$base/api/v1/projects"   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"name":"课程项目"}'
~~~

把返回的项目 ID 设为 `PROJECT_ID`。

~~~sh
curl -fsS "$base/api/v1/projects/$PROJECT_ID/tasks"   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"title":"整理演示材料","priority":"high"}'
~~~

- 状态为 `open`、`in_progress`、`done`，优先级为 `low`、`normal`、`high`。负责人必须是当前项目成员，截止日期用 `YYYY-MM-DD`。
- 任务列表可按 `status`、`q`、`assignee_id`、`unassigned=true` 和 `overdue=true` 筛选。`limit` 范围为 1–100，`offset` 从 0 开始。`q` 在标题和描述中做字面子串匹配。
- PATCH 需要提交读取到的 `version`。缺少版本返回 428，过期版本返回 409。`assignee_id: null` 和 `due_date: null` 可清除对应字段。
- 非成员访问项目返回 404。只读成员尝试修改任务返回 403。评论为 1–5000 个 Unicode 字符，任务删除时清理评论和活动记录。

## 通知与实时连接

`GET /api/v1/notifications` 返回通知分页和未读数。`PATCH /api/v1/notifications/{notificationID}` 标记单条已读，`POST /api/v1/notifications/read-all` 标记全部可见通知已读。

先调用 `POST /api/v1/auth/ws-ticket`，再访问 `GET /ws?ticket=<ticket>`。票据有效期 30 秒，只能使用一次，并绑定原会话。每个会话可持有八张未用票据，实例上限为 4096 张。实时连接每 30 秒发送 ping，客户端需响应 pong。服务发送任务、评论与通知事件，通知事件只发给对应接收者。客户端应用消息无业务用途，单条输入上限为 4 KiB。
