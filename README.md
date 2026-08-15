# 诊所随访任务接口系统 (Clinic Follow-up API)

一个面向医生、护士及内部排班程序的纯后端 API 服务。使用 Go 实现，PostgreSQL
长期存储，固定监听 **8102** 端口。建立患者、随访计划、随访任务、执行记录、标签、
结构化指标规则、风险预警与预警审计日志模型，提供创建 / 详情 / 更新 / 归档 / 分页
查询，任务列表支持按负责人、计划日期、状态、标签组合筛选，并提供完成率、逾期数、
负责人工作量统计与患者风险分级预警闭环。

## 功能特性

- **患者**：创建、详情、更新、归档（保留历史，不物理删除）、分页搜索（姓名/电话）；
  患者详情附带当前风险摘要（未处理预警数量、各等级数量、最高未处理等级）。
- **随访计划**：创建时校验患者有效、开始日期合法、频次（间隔天数）在 1–365、结束日期
  不早于开始日期；手机号格式校验、备注限长（500 字符）；按频次在事务内生成待办任务。
- **随访任务**：列表按负责人 / 计划日期范围 / 状态 / 标签组合筛选并分页；完成任务时记录
  结果、联系方式、下一步建议，**已完成任务禁止重复提交**；提供批量标记逾期接口；
  列表支持 `has_open_alert` 筛选存在未处理预警的任务。
- **执行记录**：每次完成任务即生成一条记录（结果、联系方式、下一步建议、操作者、时间）。
- **结构化指标规则**：维护血压 / 血糖等指标的阈值规则（low/medium/high 三档阈值、单位、
  启停），支持创建、更新（含启停）、详情、分页列表。
- **风险预警闭环**：完成任务时提交结构化指标，按启用的规则自动生成 low/medium/high
  预警；预警状态严格 `pending -> acknowledged -> resolved`；每个状态动作写审计操作日志。
  预警支持分页筛选（患者 / 任务 / 等级 / 状态 / 日期）、详情、处理记录、风险统计。
- **标签**：患者与任务均可打标签，任务列表可按标签组合筛选。
- **统计**：任务统计返回日期范围内完成率、逾期数、各负责人工作量；
  风险统计返回预警总数、各状态数量、未处理数量、按等级分布。
- **并发**：更新接口基于 `version` 字段做乐观并发冲突检查；计划+任务生成、任务完成
  （含指标持久化、预警生成与审计日志）均使用数据库事务。
- **审计**：所有业务表记录 `created_at` / `updated_at` / `created_by` / `updated_by`
  （操作者来自请求头 `X-Operator`，默认 `system`）；预警每次状态流转写一条
  `alert_logs` 审计记录。
- **基础设施**：统一错误响应、健康检查 (`/healthz` `/readyz`)、内嵌迁移脚本（启动自动
  应用）、请求日志与 panic 恢复中间件。

## 技术栈

- Go 1.26，仅依赖标准库 + `github.com/jackc/pgx/v5`（PostgreSQL 驱动）。
- 路由使用 Go 1.22+ 标准库 `net/http` 的方法模式，无第三方 Web 框架。
- 分层架构：`domain`（模型与 Store 接口）→ `store/pg`（PostgreSQL 实现） /
  `store/mock`（内存实现，供测试）→ `service`（业务校验、任务生成、预警评估）→ `httpapi`（HTTP 层）。

## 目录结构

```
.
├── main.go                      # 入口：配置、迁移、HTTP 服务、优雅关闭
├── go.mod / go.sum
├── Dockerfile                   # 多阶段构建（distroless，支持 amd64/arm64）
├── .dockerignore
├── migrations/
│   ├── 001_init.sql             # 初始迁移（内嵌进二进制）
│   └── 002_risk_alerts.sql       # 风险分级与预警闭环迁移
└── internal/
    ├── config/                  # 环境变量配置
    ├── domain/                  # 模型、常量、过滤器、Store 接口
    ├── errs/                    # 应用错误类型与统一错误码
    ├── httpapi/                 # HTTP 处理器、路由、中间件
    ├── service/                 # 业务逻辑（校验、按频次生成任务、预警评估）
    └── store/
        ├── pg/                  # PostgreSQL Store 实现 + 集成测试
        └── mock/                # 内存 Store（测试用）
```

