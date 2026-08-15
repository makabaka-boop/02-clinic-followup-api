# 诊所随访任务接口系统 (Clinic Follow-up API)

一个面向医生、护士及内部排班程序的纯后端 API 服务。使用 Go 实现，PostgreSQL
长期存储，固定监听 **8102** 端口。建立患者、随访计划、随访任务、执行记录、标签
模型，提供创建 / 详情 / 更新 / 归档 / 分页查询，任务列表支持按负责人、计划日期、
状态、标签组合筛选，并提供完成率、逾期数、负责人工作量统计。

## 功能特性

- **患者**：创建、详情、更新、归档（保留历史，不物理删除）、分页搜索（姓名/电话）。
- **随访计划**：创建时校验患者有效、开始日期合法、频次（间隔天数）在 1–365、结束日期
  不早于开始日期；手机号格式校验、备注限长（500 字符）；按频次在事务内生成待办任务。
- **随访任务**：列表按负责人 / 计划日期范围 / 状态 / 标签组合筛选并分页；完成任务时记录
  结果、联系方式、下一步建议，**已完成任务禁止重复提交**；提供批量标记逾期接口。
- **执行记录**：每次完成任务即生成一条记录（结果、联系方式、下一步建议、操作者、时间）。
- **标签**：患者与任务均可打标签，任务列表可按标签组合筛选。
- **统计**：返回日期范围内完成率、逾期数、各负责人工作量（总数 / 完成 / 逾期 / 完成率）。
- **并发**：更新接口基于 `version` 字段做乐观并发冲突检查；计划+任务生成、任务完成均
  使用数据库事务。
- **计划变更与重排**：计划负责人、日期、间隔或标签变化可先预览新增 / 调整 / 取消任务，
  再由确认接口在同一事务中更新计划、重排未来任务并写入变更历史。已完成任务和执行记录
  永久保留，移出新范围的未完成任务标记为 `cancelled`；取消任务支持列表筛选且不计入负责人工作量。
- **审计**：所有业务表记录 `created_at` / `updated_at` / `created_by` / `updated_by`
  （操作者来自请求头 `X-Operator`，默认 `system`）。
- **基础设施**：统一错误响应、健康检查 (`/healthz` `/readyz`)、内嵌迁移脚本（启动自动
  应用）、请求日志与 panic 恢复中间件。

## 技术栈

- Go 1.26，仅依赖标准库 + `github.com/jackc/pgx/v5`（PostgreSQL 驱动）。
- 路由使用 Go 1.22+ 标准库 `net/http` 的方法模式，无第三方 Web 框架。
- 分层架构：`domain`（模型与 Store 接口）→ `store/pg`（PostgreSQL 实现） /
  `store/mock`（内存实现，供测试）→ `service`（业务校验与任务生成）→ `httpapi`（HTTP 层）。

## 目录结构

```
.
├── main.go                      # 入口：配置、迁移、HTTP 服务、优雅关闭
├── go.mod / go.sum
├── Dockerfile                   # 多阶段构建（distroless，支持 amd64/arm64）
├── .dockerignore
├── migrations/001_init.sql      # 数据库迁移脚本（内嵌进二进制）
└── internal/
    ├── config/                  # 环境变量配置
    ├── domain/                  # 模型、常量、过滤器、Store 接口
    ├── errs/                    # 应用错误类型与统一错误码
    ├── httpapi/                 # HTTP 处理器、路由、中间件
    ├── service/                 # 业务逻辑（校验、按频次生成任务）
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

### 计划变更与未来任务重排

变更请求沿用计划字段并携带当前 `version`。预览不会写入数据；确认必须提供变更原因，
并建议带上 `X-Operator` 操作者标识：

```bash
# 预览
curl -s -X POST localhost:8102/api/plans/1/change-preview \
  -H 'Content-Type: application/json' -H 'X-Operator: dr002' \
  -d '{"owner_id":"nurse02","interval_days":5,"start_date":"2026-06-16","end_date":"2026-07-10","tags":["cardio"],"version":0}'

# 确认（计划、未来任务和审计历史同一事务提交）
curl -s -X POST localhost:8102/api/plans/1/change-confirm \
  -H 'Content-Type: application/json' -H 'X-Operator: dr002' \
  -d '{"owner_id":"nurse02","interval_days":5,"start_date":"2026-06-16","end_date":"2026-07-10","tags":["cardio"],"version":0,"reason":"调整随访频次"}'

# 查看变更历史；查看取消任务
curl -s localhost:8102/api/plans/1/change-history
curl -s 'localhost:8102/api/tasks?status=cancelled&plan_id=1'
```

预览结果中的 `to_add`、`to_adjust`、`to_cancel` 和 `stats` 分别表示待新增、待调整、
待取消任务及重排统计（`added` / `adjusted` / `cancelled` / `unchanged`）。

### 随访任务

```bash
# 列表：按负责人 + 计划日期范围 + 状态 + 标签组合筛选
curl -s 'localhost:8102/api/tasks?owner_id=nurse01&status=pending&planned_from=2026-06-01&planned_to=2026-06-30&tags=cardio'

# 任务详情
curl -s localhost:8102/api/tasks/2

# 完成任务（记录结果/联系方式/下一步建议，带 version）
curl -s -X POST localhost:8102/api/tasks/2/complete \
  -H 'Content-Type: application/json' -H 'X-Operator: nurse01' \
  -d '{"result":"血压正常 120/80","contact_method":"phone","next_suggestion":"继续随访","version":0}'
# -> 201 执行记录

# 已完成再次提交 -> 409 冲突
curl -s -X POST localhost:8102/api/tasks/2/complete \
  -H 'Content-Type: application/json' -d '{"result":"再测","contact_method":"phone","version":0}'
# -> 409 {"error":{"code":"conflict","message":"task already completed; duplicate submission rejected"}}

# 查看任务执行记录
curl -s localhost:8102/api/tasks/2/records

# 批量标记逾期（无需短信平台；将计划日期早于今天的待办任务标记为 overdue）
curl -s -X POST localhost:8102/api/tasks/batch-overdue
# -> {"marked_overdue":3}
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

| code              | HTTP | 含义                       |
|-------------------|------|---------------------------|
| `invalid_request` | 400  | 请求格式 / 参数缺失错误        |
| `validation`      | 422  | 业务校验失败                 |
| `not_found`       | 404  | 资源不存在                   |
| `conflict`        | 409  | 并发冲突 / 已完成重复提交 / 唯一冲突 |
| `internal_error`  | 500  | 服务器内部错误                |

## 业务规则摘要

- 手机号格式：6–15 位数字，可带前导 `+`。
- 备注上限 500 字符；任务结果上限 1000 字符。
- 计划频次 `interval_days` 范围 1–365；单计划最多生成 1000 个任务。
- 开始日期不得早于今天；结束日期不得早于开始日期。
- 患者归档后不可新建计划；归档保留全部历史，业务数据不物理删除。
- 计划与任务生成、任务完成均使用事务；更新基于 `version` 乐观锁。
