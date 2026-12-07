# 架构和数据关系

HTTP handler 负责请求解析和响应映射，任务 Service 处理字段规则与 PATCH 合并。SQLite Repository 在写事务内复核权限，持久化任务、活动和对应通知。实时消息在提交后推送。截止提醒由同一进程调度，数据库唯一键控制重复通知。

~~~mermaid
flowchart LR
    Web[网页和 API 客户端] --> HTTP[Go HTTP 路由]
    HTTP --> Task[任务 Service]
    Task --> Repo[SQLite Repository]
    HTTP --> Repo
    Repo --> DB[(SQLite)]
    HTTP -->|提交后| Hub[WebSocket hub]
    Hub --> Web
~~~

~~~mermaid
erDiagram
    users ||--o{ sessions : has
    users ||--o{ projects : owns
    users ||--o{ project_members : joins
    projects ||--o{ project_members : includes
    projects ||--o{ project_tasks : contains
    users o|--o{ project_tasks : assigned
    project_tasks ||--o{ task_events : records
    project_tasks ||--o{ task_comments : contains
    users ||--o{ notifications : receives
    projects ||--o{ notifications : scopes
    project_tasks o|--o{ notifications : references
~~~

身份查询使用会话摘要。项目读取检查成员关系，任务与通知查询额外限定当前成员。任务更新用版本号识别冲突。WebSocket 的票据和连接状态驻留进程内。生产形态按单实例设计，数据库和备份保存在持久存储。
