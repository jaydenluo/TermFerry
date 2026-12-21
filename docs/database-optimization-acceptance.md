# 数据库工作台独立验收记录

以下为主控在本机独立运行的结果。各项以当时工作区为准，后续改动需重测。验收脚本和原始记录在本机 .vibe/db29/。主控已通过 vibeplan check、go test ./...、npm --prefix frontend run build 和 git diff --check。未在 Windows 实机或生产数据库验收。

## A01 恢复前核对备份包和目标库

- 已在旧版构建复现预览 A 后创建 B，开始恢复仍可点击。修复后用构建产物、模拟 Wails 接口在 Chromium 和 WebKit 运行 test-A01.cjs、narrow-A01.cjs，1250×800 与 640×520 均通过。旧按钮失效，重新预览后的确认框与请求均指向 B.tfbackup 和 restore_empty。
- go test -tags restore_postgres ./internal/service -run TestRestorePreviewPostgres -v -count=1 通过。隔离的 PostgreSQL 空库实测同路径换包、无预览、切库、换工具、重连拦截，并在 empty_b 读回 B。
- bash tests/fixtures/database/run.sh go test -tags=e2e ./internal/e2e -run '^TestDatabaseWorkspaceLocalBackupRoundTrip$' -count=1 -v 通过。隔离 Docker SSH 环境中 MySQL 和 PostgreSQL 均通过。记录见 fixture-A01.log。
- 主控 vibeplan check、npm --prefix frontend run build 通过。记录见 accept-A01.log。未用客户数据库。

- A01 第二轮增加私有临时副本后，主控再次通过 PostgreSQL 空库测试、两种浏览器两个尺寸的交互测试和 MySQL、PostgreSQL 的 SSH 恢复往返，详见 postgres-A01.log、recheck-A01.log。

## A02 同步作业逐行选择

- 主控运行 bash tests/fixtures/database/run.sh go test -tags=e2e ./internal/e2e -run Sync -count=1 -v，MySQL 和 PostgreSQL 通过（fixture-A02.log）。
- go test -tags sync_postgres ./internal/service -run TestDatabaseSyncSelection -count=1 -v 通过（postgres-A02-check.log）。原测试将数值最大的键当作末批，实际按编码后的文本排序。验收改为从计划提取最后一行键注入故障。重启后两表审计新增、更新和删除分别为 1/1/1、2/1/1，旧计划阻止写入，第二批数据过期时零写入，重启跳过已提交的 100 行。
- Chromium 与 WebKit 在模拟 API 下重新载入两表，核对两个排除项，重新勾选第二表一项，确认框与审计的两组计数一致。脚本 test-A02.cjs。

## A03 Doris 回执与状态

- test-A03.cjs 在 Chromium、WebKit 使用模拟接口复现旧摘要遗留。改动后两个浏览器切换批次时均清除摘要和标签，迟到的核对结果未显示，请求 verifyOnly 为 true。
- 主控运行 TERMFERRY_DATABASE_WITH_DORIS=1 bash tests/fixtures/database/run.sh go test -tags=e2e ./internal/e2e -run ^TestDatabaseDoris -count=1 -v，通过已提交回包丢失后的原标签核对、三模型及 SSH 空间测试。详见 fixture-A03.log。

## A04 多标签

