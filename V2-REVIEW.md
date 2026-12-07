# Kachingo V2.0 核心 Go 文件审查

本轮保留 Go 单体和 SQLite。后端改动集中于认证、事务一致性、权限与可验证的安全事件。产品改动复用已存在的任务状态、任务活动和站内通知。

| 文件 | 问题与处理 | 验证 |
| --- | --- | --- |
| [main.go](main.go) | 旧匿名任务接口需要显式启用。退出流程等待 HTTP、实时连接和通知 worker。 | 旧路由开关测试、WebSocket 退出测试。 |
| [database.go](database.go) | SQLite 启用外键、文件库使用 WAL，迁移在事务中记录版本。保持单连接配置，读写事务内部复用事务连接。 | 迁移幂等、外键与内存库隔离测试。 |
| [auth.go](auth.go) | 密码长度按 UTF-8 字节验证，随机会话凭证仅存摘要。保持现有 Bearer 客户端契约。 | 注册与会话集成测试。 |
| [http_auth.go](http_auth.go) | 网页凭证迁出脚本存储。Cookie 写操作要求同源 Origin、CSRF Cookie 与请求头匹配且绑定会话。 | Cookie 属性、CSRF 拒绝、旧会话轮换测试。 |
| [auth_project_repository.go](auth_project_repository.go) | 会话过期按实际时间比较。项目写入在事务中完成权限复核和响应数据查询。 | 亚秒过期、角色操作、会话轮换测试。 |
| [server_v1.go](server_v1.go) | 任务校验和 PATCH 合并交给 Service。认证与成员关键结果写入审计，成员写成功事件在提交后记录。 | HTTP 权限、登录、CSRF、审计测试。 |
| [task_service.go](task_service.go) | 集中字段校验、局部更新合并与版本前置要求。Repository 负责事务内最终检查。 | 非法命令、撤权竞争和同版本并发测试。 |
| [project_task_repository.go](project_task_repository.go) | 读取查询限定任务所属项目与成员关系。多次 SELECT 在同一读事务内读取任务计数与分页，避免并发流转使统计跨快照。看板排序增加表达式索引。 | 权限与版本测试、SQLite 查询计划。 |
| [notification_handlers.go](notification_handlers.go) | 通知对接持久化结果，写入成功后发布实时提醒。截止提醒沿用 UTC 日期，由随服务结束的 worker 扫描。 | 通知生成、目标接收者与过期提醒测试。 |
| [notification_repository.go](notification_repository.go) | 通知读取按当前成员关系过滤。计数、未读数和列表使用同一读快照，提醒写入保持去重。 | 未读、分页、通知隔离与提醒去重测试。 |
| [login_rate_limit.go](login_rate_limit.go) | 在途登录共享失败次数预算。格式错误、同源校验失败和内部错误释放预约，成功登录结算自身预约并重置已有失败次数。 | 限流并发、窗口过期和格式错误回归测试。 |
| [http_middleware.go](http_middleware.go) | 请求 ID 校验长度及允许字符。访问日志使用 URL path，避免记录查询字符串里的票据。 | 请求 ID 和 WebSocket 升级中间件测试。 |
| [security_audit.go](security_audit.go) | 通过请求 ID 关联审计和访问日志。审计记录操作结果和数字 ID，省略邮箱及凭证。保留策略沿用进程日志配置。 | 脱敏与成功、拒绝事件测试。 |
| [websocket.go](websocket.go) | 实时推送时复核会话与成员身份。关闭时结束连接并停止 hub，客户端按退避刷新项目、看板与通知。 | 退群隔离、关闭连接和浏览器重连。 |
| [ws_ticket.go](ws_ticket.go) | 握手票据以摘要存储，30 秒内只能消费一次，设置会话和实例上限。 | 过期、重放与容量测试。 |
| [legacy_import.go](legacy_import.go) | 导入在同一事务校验操作者并写入任务、活动与来源摘要。保留原始 JSON，重复导入返回明确错误。 | CLI、事务和重复导入回归测试。 |
| [sqlite_backup.go](sqlite_backup.go) | 通过 SQLite 备份 API 获取一致副本，校验后发布文件，遇到现有目标或旧 SQLite 旁文件时拒绝覆盖。 | 在线备份和恢复测试。 |
| [readiness.go](readiness.go) | 带超时的 DB Ping 区分进程仍运行和可接收业务流量。 | 就绪探针及本地 HTTP 冒烟。 |
| [web.go](web.go) | 网页资源内嵌部署，CSP 限制为同源，设置防嵌入和内容嗅探头。 | HTML 响应测试、真实 Edge 主流程。 |

## V2.0 发布核对

| 发现 | 处理 |
| --- | --- |
| Go 工具链命中 GO-2026-6859 | 容器和主 CI 使用 Go 1.27.4。保留 Go 1.22 的源码兼容性检查。 |
| Gorilla WebSocket 命中 GO-2026-6278 | 升级到漏洞库给出的上游修复提交，保留原有 WebSocket 路由。 |
| WebSocket 读取整条消息，握手日志记成 200 | 流式读取并丢弃业务消息，限制单条为 4 KiB。握手返回请求 ID，日志记为 101。 |
| 新版 API 的会话和私有数据响应缺少缓存限制 | 新版路由统一返回 Cache-Control: no-store。 |
| 并发撤权后，旧任务版本可能先返回负责人校验错误 | 写事务先判断版本，再校验负责人，过期版本返回 409。 |
| SQLite 的 URI 路径没有转义 | 主库、备份与恢复共用带转义的文件 URI。 |

## 运行边界

SQLite 单连接、进程内限流以及内存 WebSocket hub 适用于当前单实例部署。线上演示需要 HTTPS 和持久卷。已发布的基线提交 `27ef9b4` 通过了 GitHub Actions 竞态检测和容器冒烟测试。最终改动合并后，以对应提交的 CI 结果为准。[基线运行记录](https://github.com/KachiNn/Kachingo/actions/runs/47839388034)
