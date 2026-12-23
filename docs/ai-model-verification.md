# B01 模型设置验证记录

2026-12-18，macOS arm64，Go 1.26.12。初始基线 `12f55e766476f4e22d577af6643fff43300c965c`，续验基线 `ba3492420ddbe3d2fa3e53693458ca3cd01260f0`，运行于本地工作区，包含已有的未提交修改。

## B01.1 · 1ee821eb-8266-40e0-a0ff-067520316aea

- `internal/service/ai_models_test.go` 使用临时 SQLite 和模拟凭据库。新增、编辑、保留密钥、轮换、显式清除和删除通过。保存返回、设置列表、SQLite 配置值和 `ConfigurationBackup()` 均未包含测试密钥。拒绝在地址或模型名中保存新旧密钥。拒绝跨地址沿用原凭据，凭据库锁定或拒绝写入、删除时有明确错误，原配置不变。
- `internal/vault/model_test.go` 验证同 ID 下服务器密码与模型 API Key 分开存储，并用模拟系统凭据库验证旧凭据迁移。模型 API Key 保存于应用数据目录的 `credentials.db`。
- `frontend/tests/ai-model-settings.test.cjs` 以 jsdom 和隔离的 Wails 替身验证了行内下拉顺序、选择及手输模型、变更地址清空密钥、编辑不回填、保存、工具测试、取消和确认删除。初次 Chromium 启动因沙箱权限失败。后续隔离 Chromium 三种尺寸的实际几何与点击检查均通过，见 `.vibe/continue/current-ui.log` 的 model settings 子测试。布局用例为 1050×760、340×540 和 410×350，包含滚至弹窗底部后展开模型选项。
- 远端仅允许 HTTPS，本机回环可使用 HTTP。模型名支持手输，预设仅作建议。保存后须重新验证工具。配置备份沿用原有白名单，不导出模型配置或凭据。

## B01.2 · 29a8f50e-444f-4da4-be19-21e85963cb36

`internal/aimodel/probe_test.go` 的 `TestProviderMatrix` 使用 httptest 回环 HTTP 服务，每项均为协议模拟。每类接口 8 个用例，共通过 64 个。下表最后一列单列后续真实推理记录。工具通过要求正确关联工具结果并回传随机码。错误列包含 401、429 和截断，拒绝列包含纯文本回复和错误回传码。

| 供应商 | 协议 | 流式 | 工具往返 | 取消 | 错误 | 拒绝 | 真实模型 |
|---|---|---|---|---|---|---|---|
| OpenAI | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| Anthropic | Messages SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| DeepSeek | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| 通义千问 | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| 智谱 GLM | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| MiniMax | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 未测 |
| Ollama | /api/chat NDJSON | 通过 | 通过 | 通过 | 通过 | 通过 | 本地 Qwen2.5 1.5B 通过 |
| 自定义兼容接口 | Chat Completions SSE | 通过 | 通过 | 通过 | 通过 | 通过 | 隔离 HTTPS 上的 Qwen2.5 1.5B 复跑通过 |

`TestRejectRedirectAndMalformedTool` 验证拒绝重定向、错误帧和异常工具序号。`TestAIModelCapabilityAndCancel` 验证服务端默认仅允许问答，工具往返通过后放行，重新探测失败或保存配置后撤销，探测期间拒绝修改和删除。测试工具只生成随机码，不接触工作区资源。

### 真实模型续验

主控隔离实测记录位于 `.vibe/continue/`，本轮复核了日志和探测代码。模型标识 `qwen2.5:1.5b`，用例 `TestLiveToolRoundTrip` 先检查流式文本，再让模型请求无参数探测工具、接收随机码并正确回传。下表时间为 Go 子测试耗时，包含多次请求。

| 入口与条件 | 首次运行 | 复跑 | 证据 |
| --- | --- | --- | --- |
| LOCAL，本机回环 HTTP 访问 Ollama | 通过，28.26 秒 | 无记录 | `local-live.log` |
| REMOTE，独立 Linux 容器通过隔离网络和受信 HTTPS 代理访问 OpenAI 兼容接口 | 模型请求超时，96.60 秒 | 通过，7.81 秒 | `remote-timeout.log`、`remote-live.log` |

两种协议均由隔离模型服务提供。REMOTE 只验证跨容器 HTTPS 链路，未使用商业 API、远端 Codex 或生产数据。日志没有记录超时根因、模型权重摘要、推理参数、Token 或计费，不能据此比较速度、可用率或成本。真实模型的取消、限流、拒绝和认证错误仍未实测。

### 与父任务集成测试的关系

- `internal/service/agent_mcp_integration_test.go` 使用脚本化流式模型和回环 SSH 验证诊断、规划、拒绝及重新审批后的文件读回。真实 Qwen 探测没有执行这些运维动作。SDK 的在途取消证据 `cancel.log` 仅覆盖 MCP 协议。
- `focus-1.log` 至 `focus-3.log`、`current-ui.log` 是先前的 Chromium 成功记录。`webkit3.log` 复现双终端，`webkit4.log` 是延时探针结果。改为按单终端条件等待后，本轮浏览器启动被沙箱阻断。真实 Wails 桌面跨主机诊断、审批和[三种入口的十类对照](ai-agent-plan.md#本轮对照结果)仍待实测。

### 复核命令

- `go test ./...` 通过。默认未显式启用时，`TestLiveToolRoundTrip/LOCAL` 和 `REMOTE` 均跳过。上表实测来自独立启用的专项运行。
- `go test -v -timeout 40s ./internal/aimodel` 可查看逐项结果。
- `go test -race -run 'TestAIModel|TestProviderMatrix|TestRejectRedirect' ./internal/service ./internal/aimodel` 通过。
- `wails generate module` 生成本地绑定，`npm --prefix frontend run build` 通过，Vite 有大分包警告。
- `node --test frontend/tests/ai-model-settings.test.cjs frontend/tests/audit-panel.test.cjs` 两项通过，浏览器布局用例默认跳过。用 `TERMFERRY_LAYOUT=chromium node --test frontend/tests/ai-model-settings.test.cjs` 单独启用实际布局检查。

### 隔离实测入口

仅对授权的测试部署启用。用 `TERMFERRY_B01_LOCAL_` 和 `TERMFERRY_B01_REMOTE_` 两组进程环境变量分别提供 `ENABLED=1`、`PROVIDER`、`URL`、`MODEL`，需要认证时通过安全注入提供 `KEY`。本地可使用 `ollama` 和 `http://127.0.0.1:11434`，远端使用对应协议和带版本路径的 HTTPS 基础地址。执行 `go test -count=1 -v -run TestLiveToolRoundTrip ./internal/aimodel`。每组先验证流式文本，再执行两轮工具交互，可能产生推理费用。分别核对两组子测试结果，跳过不能计作通过。