## 配置（环境变量）

| 变量            | 默认值       | 说明                                            |
|-----------------|-------------|------------------------------------------------|
| `HTTP_ADDR`     | `:8102`     | 监听地址                                         |
| `DB_HOST`       | `localhost` | 数据库主机                                       |
| `DB_PORT`       | `5432`      | 数据库端口                                       |
| `DB_USER`       | `postgres`  | 数据库用户                                       |
| `DB_PASSWORD`   | `postgres`  | 数据库密码                                       |
| `DB_NAME`       | `clinic`    | 数据库名                                         |
| `DB_SSLMODE`    | `disable`   | SSL 模式                                         |
| `DATABASE_URL`  | （组合）     | 若设置则覆盖以上分项参数（完整连接字符串）            |
| `AUTO_MIGRATE`  | `true`      | 启动时是否自动应用迁移脚本                           |

`DATABASE_URL` 形如 `postgres://user:pass@host:5432/db?sslmode=disable`。

## 本地运行

```bash
# 1. 启动 PostgreSQL（示例用 Docker）
docker run -d --name clinic-pg -e POSTGRES_USER=postgres \
  -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=clinic -p 5432:5432 postgres:16-alpine

# 2. 运行（迁移会自动执行）
export DB_HOST=localhost DB_PORT=5432 DB_USER=postgres DB_PASSWORD=postgres DB_NAME=clinic
go run .

# 或直接用连接串
DATABASE_URL=postgres://postgres:postgres@localhost:5432/clinic?sslmode=disable go run .
```

服务启动后监听 `http://localhost:8102`。

## 测试

```bash
# 单元测试（内存 mock，无需数据库）
go test ./...

# PostgreSQL 集成测试（需可连接的真实数据库）
export TEST_DATABASE_URL=postgres://postgres:postgres@localhost:5432/clinic?sslmode=disable
go test -tags=integration ./internal/store/pg/...
```

## Docker 构建（跨平台）

```bash
# 当前平台构建并运行
docker build -t clinic-followup-api .

# 多平台构建（amd64 + arm64，含 Apple M 系列 arm64）
docker buildx create --use --name multiarch 2>/dev/null || true
docker buildx build --platform linux/amd64,linux/arm64 \
  -t clinic-followup-api:latest --push .
# （如需本地加载单平台镜像，去掉 --push 并指定单一 --platform，例如 linux/arm64）

# 运行容器（数据库连接参数通过环境变量传入）
docker run --rm -p 8102:8102 \
  -e DB_HOST=host.docker.internal \
  -e DB_PORT=5432 -e DB_USER=postgres -e DB_PASSWORD=postgres \
  -e DB_NAME=clinic -e DB_SSLMODE=disable \
  clinic-followup-api

# 在 Apple M 系列 (arm64) 机器上直接运行 arm64 镜像
docker buildx build --platform linux/arm64 --load -t clinic-followup-api:arm64 .
docker run --rm -p 8102:8102 -e DATABASE_URL=... clinic-followup-api:arm64
```

镜像基于 `distroless/static`，`CGO_ENABLED=0` 静态编译，`EXPOSE 8102`，构建时通过
`TARGETOS`/`TARGETARCH` 由 buildx 自动注入目标架构，生成对应平台的静态二进制。

## API 调用示例

> 所有写操作建议带 `X-Operator` 请求头标识操作者（医生/护士工号），缺省为 `system`。
> 日期格式：`YYYY-MM-DD`。分页参数：`page`（默认 1）、`per_page`（默认 20，最大 100）。

### 健康检查

```bash
curl -s localhost:8102/healthz        # {"status":"ok"}
curl -s localhost:8102/readyz         # 检查数据库连通性
```

### 患者

