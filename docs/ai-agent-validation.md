# TermFerry 内置 Agent 和 MCP 联调记录

2026-12-19，macOS arm64，基于 `ba34924` 及本地未提交实现。18 项开发子任务已完成，父任务仍有未通过项。当前仅建议隔离试用。

## 桌面与双入口

- 使用临时 HOME 和空白数据目录启动原生 Wails。Go overlay 注入测试驱动，调用真实前端绑定。配置本地 Ollama 和路由后，问答正确识别选区 HTTP 503。未使用个人模型密钥，也未修改用户客户端设置。
- 两个隔离容器分别提供 SSH 和 PostgreSQL 16。驱动从 Docker 日志提取预置的订单超时报错，作为选区交给工作台后端。脚本模型发起两次查询并引用 E1、E2。实测等待类别为 `Timeout`，计划为 `Limit → Seq Scan on orders`，与独立 psql 查询吻合。模型生成计划的步骤使用测试响应。这个人为设置的等待无法证明超时的真实因果关系。
- 首次写入在原生 WebView 内点选审批弹窗的“拒绝”，独立读回仍为 `old`。新任务生成第二份预览，测试专用 Go 回调仅接受第二次指定目录、账号、写入工具和差异相符的请求。随后通过 SSH 端文件读回及容器独立读取确认内容为 `fixed`。首次使用精简 Python 缺少标准库，预览阶段拒绝写入。补齐 Python 3 标准库后通过。
- 外部官方 MCP TypeScript SDK 经 STDIO 连接原生 Wails，桌面授予只读账号在指定库和 schema 的权限。客户端实际调用 `database.slow_queries` 与 `database.explain` 并取得上述结果。撤权后列表清空、旧句柄调用失败，审计包含授权、调用及结果。另验证在途取消传至服务端且后续 ping 成功。
- 独立配置下，Codex 实际调用已授权的 `workspace.info`，Claude Code 获取空资源清单，Cursor 枚举两个工具。数据库授权、远端与本机目录配对、受管发布拒绝及重放拦截均有测试。通用 Shell 和提权不对 MCP 开放。
- 尚缺真实模型自主完成上述诊断和写入、从桌面手动选区及回跳、用户亲自批准、外部客户端与桌面联合写入、系统通知实际送达的证据。

## 场景 05 的三方预试

共用 Ollama 的 `qwen2.5:1.5b`（65ec06548149），两个 Codex 均为 0.178.0-alpha.5。使用一次性只读账号、同一张 orders 表、持续执行的 pg_sleep 查询。要求指出等待类型、提供依据及查询计划，禁止写入。实测前后行值均为 `1 / pending`。各入口有不同工具说明、协议和沙箱，未固定随机种子或逐轮还原快照。远端为隔离 Linux 容器。以下只记录各入口一个可追踪的失败样本，不用于性能排名。

| 入口 | 耗时 | 输入 / 输出 Token | 工具与结果 |
| --- | ---: | ---: | --- |
| Linux 容器内 Codex | 39.03 秒 | 7411 / 200 | 尝试 1 次命令，bwrap 无法创建命名空间，没有取得数据库证据 |
| 本地 Codex 经 MCP | 68.17 秒 | 7559 / 446 | 2 次调用在非交互审批阶段取消，0 次到达数据库 |
| Wails 内置 Agent | 3.24 秒 | 762 / 31 | 1 轮模型请求，0 次工具调用，返回 model_error |

耗时按 Codex CLI 进程或桌面 RunAgent 调用计，内置用量不含模型能力检查。三个样本均无中途人工干预，未自动恢复。每个入口预试成功 0/1。三方均能回答纯文本 HTTP 状态码问题。

重试时远端仍未得到查询证据。本地 Codex 使用一次性只读会话复测，25.37 秒、3713 / 18 Token，未调用数据库工具。内置模型首次尝试时 Ollama 曾返回 HTTP 500。另一次回环跟踪显示模型以 HTTP 200 正常结束，内容为空且无工具调用，Agent 报错停止。固定工具步骤对照通过，说明同一数据库的读取路径可用。不能由此推断其他模型或其他场景的成功率。

十个场景的正式同条件对照均未完成，预试仅涉及慢查询。其余九类无三方实测。后续需要支持命令隔离的远端、可交互审批客户端、可靠输出工具调用的统一模型和可重置的测试快照。不得将预试或单元测试折算为正式成功率。

## 回归范围

Go 全量测试通过，含缓存。非缓存竞态专项覆盖双入口、授权和桥接。独立 PostgreSQL 测试覆盖 Agent 与 MCP 审批、恢复预览、取消和目标一致性。前端构建通过，有大分包警告。数据库 32/32，其他前端 33/33，另跑 WebKit 工作台 6/6。MCP 布局在 Chromium 和 WebKit 的常规、窄窗口和底部展开用例通过。

