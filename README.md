# TermFerry

中文 · [English](README.en.md)

> [!IMPORTANT]
> **👋 欢迎加入 QQ 群：1106556007**
>
> 群内可以交流 TermFerry 的使用问题、功能建议和技术开发，也欢迎讨论商务合作、项目合作、协同开发、SSH、Linux、Docker、服务器运维以及日常生活。

> [!TIP]
> **🤝 赞助商 · [TokenFLS GPT 中转站](https://www.tokenfls.com/register?aff=6C336V8Y23QX)**
>
> **让 AI 编程更尽兴，让调用成本更轻。不降智，不 Overload。**
>
> 限量开放开发者用户，专注服务质量与调用稳定性。**¥1 人民币即可获得 $1 美金额度**，叠加超低模型计费倍率，让每一份预算支持更多开发尝试。
>
> [前往 TokenFLS，了解模型与价格 →](https://www.tokenfls.com/register?aff=6C336V8Y23QX)

**TermFerry 是一款面向 Windows、macOS 和 Linux 的桌面 SSH 客户端，集成多标签终端、SFTP 文件管理、rsync 目录同步和 Docker 容器监控。** 它可以帮你把服务器从密码登录切换到 SSH 密钥登录，并为不同账号配置公钥和访问限制。

在多台服务器之间检查日志、修改配置或发布文件时，可以从最近连接恢复常用工作位置，用标签切换已打开的 SSH 会话。临时传文件可以直接使用工作台里的 SFTP 文件树。反复发布构建文件或备份目录时，保存一份同步任务，下次比较变化后再执行。

[官网下载最新稳定版](https://termferry.szxinjin.cn/#download) · [GitHub Releases 与历史版本](https://github.com/jaydenluo/TermFerry/releases) · [升级日志](CHANGELOG.md)

## 主要功能

以下应用截图来自 TermFerry v1.1.4 界面，使用演示服务器、文件和指标数据。

### 从密码登录切换到 SSH 密钥登录，按用户配置密钥权限

1. 在「密钥」中创建或导入 SSH 密钥，然后到「服务器」列表点击对应主机的「安全状态」，打开「用户密钥」。
2. 点击「开通密钥登录」，选择密钥并按需输入服务器的登录密码。TermFerry 会为当前登录账号写入公钥，并验证密钥能否登录。
3. 验证成功后，需要停用服务器密码认证时，再点击「关闭密码登录」。此操作需要 root 或免交互 sudo 权限。TermFerry 会在修改 SSH 配置前后验证纯密钥登录，失败时尝试恢复配置。

![在服务器的用户密钥页面为当前账号开通 SSH 密钥登录](docs/readme-images/zh-CN/ssh-key-setup.png)

在同一页面可以新建普通用户、将新用户加入服务器的管理员组，或纳管已有账号。选择账号后点击「绑定密钥」，为该公钥设置允许登录的来源 IP 或 CIDR，也可禁用 SSH 转发或禁止分配交互式终端。每个账号可以绑定多把密钥，分别配置限制，并按需验证或撤销授权。

![为 release 用户绑定公钥并配置来源、转发和终端限制](docs/readme-images/zh-CN/ssh-key-access.png)

### 最近连接与多服务器 SSH 工作台

首页展示最多 24 台最近连接的服务器。打开多台服务器后，可以通过标签切换，每台服务器的终端和文件标签会保留。一个工作台可以打开多个交互式终端，运行 `vim`、`top` 等程序，也支持终端输出搜索和断线重连。连接内网主机时，可配置多级跳板机以及 HTTP CONNECT、HTTPS CONNECT 或 SOCKS5 代理，代理支持账号密码认证。

![最近连接页面，展示四台可直接打开的演示服务器](docs/readme-images/zh-CN/recent-connections.png)

![SSH 工作台，顶部是服务器标签，左侧是远程文件树，右侧是交互式终端](docs/readme-images/zh-CN/ssh-workspace.png)

### 终端输入建议

在 SSH 终端输入命令前缀，例如 `git `，即可看到来自快捷命令、使用历史和内置 Linux 命令的候选项。按 `↑` / `↓` 切换候选，按 `→` 或点击填入，按 `Esc` 关闭。填入后可继续编辑，按回车才执行。

![SSH 终端输入 git 后显示命令建议和键盘操作提示](docs/readme-images/zh-CN/command-suggestions.png)

### 可视化安装 Codex 与更换 API Key

连接服务器后，点击工作台工具栏的「安装 Codex」。弹窗会检测服务器能否访问官方安装地址，可选择官方脚本或 npm 安装。填写 API 地址和 API Key，也可指定模型 ID，再点击「安装并配置」。

![Codex 安装弹窗，展示官方脚本和 npm 选项、API 地址及模型设置](docs/readme-images/zh-CN/codex-install.png)

检测到 Codex CLI 已安装后，同一弹窗会显示版本和安装来源。点击「换 API Key」可更新远程配置。还可以检查并修复 `codex` 命令，或应用和撤销用于改善终端文字复制的补丁。

![Codex 已安装时的 API Key 更换表单，密钥以掩码显示](docs/readme-images/zh-CN/codex-change-key.png)

### 可视化安装 Docker 与更换镜像源

点击工作台工具栏的「安装 Docker」，查看远程服务器的系统、Docker Engine、Compose 和服务状态。Docker 尚未安装时，可先检查「Docker Hub 镜像源」中的配置，再点「确定」，通过服务器的软件包管理器安装 Docker 和 Compose，并应用镜像源。

![Docker 未安装时的弹窗，展示远程服务器状态、预填的镜像源 JSON 配置和确定按钮](docs/readme-images/zh-CN/docker-install.png)

「Docker Hub 镜像源」现在使用 JSON 数组编辑。弹窗会读取服务器已有的镜像源。首次配置时会预填默认地址，确认后才会应用。可以在编辑框中增删 HTTP 或 HTTPS 地址，每个地址用双引号括起，地址之间用逗号分隔，写法如下。

```json
[
  "https://registry.example.com/",
  "https://mirror.example.com/"
]
```

将数组改为 `[]` 并点击「确定」，即可清除镜像源并直连 Docker Hub。应用镜像源变更会重启已安装的 Docker 服务，运行中的容器可能短暂中断。

![Docker 已安装时的镜像源设置，展示 JSON 数组、重启提示和确定按钮](docs/readme-images/zh-CN/docker-mirrors.png)

### Docker 容器列表、日志与资源趋势

连上 Docker 主机后，点击「查看容器」。容器页跟随当前服务器标签切换，可以按 Compose 项目筛选，查看容器镜像、运行状态、端口和日志，也能按 CPU 或内存使用量排序。容器列表打开时会自动刷新即时指标。

![Docker 容器列表，显示运行状态、端口和即时 CPU、内存指标](docs/readme-images/zh-CN/docker-containers.png)

在「资源趋势」安装服务器端采集器，可多选容器对比 CPU、内存、CPU 限流、OOM 次数和可选的磁盘 I/O 历史。默认每 60 秒采样、保留 60 天，两项均可调整。采集器以独立 Docker 容器运行，关闭桌面应用后仍继续采集。历史采集需要 Linux 主机启用 cgroup v2，并使用有权运行 Docker 命令的 SSH 账号。

![Docker 资源趋势，以折线对比多个容器的 CPU、内存和其他历史指标](docs/readme-images/zh-CN/docker-resource-trends.png)

### SFTP 文件传输与远程编辑

在文件树中浏览和筛选远程目录、添加收藏，上传或下载文件与文件夹，并在传输队列查看进度。右键菜单提供新建、重命名、复制、删除和权限修改等操作。文本文件可在工作台内编辑，保存时备份原文件为 `.bak`。

![SFTP 文件树及文件操作菜单](docs/readme-images/zh-CN/sftp-files.png)

#### 远程图片预览

点击 SFTP 文件树里的图片，即可在工作台标签页中直接预览。用左右箭头切换同一目录的上一张或下一张，用底部工具栏缩放或恢复适应窗口，也可以拖动图片查看细节。支持 PNG、JPEG、GIF、WebP、SVG、BMP、ICO 和 AVIF，单张预览上限为 20 MiB。

![工作台内预览远程图片，显示同目录切换按钮与缩放工具栏](docs/readme-images/zh-CN/remote-image-preview.png)

### 在文件管理器中使用 TermFerry 粘贴

先用系统的「复制」选取本机文件或文件夹，再右键选择目标。无需打开主窗口或创建同步任务。

- **Windows** 安装版默认注册右键菜单。右键点击目标文件夹或打开后的空白处，选择「使用 TermFerry 粘贴」。Windows 11 可在「显示更多选项」中找到。便携版需先在「设置 → 系统集成」开启，移动程序后请重新开启。
- **macOS** 将应用拖入「应用程序」并启动一次。在 Finder 中右键点击**目标文件夹本身**，在「快速操作」或「服务」中选择「使用 TermFerry 粘贴」。删除应用前请在「设置 → 系统集成」关闭该操作。

复制引擎自动选择并发和分块方式。连续粘贴会排队，可暂停、继续或取消。取消会保留已经完成的文件。复制失败时窗口会保留错误信息，可重试。默认小文件完成后不弹窗，可以在「系统集成」关闭自动关窗，或开启复制后内容校验。

同名目录会合并，目标独有的文件会保留。同名文件可选择覆盖、仅源文件较新时覆盖、跳过，也可将选择应用到后续冲突。只复制普通文件和目录，不删除源文件，不接管系统粘贴快捷键。符号链接和特殊文件会跳过并提示。

### 目录比较、单向镜像与双向同步

选择本机或已保存的服务器作为两侧端点，支持本机与远程互传，也可在两台远程主机之间同步。远程目录可以浏览选择。可为文件发布和增量备份保存单向任务，或选择双向同步合并两侧的修改。任务名称可留空，由目录自动生成。

点击「比较并预览」，查看两侧扫描进度、变更类型、文件大小和修改时间，再选择要执行的变更。单向同步中，目标文件的修改时间晚于或等于源文件时，覆盖需确认。双向同步以文件上次一致时的内容为基线。首次比较时同名文件内容不同，或两侧都修改且内容不同时，可选保留左侧、保留右侧或跳过。删除需单独确认。

任务和最近一次比较记录会保留。执行前重新比较，可按最新结果重试未完成的项目。

![双向同步预览，显示两侧文件大小、修改时间和冲突处理选项](docs/readme-images/zh-CN/sync-preview.png)

| 设置 | 用途 |
| --- | --- |
| 增量更新 | 复制目标端缺失的文件，更新源端较新的文件，保留目标端独有文件。 |
| 文件镜像 | 覆盖有差异的文件。目标端独有文件可在预览中单独勾选删除。 |
| 双向同步 | 传播两侧的修改，逐项处理内容冲突和删除。 |
| 包含与排除 | 每行一条规则，按两侧各自根目录的相对路径匹配，使用 `/` 分隔并区分大小写。包含留空时允许所有文件。排除规则优先，例如 `.git/**` 和 `**/*.log`。 |
| 同步空文件夹 | 将符合规则的空文件夹列入预览，并在目标侧创建缺少的目录。 |

![同步任务编辑弹窗，包含源和目标、方向、策略、传输方式及过滤规则](docs/readme-images/zh-CN/sync-settings.png)

#### 传输方式

- **SFTP 加速**适合日常同步。大文件分块流水写入，多个小文件并行传输。两台远程主机之间的 SFTP 传输经桌面端中转。
- **rsync 差量传输**适合本机目录参与的同步。目标已有文件时可复用相同数据块。本机及涉及的远端需安装 rsync 3.x，远程传输复用 TermFerry 已认证的 SSH 连接。应用可检查并协助安装 rsync 依赖。
- **服务器直传（rsync）**适合两台远程主机之间的单向同步。文件由源主机直接发到目标主机。两端均需 rsync 3.x，源主机需能通过 SSH 密钥登录目标主机。

### 服务器与 SSH 密钥管理

在服务器列表按组筛选，查看连接延迟、认证状态和最近检查结果。可批量检查服务器或开通密钥登录，也可导出 OpenSSH 配置。密钥页可以创建或导入密钥、查看绑定关系和验证登录。换钥时先验证新密钥可以登录，再移除旧公钥。

![服务器列表，展示分组、认证状态、连接延迟与批量操作入口](docs/readme-images/zh-CN/servers.png)

![SSH 密钥管理页，展示密钥指纹和使用情况入口](docs/readme-images/zh-CN/ssh-keys.png)

## 安装与快速开始

1. 从官网下载最新稳定版，选择对应系统和处理器架构的安装包。历史版本可在 GitHub Releases 下载。 [官网下载](https://termferry.szxinjin.cn/#download) · [GitHub Releases](https://github.com/jaydenluo/TermFerry/releases)
   - **macOS** 打开通用 DMG，将 TermFerry 拖入「应用程序」，然后从「应用程序」打开。首次启动如被拦截，请按下方的放行步骤操作。
   - **Windows x64** 运行 `setup.exe` 安装，或直接运行 `portable.exe`。应用使用 Microsoft Edge WebView2，缺少运行时时可通过安装包引导安装。
   - **Linux x86-64 / ARM64** Ubuntu 22.04 及更新版、Debian 12 及更新版使用 `.deb`，下载后运行 `sudo apt install ./TermFerry-*.deb`。Fedora 使用 `.rpm`，运行 `sudo dnf install ./TermFerry-*.rpm`。安装后从应用菜单启动 TermFerry。Linux 升级时下载新版本的同类安装包，再通过系统包管理器安装。
2. 在「服务器」添加主机地址、端口和登录账户，选用 SSH 密钥或密码。首次连接时核对主机指纹。
3. 打开远程工作台使用终端和文件树，或进入「文件同步」新建任务，选择目录、比较并预览，再执行选中的变更。

### macOS 首次启动时放行 TermFerry

GitHub 发布的 macOS 安装包使用 ad-hoc 签名。首次打开时，如果 macOS 提示无法验证 TermFerry，请按以下步骤操作。

1. 关闭提示，打开「系统设置 → 隐私与安全性」，向下滚动到「安全性」。
2. 找到「已阻止 ‘TermFerry’ 以保护 Mac」的提示，点击右侧的 **「仍要打开」**。
3. 在确认窗口中再次选择「打开」或「仍要打开」。如系统要求，请验证身份。

![macOS 隐私与安全性界面中，TermFerry 被拦截后的「仍要打开」按钮](docs/readme-images/macos-open-anyway.png)

## 本地数据与凭据

服务器列表、同步任务和操作记录存放在本地 SQLite 数据库。TermFerry 记录已有私钥的路径，工具生成的私钥放在数据目录的 `keys/` 中。保存的 SSH 登录密码、代理密码、Codex 安装 API Key、AI 模型 API Key 和团队身份存放在应用数据目录的 `credentials.db` 中。数据库连接密码存放在同目录的 `skmanager.db` 中。凭据使用 AES-256-GCM 加密。解密密钥保存在同目录的 `credentials.key`，整目录备份时需要一同保留。旧版本的本地明文凭据在启动时升级为密文。升级后首次读取旧凭据时会从系统凭据库导入，原条目留作旧版回退。首次信任主机后，后续连接会校验已保存的 SSH 主机指纹。

换电脑时，在「设置 → 配置备份与迁移」导出 JSON。服务器配置包含登录方式、超时、心跳、默认路径、初始化脚本、跳板机顺序和代理设置。选择加密备份还会迁移主机备注、登录密码、代理凭据和数据库密码。私钥及 API 密钥需另行配置。明文备份也包含初始化脚本，请勿在脚本中放置敏感信息。导入前请核对脚本，它们会在新建终端时执行。可按类别合并或替换服务器、分组、收藏目录、快捷命令和同步任务。跨平台迁移后，请按提示重新选择本机目录。

| 平台 | 默认数据目录 |
| --- | --- |
| macOS | `~/Library/Application Support/ServerKeyManager/` |
| Windows | `%APPDATA%\ServerKeyManager\` |
| Linux | `$XDG_DATA_HOME/ServerKeyManager/` 或 `~/.local/share/ServerKeyManager/` |

应用沿用原来的目录名。备份时退出应用，再复制数据目录。可用 `SKM_DATA_DIR` 指定其他位置。

## 开发、测试与发布

使用 Go 1.26、Wails v2、React、TypeScript 和 SQLite。macOS 构建需安装 Xcode Command Line Tools。

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.13.0
export PATH="$(go env GOPATH)/bin:$PATH"
mkdir -p frontend/dist
touch frontend/dist/.gitkeep
wails dev
```

也可以在项目根目录使用调试脚本。

```bash
./scripts/dev.sh       # 桌面调试，打开 TermFerry 窗口
./scripts/dev.sh web   # 网页调试，在浏览器中访问 http://localhost:34115
```

前端构建使用 Node.js 22。运行 `go test ./internal/...` 执行常规测试，运行 `bash scripts/build-macos.sh` 生成 macOS 通用 DMG。

发布时更新 `wails.json` 的 `info.productVersion`，将升级日志中 `Unreleased` 的条目移入新版本小节，标题格式为 `## [vX.Y.Z] - YYYY-MM-DD`，并保留空的 `Unreleased` 小节。把发布改动提交到 `main` 后运行 `./scripts/release.sh`（需安装 `jq`）。脚本校验版本和升级日志，然后将提交和版本标签一起推送到 `origin`。加上 `--dry-run` 可预演推送。GitHub Actions 会构建 macOS、Windows 和 Linux 安装包，并将该版本的升级日志附在 Release 中。 [升级日志](CHANGELOG.md) · [发布工作流](.github/workflows/release.yml)

更新器默认从 GitHub Pages 读取 `latest.json`，从 GitHub Releases 下载安装包并校验 SHA-256。首次上线时，在仓库的「Settings → Pages → Build and deployment」中选择「GitHub Actions」。更新清单工作流合入默认分支后，可手动运行一次「Publish update manifest」，为现有正式版生成清单。后续发布成功时会自动刷新。 [更新清单工作流](.github/workflows/update-manifest.yml)

DuckDB 和 ClickHouse 的组件在首次测试或打开连接时从对应版本的 GitHub Release 下载，校验 SHA-256 后保存在应用数据目录。已准备的组件可离线复用。

### 官网与下载

TermFerry 官网提供功能介绍和各平台安装包。官网同步容器定时从 GitHub 获取最新稳定版的 7 个安装包，校验大小和 SHA-256 后发布清单。 [TermFerry 官网](https://termferry.szxinjin.cn/)

新构建的 macOS 和 Windows 客户端从 GitHub Pages 确认版本、安装包大小和 SHA-256，再从官网和 GitHub 并行下载，使用先下载完成且通过同一份校验的安装包。检查更新时需要访问 GitHub Pages。已经发布的旧客户端需先升级到支持双线路的版本。Linux 用户可以在官网下载 .deb 或 .rpm 包。发行工作流支持使用仓库 Actions Variable TERMFERRY_UPDATE_MIRROR_URL 覆盖默认官网地址。

### 服务器端容器指标

采集器将指标写入服务器的 `termferry-container-metrics` 卷。桌面应用通过已有 SSH 连接读取历史。

「Publish container collector」将同一个多架构镜像发布到腾讯云、GitHub Container Registry（GHCR）和 Docker Hub。部署时按腾讯云 → GHCR → Docker Hub 的顺序尝试已配置的仓库。供用户下载的仓库需允许公开拉取。删除或重建采集容器时保留同名数据卷，即可继续读取之前的历史和设置。可用 `docker stop termferry-collector` 暂停服务器采集，部署入口可以重新启动它。

GHCR 使用 GitHub Actions 自带的令牌发布。首次发布后，在 GHCR 包设置中将其设为公开。要启用腾讯云和 Docker Hub，在 GitHub Actions 的仓库变量中设置 `COLLECTOR_DOCKERHUB_IMAGE`（`docker.io/jaydenluo/termferry-collector`）和 `COLLECTOR_TENCENT_IMAGE`（`ccr.ccs.tencentyun.com/jayden/termferry-collector`）。填入完整仓库地址即可，工作流会发布 `:latest` 和 `:v1` 标签，客户端安装时拉取 `:latest`。把发布凭据保存在 Actions Secrets 中，使用 `DOCKERHUB_USERNAME`、`DOCKERHUB_TOKEN`、`TENCENT_REGISTRY_USERNAME` 和 `TENCENT_REGISTRY_PASSWORD`。