```bash
# 创建患者
curl -s -X POST localhost:8102/api/patients \
  -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{"name":"张三","phone":"13800138000","gender":"male","tags":["高血压"]}'
# -> 201 {"id":1,"name":"张三","phone":"13800138000",...,"version":0}

# 详情
curl -s localhost:8102/api/patients/1

# 更新（带 version 做并发冲突检查）
curl -s -X PATCH localhost:8102/api/patients/1 \
  -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{"name":"张三丰","phone":"13900139000","version":0}'

# 归档（保留历史，不可物理删除）
curl -s -X POST 'localhost:8102/api/patients/1/archive?version=1' -H 'X-Operator: admin'

# 分页查询（可按 q/status/tag 过滤）
curl -s 'localhost:8102/api/patients?page=1&per_page=10&q=张&status=active&tag=高血压'
```

### 随访计划（创建时按频次生成待办任务）

```bash
# 创建计划：间隔 7 天，6/16 起 7/07 止 -> 生成 4 个待办任务
curl -s -X POST localhost:8102/api/plans \
  -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{
    "patient_id":1,
    "name":"每周血压随访",
    "interval_days":7,
    "start_date":"2026-06-16",
    "end_date":"2026-07-07",
    "owner_id":"nurse01",
    "tags":["cardio","hypertension"]
  }'
# -> 201，计划与任务在同一事务中写入

# 校验失败示例（结束日期早于开始日期）
curl -s -X POST localhost:8102/api/plans -H 'Content-Type: application/json' \
  -d '{"patient_id":1,"name":"x","interval_days":7,"start_date":"2026-07-10","end_date":"2026-07-01","owner_id":"nurse01"}'
# -> 422 {"error":{"code":"validation","message":"end_date must not be earlier than start_date"}}

curl -s localhost:8102/api/plans/1
curl -s -X PATCH localhost:8102/api/plans/1 -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{"name":"每周血压随访(改)","interval_days":7,"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"nurse01","version":0}'
curl -s -X POST 'localhost:8102/api/plans/1/archive?version=1' -H 'X-Operator: admin'
```

### 随访任务

```bash
# 列表：按负责人 + 计划日期范围 + 状态 + 标签组合筛选
curl -s 'localhost:8102/api/tasks?owner_id=nurse01&status=pending&planned_from=2026-06-01&planned_to=2026-06-30&tags=cardio'

# 任务详情
curl -s localhost:8102/api/tasks/2

# 完成任务（记录结果/联系方式/下一步建议，带 version；可附带结构化指标 metrics）
curl -s -X POST localhost:8102/api/tasks/2/complete \
  -H 'Content-Type: application/json' -H 'X-Operator: nurse01' \
  -d '{"result":"血压偏高","contact_method":"phone","next_suggestion":"复测","version":0,
       "metrics":[{"metric":"sbp","value":190},{"metric":"dbp","value":100}]}'
# -> 201 执行记录；命中的启用规则会自动生成 low/medium/high 预警

# 已完成再次提交 -> 409 冲突
curl -s -X POST localhost:8102/api/tasks/2/complete \
  -H 'Content-Type: application/json' -d '{"result":"再测","contact_method":"phone","version":0}'
# -> 409 {"error":{"code":"conflict","message":"task already completed; duplicate submission rejected"}}

# 查看任务执行记录
curl -s localhost:8102/api/tasks/2/records

# 任务列表：筛选存在未处理预警的任务
curl -s 'localhost:8102/api/tasks?has_open_alert=true'

# 批量标记逾期（无需短信平台；将计划日期早于今天的待办任务标记为 overdue）
curl -s -X POST localhost:8102/api/tasks/batch-overdue
# -> {"marked_overdue":3}
```

### 结构化指标规则

```bash
# 创建规则：收缩压阈值 140/160/180 -> low/medium/high
curl -s -X POST localhost:8102/api/metric-rules \
  -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{"metric":"sbp","name":"收缩压","unit":"mmHg",
       "low_threshold":140,"medium_threshold":160,"high_threshold":180,"enabled":true}'
# -> 201 {"id":1,"metric":"sbp",...,"enabled":true,"version":0}

# 详情
curl -s localhost:8102/api/metric-rules/1

# 更新 / 启停（带 version）
curl -s -X PATCH localhost:8102/api/metric-rules/1 \
  -H 'Content-Type: application/json' -H 'X-Operator: dr001' \
  -d '{"metric":"sbp","name":"收缩压","unit":"mmHg",
       "low_threshold":140,"medium_threshold":160,"high_threshold":180,"enabled":false,"version":0}'

# 分页列表（可按 metric / enabled 过滤）
curl -s 'localhost:8102/api/metric-rules?metric=sbp&enabled=true&page=1&per_page=20'
```