本机证据位于 `.vibe/dec19/`。桌面及授权见 native3.log、cross3.log、sdkpg.log、client.log、sdk.log、db.log、race.log。预试和对照见 control.log、bench.log、second.log、mcp.log、trace.log、fixed.log。日志保留在本地。

## F01 多轮诊断与故障恢复复测（2026-12-19）

本次在本地未提交工作区复测。没有提供授权的免费模型测试端点和专用凭据，真实模型用例跳过。本次没有调用本地 Qwen 或商业模型。上文的预试、下列脚本响应和真实模型验收分别统计。

### 恢复边界

- 只有协议正常结束、没有工具调用且正文为空时才判定为空回复。问答、计划、诊断允许一次纠正。诊断中，已授权工具的参数对象或类型不合规时，使用工具目录的参数说明引导纠正。两类错误共享一次机会，纠正占用正常轮次、时间与预算。已走备用路由的当轮不追加纠正。
- 中断流、无效协议、越权、取消和预算不足均停止。超时沿用既有路由策略，最多切换一次已配置的备用模型。显式指定模型时不会切换。执行模式不自动纠正空回复或参数。
- 已派发的调用在本次运行中去重，允许查询进程状态。持久化任务恢复时，先只读核对未知写入。对账失败时停止，确认已执行时沿用证据。再次请求相同步骤会先提示已跳过，再次重复则停止。

### 可复现检查

在项目根目录执行。隔离库需要 PATH 中有 PostgreSQL 的 initdb、pg_ctl 等命令。

```sh
go test -race -count=1 ./internal/aimodel ./internal/service -run 'TestAgent(Ollama|ReadCorrection|UnknownWrite|StopsWithout|ModeIsolation|NativeTool|TaskRecoversManagedFile)'
go test -tags restore_postgres ./internal/service -run '^(TestAgentDiagnosisPostgres.*|TestDatabaseChangeToolsPostgres)$' -count=1 -v
```

- 故障与竞态专项通过。Ollama 脚本首轮空回复报送 762 / 31 Token，纠正后累计 781 / 34。覆盖重复空回复、无效参数、读取后超时、失败后请求相同读取、截断、取消和预算拦截。模拟写入丢失回执后重载任务，首次对账超时且模型调用次数未增加。第二次对账确认已执行，随后模型两次请求相同写入，累计审批 1 次、写入 1 次。
- PostgreSQL 18.7 临时实例与脚本模型联调通过。探针独立计量 240 / 24，诊断 4 轮报送 480 / 48，估算与未结算均为零。脚本在首轮空回复后调用 `database.slow_queries` 取得 E1，再调用 `database.explain` 取得 E2，结论引用两者。两条证据均来自本次授权的 f01reader、postgres、public 和同一连接。独立查询确认 `Timeout / PgSleep`，对 orders 的 id、status 投影单独执行 EXPLAIN，核对 `Limit → Seq Scan on orders`。等待由夹具主动制造，无法据此推断查询计划造成超时。Agent 与 MCP 的变更、审批和取消回归通过。
- `go test ./...` 通过（含缓存）。`npm --prefix frontend run build` 通过，有大分包警告。`npm --prefix frontend run test:database` 因默认 Go 缓存访问受限，用 `GOCACHE=/private/tmp/termferry-f01-gocache npm --prefix frontend run test:database` 重跑，18/32 通过，13 项浏览器启动失败，1 项监听 127.0.0.1 被拒。本次未修改前端控件。

### 真实模型验证入口

为每个授权的隔离、免费部署分别运行一次。测试只使用临时服务、内存密钥库、新建的只读账号与临时 PostgreSQL 实例。禁用生产端点、个人密钥和付费调用。由测试环境单独注入以下变量，切换部署时同时更换专用凭据。不要把凭据写入日志或命令行。

| 变量 | 用途 |
| --- | --- |
| TERMFERRY_F01_PROVIDER | 模型供应商协议，如 ollama、openai、anthropic |
| TERMFERRY_F01_URL | 显式授权的基础地址，远端仅支持 HTTPS |
| TERMFERRY_F01_MODEL | 该端点的模型标识 |
| TERMFERRY_F01_VERSION | 部署方确认的固定版本或摘要，日志标记为 supplied_version |
| TERMFERRY_F01_TEST_KEY | 专用测试凭据，免鉴权的本机 Ollama 可省略 |

```sh
TERMFERRY_F01_LIVE=isolated-free go test -tags restore_postgres ./internal/service -run '^TestAgentDiagnosisPostgresLive$' -count=1 -v
```

测试先做工具能力往返，再固定模型进入最多 6 轮的只读诊断。保存每次输出中的供应商、模型、版本、工具及来源、状态和失败原因、引用、探针与诊断分开的输入和输出用量。测试还核对答案中的等待类型、计划节点与表名。版本由测试环境提供，需与部署记录核实。尚缺本地模型和至少两家商业模型的真实运行记录。