- 主控运行 bash .vibe/db29/check-ui.sh frontend/tests/*.cjs，三个测试通过，见 ui-A04.log。含使用实际 Go 绑定和 SQLite、DuckDB 的切换、筛选、草稿、断开连接与延迟回包。仍需覆盖 SSH 意外断开。

## A05 工具菜单和对象目录

- 主控校正 TLS 测试定位到触发控件后，在 Chromium 验证 1100×750 和 420×560 下工具菜单、弹窗底部 TLS 选项与后续区域无遮挡，末项可点击，Esc 和点击外部关闭。结果见 nav.log。真实多引擎函数目录仍待验证。

## A06–A08 表格编辑、混合提交和追加

- bash .vibe/db29/edits.sh 在一次性 MySQL 8.0、PostgreSQL 和 MariaDB 11.4 验证。初次发现 MariaDB 的限定字段名未识别，修复 database_edit.go 后三引擎全通过（edits2.log）。覆盖并发冲突、复合键、追加、错误行列与混合事务。
- bash .vibe/db29/check-ui.sh frontend/tests/*.cjs 通过 7 项（ui-A08.log）。本机未安装 Microsoft Excel，尚未完成 Excel 客户端往返验收。

## A09、B01–B04 列布局、筛选与 SQL

- bash .vibe/db29/check-ui.sh frontend/tests/*.test.cjs，10 项通过（ui-B04b.log）。校正隔离测试连接步骤、目录宽度和标识符转义断言，修复取消只读查询后偶发显示 context canceled。包含冻结列、临时 PostgreSQL 的浏览器补全、执行计划、选区及多结果集、取消、长文本、多标签、窄窗口。
- bash .vibe/db29/sql.sh 在临时 PostgreSQL、MySQL 中通过筛选和计划预览专项验证，SQL 历史重启通过（sql2.log）。原生文件选择对话框仍待验证。

## B05–B07 事务、表设计和数据传输

- go test -tags database_transaction_fixture ./internal/service -run 'TestDatabaseManualTransactions|TestDatabaseDesignIntegration' -count=1 -v -args -cell-edit-local -cell-edit-mysql-bin=/opt/homebrew/opt/mysql@8.0/bin，临时 PostgreSQL、MySQL 均通过（txn.log）。
- go test . -run TestDatabaseTransferPostgres -count=1 -v -args -transfer-postgres 通过（transfer.log），覆盖四种文件、批量及取消。
- 调整重复隐藏面板的测试定位与 psql 换行处理后，11 项前端回归通过（ui-B07c.log），包括可写 SQL 提交、切库取消、关闭时回滚和结构设计器。尚未实测所有原生导入导出窗口。

## C01–C04 映射、差异、分批和恢复

- 主控执行 go test -tags 'sync_postgres sync_large' ./internal/service -run TestDatabaseSync -count=1 -v -timeout 35m，全部通过（sync-final.log）。百万行场景下的 SSH 写入 5 万行及复查，PostgreSQL 70.36 秒、MySQL 68.65 秒。另含 PostgreSQL 选择、比较转交、提交前后断线、仅重试指定行、检查点和连接变化。前次测试中断的临时 PostgreSQL 已核对目录和 PID 并停止。
- 14 项前端回归通过（ui-C04.log），包括比较和同步布局。跨引擎及 Doris 另测。

## C05–C07 Doris

- bash .vibe/db29/doris.sh 通过（doris.log）。使用 Docker 隔离 SSH、Doris FE/BE 3.0.8、MySQL 和 PostgreSQL。覆盖两种关系库双向迁移、PostgreSQL 写入 Doris、历史和拒绝字段、回执丢失、三模型导入与分片、宽行、SSH 空间统计和同引擎同步。未发生测试跳过。

## D01–D03 计划、保留与归档

- bash .vibe/db29/backup.sh 在隔离环境通过（backup.log）。含真实磁盘满、临时和复用连接、SSH 身份校验、备份留存中断和重试、归档兼容、加密 SSH 及压缩恢复测试。手动备份可加密，计划只保存压缩级别，不持久化口令。

## D04–D06 和最终集成

- bash .vibe/db29/local.sh 通过（local.log），含 MySQL、PostgreSQL 单表及多表恢复、依赖、失败清单、清理保护、停用及空间测试。
- bash .vibe/db29/doris.sh '^TestDatabase(Space|Doris|Cleanup|WorkspaceLocalBackup|WorkspaceCross|CrossPostgres|WorkspaceDataSync)' 通过 12 组且无跳过（last-fixture.log），含 Doris 分区清理与三引擎 SSH 采样。另测 SSH 断开与备份中断保护通过（ssh.log）。
- 对第一片已成功提交的 Doris 回执注入 Publish Timeout，第二片提交后断开 SSH，再模拟标签查询失败。恢复后两次 BE 写入、聚合值 50031，无重复写入（timeout.log）。
- TERMFERRY_LAYOUT=chromium bash .vibe/db29/check-ui.sh frontend/tests/*.test.cjs 通过 21 项，未跳过（last-ui.log）。含 Chromium、WebKit、jsdom 和数据库集成，各测试所用环境见 frontend/tests。Go 绑定测试需预先用 go test -c -o 生成二进制并设置 TERMFERRY_TAB_TEST_BINARY。测试环境使用 Node 22、jsdom 26、Playwright 与本地 PostgreSQL。
- 控制器的工作进程多次无法启动浏览器、访问 Docker 或监听回环端口，批次记录停在 exhausted_retries。未修改历史检查点或重置尝试次数。由主控独立执行项目集成检查与以上专项测试，按证据逐项回填。所有写入使用隔离测试库。

## 云端回读结果

已逐项核对 29 项任务状态及 58 条验收结果。28 项已完成，A08 已实现，等待 Microsoft Excel 客户端往返实测。

| 编号 | 任务 | 状态 | 限制及补充 |
|---|---|---|---|
| A01 | [恢复前核对备份包和目标库](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=903f3fad-a70a-46d3-9c12-5203a72028b7) | 已完成 | — |
| A02 | [保存并恢复同步作业的逐行选择](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=139e2f4c-cac9-41fc-bf90-d99f5ef624c2) | 已完成 | — |
| A03 | [隔离 Doris 批次回执和查询状态](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=4401a038-aa59-4711-9641-13c017c78729) | 已完成 | — |
| A04 | [多表和多查询标签页](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=8e5d2e8d-3335-49d2-8cc1-b990cd1426f1) | 已完成 | 真实 SSH 断开和界面回包隔离分别验证，未在桌面中途断开正在执行的写操作。 |
| A05 | [整理工具菜单与对象导航](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=7698f4b7-a66f-4f99-b864-441e3e070bba) | 已完成 | 本轮未在所有引擎逐个验证函数与过程目录。 |
| A06 | [原地编辑、暂存、撤销和统一提交](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=c9db0e10-8118-4fe6-8cb3-709b968fde45) | 已完成 | — |
| A07 | [新增、复制与多选删除记录](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=53be8444-7f05-4b38-a671-65aa0b309572) | 已完成 | — |
| A08 | [从 Excel 批量粘贴并追加新行](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=50785959-f7c0-4fcb-a52d-1f1da954229f) | 待 Excel 实机验证 | — |
| A09 | [列宽调整、自动适配与冻结列](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=6961d056-2b7c-40fe-bdb5-e800260cba30) | 已完成 | — |
| B01 | [高级筛选与条件组合](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=e14372a2-38ef-47dd-bc1a-8d59ceb28358) | 已完成 | — |
| B02 | [SQL 高亮、格式化与智能补全](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=13ec8326-c71d-463c-86ae-cc9f15536c01) | 已完成 | — |
| B03 | [选区执行、多结果集和 EXPLAIN](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=fa3eec74-aac3-4cda-b764-52ebdfba48e9) | 已完成 | — |
| B04 | [按连接管理 SQL 历史与收藏](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=7b82631b-bbcb-4941-b82b-778093edfb6b) | 已完成 | — |
| B05 | [可写 SQL 与手动事务管理](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=7a47c62e-a500-4130-bfe9-a8b7651a9b72) | 已完成 | MySQL 非事务型表不保证回滚，断线验证采用终止服务端会话。 |
| B06 | [可视化表结构、主键和索引设计](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=61b045d9-641e-4a8a-90e3-5bfb64001ffd) | 已完成 | 外部会话仍可能在检查和 DDL 之间修改结构。 |
| B07 | [CSV、Excel、JSON 与 SQL 导入导出](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=a2b0ea67-5c66-4559-9b0d-9b79349a2576) | 已完成 | Excel 取第一张工作表，SQL 限 INSERT、UPDATE、DELETE。 |
| C01 | [自动匹配表、键和字段并复用映射](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=b7792d2f-59e1-4344-a025-6dc43efe737a) | 已完成 | 同秒同结构重建的 MySQL 表可能无法区分。 |
| C02 | [按表汇总差异并逐字段对照](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=fb2611bc-e8a3-4f39-86cd-ef0bbd18dfc8) | 已完成 | — |
| C03 | [大表连续分批、动态并发与进度](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=5e138b98-10b2-4385-b954-1003170375a7) | 已完成 | — |
| C04 | [同步暂停、断线续跑、失败行重试和复核](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=29b26b0c-08f8-43cc-8869-c8d8942701be) | 已完成 | — |
| C05 | [Doris 表模型识别和写入预检](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=f76f8659-6323-45a0-a257-41a62cabf7db) | 已完成 | 分区预检限单列 RANGE 和 LIST，无法可靠判断的聚合会阻止写入。 |
| C06 | [Doris 大表分片和超时核对](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=b3f72e97-f2be-40f4-b728-46bf2d0812c1) | 已完成 | 分片使用本机临时文件，键摘要内存随数据规模增长。 |
| C07 | [Doris 导入历史、拒绝行诊断和恢复](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=3931451e-4fbc-4cff-9703-a27862073142) | 已完成 | — |
| D01 | [定时备份规则与自动建立连接](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=2dc9014e-00ab-4636-8a18-3676c85b9b42) | 已完成 | — |
| D02 | [按份数或天数保留本机备份](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=9e39c6b0-d799-4eba-aa6e-bf4a19155fd2) | 已完成 | — |
| D03 | [本机备份压缩与加密](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=e371679a-23a6-4600-bd47-a13db83cc5d8) | 已完成 | 手动备份可加密，定时配置不保存口令。 |
| D04 | [从本机备份选择表恢复](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=3bffec4e-ba8b-4c87-a8ed-7c5bd5f16c05) | 已完成 | 受限的 MySQL 备份需还原到隔离空库。PostgreSQL 需要已存在的目标 Schema。 |
| D05 | [空间构成与每日增长排行](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=91d9e221-d394-44d6-bd0f-5880b712da11) | 已完成 | — |
| D06 | [定时清理、空间预估与清理前备份](https://vibeplan.szxinjin.cn/projects/d47c5693-65a6-414a-a81e-897204c2191d?task=1b035184-fa32-4656-b9fa-805b5b9faa37) | 已完成 | 应用运行时执行，错过不补跑，失败停用，Doris 指定分区执行一次。 |

## 七项修复复验

父任务 80e87500-162d-4b0c-bf49-35373c871fff 保持进行中。以下记录只覆盖本轮，实际 Excel 与 Windows 桌面验收仍待执行。

| 问题 | 当前行为与验证 |
| --- | --- |
| 二进制往返 | PostgreSQL、MySQL、MariaDB × CSV、XLSX、JSON、SQL × 选中行、整表共 24 组通过。二进制字段按 0x 十六进制还原。 |
| 新增静默截断 | MySQL、MariaDB 非严格模式中超长值触发警告，整批新增与修改回滚。提交结果未知时通过 DB_EDIT_COMMIT_UNKNOWN 阻止重复新增。 |
| SQL 确认沿用 | 改文件、目标、设置或重新预览均需重新确认。组件测试覆盖同路径替换与迟到响应。 |
| MySQL 预览 | 仅准备语句，验证无写入。脚本写入限当前库可明确识别的单表 InnoDB DML。 |
| 草稿丢失 | 标签、主动断连和关闭 SSH 工作区共用检查。SQLite 实测切换工具、取消关闭和明确放弃。未覆盖进程崩溃、意外断线恢复。 |
| 导入导出入口 | 表数据及查询结果使用对应数据传输面板，独立保留备份工具。筛选测试已适配新入口，PG 和 MySQL 核对导出 60 行。 |
| 切换标签取消传输 | 隐藏保留面板，进行中拦截关闭。模拟延迟导出，切回后能看到完成路径。 |

涉及 internal/service/database_edit*.go、database_transfer_{export,import,types,mysql,mysql_test,roundtrip_test}.go，frontend/src/App.tsx、locales/en.json 和 workspace/database 下 DatabaseActivity、DatabaseDirectory、DatabaseProfileForm、DatabaseWorkspace、DatabaseExplorer、DatabaseResultGrid、DatabaseTransfer、DatabaseBackupPanel、DatabaseBackupDetails。测试位于 frontend/tests 下的 database-{activity,append,tabs,transfer}.test.cjs 和 database-filters.cjs。frontend/package.json 与锁文件声明测试依赖，tests/run-database.cjs 自动构建临时 Go 测试程序。

- go vet ./...、go test -race ./...、npm --prefix frontend run build、git diff --check、vibeplan check 均通过。Vite 仍提示部分产物超过 500 kB。
- 安装前端依赖及 Playwright Chromium 后运行 npm --prefix frontend run test:database，25 项通过。另以 WebKit 复跑备份恢复与调度 4 项通过。
- 本机 .vibe/db29 的 edits、sql、backup、local、doris 脚本最终通过。Doris 及相关同步共 8 组，含 SSH 空间统计和已提交响应丢失。另跑 TestDatabaseTransferPostgres、TestDatabaseTransferRoundTrip、TestDatabaseTransferBinaryEncoding、TestMySQLImportTargetBoundary 通过。未连接生产库。

## 独立数据库页面验收

父任务 80e87500-162d-4b0c-bf49-35373c871fff 继续测试。数据库统一从主菜单打开。App、RemoteWorkspace、DockerDashboard、DatabaseTunnel 负责独立入口与 SSH 生命周期。DatabaseDirectory、DatabaseProfileForm、DatabaseEnvironment、DatabaseWorkspace、DatabaseTabs、DatabaseToolActivity、DatabaseExplorer、DatabaseResultGrid、DatabaseCreateTable 和相关样式、语言资源负责交互。后端涉及 connection_auth.go、database_create_table_bindings.go、internal/service 的 workspace、container_metrics、workspace_transfer、docker_dashboard、database_connection、database_discovery、database_docker、database_profiles、database_read_only、database_create_table 及各数据库写入入口。

- Go vet、Go race 全仓测试、前端生产构建、git diff --check、vibeplan check 通过。构建仍有超过 500 kB 的分块警告。
- npm --prefix frontend run test:database 通过 31 项。database-app.test.cjs 使用模拟桥接在 Chromium 和 WebKit 验证双服务器同名表切换、独立页面、关闭单个连接。共享 SSH 的两种释放顺序由组件测试覆盖。
- 隔离 sshd 环境实测 TestDatabaseIndependentTunnel、TestDatabaseWorkspaceTransports 和 TestDatabaseDiscoveryOverSSH 通过。MySQL、PostgreSQL 在两种 SSH 连接上分别验证 TCP、Docker、Unix Socket。独立通道不开放文件管理。
- TestDatabaseCreateTableIntegration 在临时 MySQL 和 PostgreSQL 实例通过。TestDatabaseReadOnlyTargets 通过。新建表限这两种引擎。参考 DDL 仅含字段和主键。工具任务中心按当前工作区显示，暂未覆盖真实 Windows 客户端、Excel 和两台生产服务器联调。

### 2026-12-17 数据库界面精简

- App.tsx、DatabaseDirectory.tsx/.css、DatabaseDirectoryContext.ts、DatabaseExplorer.tsx、DatabaseWorkspace.tsx、DatabaseTabs.css、DatabaseGridTools.css、DatabaseEngineIcon.css、locales/en.json 调整目录收起、双击复位、快捷找表、内联发现列表、工具栏和任务入口。
- database-app.test.cjs、database-tabs.test.cjs、database-sql-editor.test.cjs 覆盖目录收起与恢复、保留当前表、对象页导入导出状态及等待长 SQL 高亮。前端生产构建和数据库 31 项测试通过，另跑 WebKit 7 项通过。模拟桥接检查 1240 和 680 像素窗口中的发现列表间距及关闭操作。
- 本轮未在原生 Wails 客户端验证系统快捷键。构建仍提示部分分块超过 500 kB。Windows 和 Excel 实机验收待办保持不变。

### 数据库选中样式

- 调整目录分组、连接、表、对象筛选与视图切换的选中色，移除数据标签的背景与顶部横线。连接的环境标识仍在目录和状态栏显示。
- 变更涉及数据库目录、引擎图标、表格工具和工作区样式，以及标签渲染与 database-app.test.cjs。生产构建通过，Chromium 和 WebKit 各通过两项测试，覆盖浅色和深色主题的选中色、透明背景和标签顶部边框。原生客户端显示待验证。

### 数据库目录控件布局

- DatabaseExplorer.tsx、DatabaseDirectory.css 和 DatabaseGridTools.css 将库名改为轻量切换入口，并合并对象范围、搜索和刷新。对象搜索按需展开，按 Esc 清除并收起。
- database-app.test.cjs 和 database-tabs.test.cjs 验证搜索焦点、快捷键、常规与窄窗口的列表展开、滚动及选项点击。前端生产构建和数据库 31 项测试通过，WebKit 另通过 5 项。原生客户端显示待验证。

### 数据库常用操作与布局复查

- App.tsx、数据库目录及英文翻译增加起始页新建与发现入口、无结果清除操作。DatabaseProfileForm.tsx、DatabaseProfileSafety.css 与 DatabaseWorkspace.css 重排连接参数、环境与保护选项。
- DatabaseExplorer.tsx、DatabaseSQLEditor.tsx、DatabaseTabs.css 按选择和结果展示行操作与导出，合并 SQL 执行及编辑工具，按用途平铺工具列表。
- database-app.test.cjs、database-navigation-layout.test.cjs 和 database-tabs.test.cjs 更新相应检查。生产构建通过，数据库全套 31 项串行通过。并行执行时 SQLite 多标签用例曾超过 15 秒，单独运行通过。WebKit 另有 6 项分次通过，覆盖目录、起始页、工具和弹窗布局。界面截图采用模拟数据，原生 Wails 显示尚待实机验收。

### 数据库工作流第二轮

- 起始页提供新建连接与服务器发现按钮。连接弹窗将连接参数按填写顺序排列，凭据导入放到标题栏，环境和写入保护集中到末尾。
- 表格只在有选中行时显示复制与删除操作。SQL 执行、结果上限、补全和格式化集中到编辑器下方，窄窗口自动换行。比较和同步页显示源端到目标端的执行方向。
- 数据库全套 31 项测试通过，生产构建通过。构建仍提示入口分块超过 500 kB。SQLite 多标签测试并行运行时曾超时，串行运行通过。截图使用模拟数据，原生 Wails 客户端待验收。

### 数据库工作流第三轮

- App.tsx、DatabaseTabs.tsx、DatabaseDirectory.css、DatabaseWorkspace.tsx 支持双击标签放大和恢复工作区。恢复原有目录折叠状态，起始页仍可新建连接或发现数据库。按连接、库、Schema 和表分别记住数据或结构视图。
- DatabaseExplorer.tsx、DatabaseGridTools.tsx、DatabaseResultGrid.tsx、databaseGridLayout.tsx 支持按当前页内容一键适配列宽，单列和整表使用同一套字体测量并计入已暂存内容。方向键移动，按住 Shift 扩选，F2 或回车编辑，Tab 切换字段，回车暂存并移至下一可编辑行。统一提交才写入。
- DatabaseComparePanel.tsx、DatabaseComparePanel.css、DatabaseSyncPanel.tsx 在操作区和确认时显示当前会话的源端与目标端，区分同名服务器。支持手动同名填入，已有目标表保留。读取作业按需展开。英文文案同步至 en.json。
- database-app.test.cjs、database-column-layout.test.cjs、database-inline.test.cjs、database-compare-panel.test.cjs 覆盖页面重载、布局恢复、冻结列滚动、跨列选择、键盘暂存和同步确认。npm --prefix frontend run build 通过，入口分块仍有超过 500 kB 的提示。npm --prefix frontend run test:database 通过 31 项。WebKit 模式复跑 app、column-layout、navigation-layout、backup-restore-layout、directory 和 backup-schedule 共 10 项通过。常规窗口、窄窗口和弹窗底部下拉检查通过。
- 表格写入使用隔离 SQLite。界面和同步方向验证使用模拟 Wails 接口。原生 Wails 显示与真实 SSH 跨库同步仍需实机验收。

### 数据库连接目录控件布局修正

- DatabaseExplorer.tsx 隐藏嵌入式连接目录中的 Schema 标题，保留无障碍名称和下拉选择。
- DatabaseDirectory.css 让数据库与 Schema 控件同排显示，并让筛选、刷新工具栏独占下一行，避免下拉列表遮挡操作按钮。
- Chromium 与 WebKit 的数据库导航测试通过，包含常规和窄窗口下拉几何检查。生产构建已通过，入口分块大小提示仍存在。

### 表分组默认收起

- DatabaseExplorer.tsx 移除表分组的默认展开条件。进入连接目录时表列表默认收起，搜索、收藏和最近使用筛选仍会自动展开匹配分组。
- database-app.test.cjs 增加默认收起断言，并覆盖手动展开后打开表的流程。Chromium 和 WebKit 测试通过，git diff --check 通过。

### 新建表设计器优化

- DatabaseCreateTable.tsx 将字段编辑改为连续设计网格，列头统一显示字段名、类型、主键、可空和操作。新增字段数量、常用类型提示和字段/索引/选项的设计导航提示，保留原有 SQL 预览、令牌校验和确认建表流程。
- DatabaseCreateTable.css 增加宽屏表格布局和窄窗口两列布局，SQL 预览单独分区，避免字段控件在小窗口被截断。
- database-create-table.test.cjs 通过，前端生产构建通过，git diff --check 通过。界面使用模拟 Wails 接口验证，真实数据库建表仍需实机验收。

### 新建数据库连接弹窗布局

- 连接方式独占第一行，每种方式显示图标。数据库类型紧随其后，连接名称上方显示当前数据库 Logo，其余字段各占整行。
- 数据库类型下拉使用浮层，常规窗口三列，窄窗口两列。弹出的选项带各自的 Logo，可滚动，打开时字段位置固定，列表限制在弹窗内容区域。
- 前端生产构建通过。Chromium 4 项和 WebKit 3 项测试通过，覆盖选项布局、Logo、打开下拉时字段位置、选中 PostgreSQL 和 Esc 收起。原生客户端显示待实机验收。

### 数据库连接表单标签对齐

- DatabaseProfileForm.tsx 和 DatabaseProfileSafety.css 将连接方式、数据库类型、名称、地址、密码、TLS、连接环境及其他条件字段统一为左侧标签、右侧控件的单字段行布局，名称标签保留当前数据库 Logo。
- 本机数据库的路径及浏览按钮使用同一个输入区域。连接方式说明保留在控件下方。
- database-app.test.cjs 验证 1240×760 与 420×480 窗口下标签与输入的相对位置及对齐、多列浮层位置和切换类型。前端构建、Chromium 4 项、WebKit 4 项、git diff --check 和 vibeplan check 均通过。原生客户端显示待实机验收。

### 数据库类型选择界面

- DatabaseProfileForm.tsx、DatabaseProfileSafety.css 和 Dropdown.tsx 使用紧凑类型按钮与独立宽度的浮层。十种类型各有彩色 Logo、名称及当前选中标记。普通窗口每行五项，窄窗口每行三项，极窄窗口每行两项，支持滚动和键盘选择。
- database-app.test.cjs 验证按钮宽度、网格列数、Logo、浮层位置、后续字段位置与选中效果。前端构建通过。Chromium、WebKit 各 4 项回归均通过。原生客户端显示待实机验收。

### 连接方式与环境布局

- DatabaseWorkspace.css 与 DatabaseProfileForm.tsx 将连接方式排为等宽单行。窄窗口内图标移到文字上方，四项仍在同一排。
- DatabaseProfileSafety.css 将环境选项收进统一的边框，使用彩色圆点与选中外环区分状态。生产环境仍会自动勾选写入前确认。
- 前端构建通过。Chromium 和 WebKit 各 4 项测试通过，覆盖常规与窄窗口的连接方式排列，以及生产环境的选中状态和写入保护。原生桌面端待实机验证。