### 风险预警闭环

```bash
# 预警分页筛选（患者/任务/等级/状态/日期）
curl -s 'localhost:8102/api/alerts?patient_id=1&level=high&status=pending&from=2026-06-01&to=2026-06-30'

# 预警详情
curl -s localhost:8102/api/alerts/1

# 预警处理记录（审计日志）
curl -s localhost:8102/api/alerts/1/logs

# 确认（pending -> acknowledged）
curl -s -X POST localhost:8102/api/alerts/1/acknowledge \
  -H 'Content-Type: application/json' -H 'X-Operator: nurse01' \
  -d '{"version":0,"note":"已电话告知"}'

# 解决（acknowledged -> resolved）
curl -s -X POST localhost:8102/api/alerts/1/resolve \
  -H 'Content-Type: application/json' -H 'X-Operator: doctor01' \
  -d '{"version":1,"note":"已调整用药"}'

# 风险统计（患者/日期范围）
curl -s 'localhost:8102/api/risk-stats?patient_id=1&from=2026-06-01&to=2026-06-30'
# -> {"patient_id":1,"total":3,"pending":1,"acknowledged":1,"resolved":1,
#     "unprocessed":2,"by_level":[{"level":"high","count":1},...]}
# unprocessed = pending + acknowledged（不含已解决）
```

### 标签

```bash
curl -s localhost:8102/api/tags
```

### 统计

```bash
# 返回日期范围内完成率、逾期数、负责人工作量
curl -s 'localhost:8102/api/stats?from=2026-06-01&to=2026-06-30'
# -> {"from":"2026-06-01T00:00:00Z","to":"2026-06-30T00:00:00Z",
#     "total":10,"completed":6,"overdue":2,"pending":2,"completion_rate":0.6,
#     "owner_workload":[{"owner_id":"nurse01","total":10,"completed":6,"overdue":2,"pending":2,"completion_rate":0.6}]}
```

## 统一错误响应

所有错误返回统一 JSON：

```json
{ "error": { "code": "validation", "message": "phone must be 6-15 digits, optional leading +" } }
```

| code              | HTTP | 含义                                              |
|-------------------|------|--------------------------------------------------|
| `invalid_request` | 400  | 请求格式 / 参数缺失错误                              |
| `validation`      | 422  | 业务校验失败（含规则阈值校验、指标格式校验）            |
| `not_found`       | 404  | 资源不存在                                          |
| `conflict`        | 409  | 并发冲突 / 已完成重复提交 / 唯一冲突 / 预警版本或状态冲突 |
| `internal_error`  | 500  | 服务器内部错误                                       |

## 业务规则摘要

- 手机号格式：6–15 位数字，可带前导 `+`。
- 备注上限 500 字符；任务结果上限 1000 字符。
- 计划频次 `interval_days` 范围 1–365；单计划最多生成 1000 个任务。
- 开始日期不得早于今天；结束日期不得早于开始日期。
- 患者归档后不可新建计划；归档保留全部历史，业务数据不物理删除。
- 计划与任务生成、任务完成均使用事务；更新基于 `version` 乐观锁。
- 指标规则：`metric` 唯一（小写字母/数字/下划线，≤64 字符）；至少设置一个阈值；
  `low <= medium <= high`；启用规则才会触发预警。
- 完成任务时可提交 `metrics`（最多 50 个，每个 metric 唯一），值超出启用规则阈值即生成
  `pending` 预警，并写入 `created` 审计日志；指标值无论是否触发预警均持久化到 `task_metrics`。
- 预警生命周期严格 `pending -> acknowledged -> resolved`，每次流转写一条 `alert_logs`；
  预警与任务完成在同一事务中写入。
