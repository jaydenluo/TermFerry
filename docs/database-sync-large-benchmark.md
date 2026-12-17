# C03 大表差异同步实测

2026-12-17 在 macOS arm64 上运行。以下命令从项目根目录执行。带标签的测试会创建隔离的临时数据库，需要 PostgreSQL 和 MySQL 服务端及命令行工具可用。前端专项测试沿用项目测试环境中的 jsdom 和 Playwright。

```sh
go test -tags sync_large ./internal/service -run TestDatabaseSyncLarge -v -count=1 -timeout 35m
go test -tags sync_postgres ./internal/service -run TestDatabaseSync -v -count=1
go test ./...
npm --prefix frontend run build
node --test frontend/tests/database-compare-panel.test.cjs
```

以上命令均通过。两种数据库的基准合计耗时 153.67 秒，包含建库、准备数据、边界检查和清理。

## 16cfd87a-4139-4a84-b9d1-6adc06a4ed6a

每个引擎在临时库里建立两个复合主键表。源表有 1,000,000 行，目标表已有 950,000 行。通过 TermFerry SSH 工作台连接本地测试 SSH 服务，向数据库转发请求时每次写入增加 25 ms 延迟。总耗时从预览开始算到全表复查结束。吞吐为写入阶段的平均行速和计划载荷速率。峰值为每 20 ms 采样的 Go HeapAlloc，未测数据库进程或整机内存。

| 引擎 | 预览秒 | 总耗时秒 | 行/秒 | KiB/秒 | 峰值堆 MiB | 预检并发峰值 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| PostgreSQL | 3.77 | 73.25 | 1030.8 | 38.3 | 58.2 | 2 |
| MySQL | 5.59 | 62.73 | 1335.1 | 49.5 | 18.6 | 2 |

两个作业均完成 30 批。前六批分别为 100、100、200、400、800、1600 行，接着 23 批各 2000 行，末批 800 行。每批均已提交，累计新增 50,000 行。目标表计数均为 1,000,000，复查差异为零。

## 7f9997ef-09f4-48d6-8d02-2acda6f74122

- 两个引擎另以直连测试复合键、两个 9,000,000 字节字段、NULL、新增、更新、删除和尾行。跨越 16 MiB 后分批处理，宽行预检并发峰值为 1。六项操作完成后再次预览为零差异。
- TestDatabaseSyncBatchBoundaries 从分批存储中逐项读取 7,203 个复合键，核对顺序和批号，验证样本外末行排除和未发布计划清理。TestDatabaseSyncPreflightLoad 覆盖延迟、宽行、连接占用和连接池上限变化。
- PostgreSQL 审计表确认取消和预检冲突时写入数为零。重启后跳过已提交批次，核对提交状态未知的行时无重复写入。
- 前端组件测试验证进度、批数、行速、字节速率、无法估时提示、完成后忽略迟到响应，以及重新预览时保留样本外选择。组件测试使用测试绑定，数据库指标均来自上述真实实例。

另运行了 `node --test frontend/tests/database-sync-layout.test.cjs`。沙箱阻止 Chromium 和 WebKit 启动，1100×750 和 420×560 的布局断言尚未运行，原生窗口未验证。
