# TermFerry

桌面 SSH 终端，支持多服务器会话切换、SFTP 文件传输和 SSH 密钥管理。

输入 IP 和密码，剩下的交给它：创建密钥、上传公钥、验证登录、记住对应关系，  
并持续检查每台服务器还能不能登录。



./scripts/dev.sh                    # 干净日志启动（推荐）

DEV_VERBOSE=1 ./scripts/dev.sh      # 需要排查问题时，看完整调试日志

---

## 技术选型

| 层    | 选型                               | 理由                                                       |
| ---- | -------------------------------- | -------------------------------------------------------- |
| 桌面框架 | **Wails v2**（Go + 系统 WebView）    | 打包成 13MB 原生 `.app`；后端直接是 Go，无需跨语言桥接                      |
| 后端   | **Go 1.23+**                     | `golang.org/x/crypto/ssh` 是最成熟的 Go SSH 客户端；单静态二进制，跨平台零依赖 |
| 数据库  | **SQLite**（`modernc.org/sqlite`） | 纯 Go 实现，无需 CGO，交叉编译无障碍；单文件易备份迁移                          |
| 前端   | **React + TypeScript + Vite**    | 组件化状态管理，日志流/批量队列等复杂交互维护成本低                               |
| 凭据存储 | **系统钥匙串**（`go-keyring`）          | macOS Keychain / Windows 凭据管理器 / Linux SecretService     |
| 定时任务 | **robfig/cron**                  | 标准 5 段 cron 表达式                                          |

---

## 核心特性

### 远程工作台（双击服务器即连接）

在服务器列表里**双击**任意一台机器，直接进入远程工作台：

- **左侧远程文件树**：SFTP 浏览目录，按需懒加载展开，支持目录过滤与快捷跳转
- **右侧标签区**：打开的文件用 CodeMirror 6 编辑（JSON / JS / YAML 语法高亮，Cmd/Ctrl+S 保存，
  保存前自动把原文件备份为 `.bak`）；标签页可开多个交互式终端
- **交互式终端**：xterm.js + SSH PTY，能跑 `vim`、`top` 这类需要 TTY 的程序，
  窗口尺寸变化会同步给远端（相当于发 SIGWINCH）
- **底部命令面板**：执行单条远程命令并查看输出

连接凭据按顺序尝试：已绑定的主密钥 → 系统钥匙串里的密码。
前端与后端之间的终端数据走本地 WebSocket（`127.0.0.1` 随机端口），
不走 Wails 事件——事件是单向的，不适合高频字节流。

### 开通密钥登录（9 步流水线）

```
1. 上传公钥到 ~/.ssh/authorized_keys
2. 修正 ~/.ssh (700) 与家目录权限
3. 确保 sshd 开启公钥认证 (PubkeyAuthentication yes)
4. sshd -t 校验配置语法
5. reload sshd（不是 restart，避免踢掉当前会话）
6. 纯密钥登录验证 ← 此时密码仍开着，先证明密钥可用
7. 关闭密码登录 ← 仅在第 6 步成功后执行
8. 关闭后再次纯密钥验证 ← 确认没把自己锁在外面
9. 探测最终密码登录状态
```

任一步失败都会**自动回滚配置**并 reload，服务端恢复到操作前状态。

### 三条不可妥协的安全底线

1. **纯密钥验证绝不回落密码**  
   `KeyOnly` 模式下客户端只提供 publickey 认证方法。  
   若私钥不可用，验证会**立即失败**而不是偷偷用密码蒙混过关——  
   否则"关闭密码登录"的验证结论毫无意义。
2. **先证明密钥可用，再动密码**  
   关闭密码登录前必须已通过第 6 步的纯密钥验证。  
   关闭后再验证一次，失败立即回滚。
3. **配置改动前必备份，失败必回滚**  
   远端配置备份写入 `/var/backups/skmanager/`，  
   回滚时把备份内容写回并 reload。

### sshd_config 的 first-match-wins

OpenSSH 的规则是**同一关键字第一次出现的值生效**，后面的被忽略。  
这意味着「在文件末尾追加 `PasswordAuthentication no`」通常**根本不会生效**——  
如果文件前面已经有 `PasswordAuthentication yes`，或者 `Include` 指令在前。

本工具的做法：

- 解析主配置 + 全部 `Include` 文件，按 OpenSSH 语义求出真正生效的值
- 定位**决定生效值的那一行**，**原地修改**它（保留注释与格式）
- 关键字完全缺失时，插入到主配置**第一个 Include 之前**——这样它才最早生效
- `Match` 块内的赋值单独隔离，不参与全局默认值比较
- 同时处理 `KbdInteractiveAuthentication` / `ChallengeResponseAuthentication`，  
  因为在多数发行版上只关 `PasswordAuthentication` 并不足以真正关闭密码登录

### 换钥遵循「先加后减」

```
写入新公钥 → 用新私钥验证登录成功 → 才移除旧公钥 → 再次验证
```

新密钥验证失败时旧公钥原样保留，机器始终可用。  
删除旧公钥按**公钥指纹**精确定位，不会误伤用户手工添加的其他公钥。

---

## 数据与安全

| 项目    | 策略                                 |
| ----- | ---------------------------------- |
| 私钥    | **只记录路径**，不复制、不外传、不写入数据库           |
| 带口令私钥 | 通过 `ssh-agent` 解锁（`SSH_AUTH_SOCK`） |
| 服务器密码 | 默认**只用一次即弃**，绝不落盘                  |
| 记住密码  | 仅在用户明确勾选时存入**系统钥匙串**               |
| 数据库   | 本地 SQLite 单文件，可直接复制备份/迁移           |
| 主机密钥  | 首次连接 TOFU 记录指纹，后续严格比对（防中间人）        |

### 数据目录

TermFerry 沿用原来的数据目录、数据库文件名和系统钥匙串条目。

- macOS：`~/Library/Application Support/ServerKeyManager/`
- Linux：`$XDG_DATA_HOME/ServerKeyManager/` 或 `~/.local/share/ServerKeyManager/`
- Windows：`%APPDATA%\ServerKeyManager\`

```
ServerKeyManager/
├── skmanager.db       # 台账数据
└── keys/              # 本工具生成的私钥（0600）
```

可用环境变量 `SKM_DATA_DIR` 覆盖数据目录。

---

## 安装与使用

从 [GitHub Releases](https://github.com/jaydenluo/TermFerry/releases/latest) 下载对应平台的版本。每版的改动记录在 [升级日志](CHANGELOG.md)。

- macOS（Apple Silicon / Intel）下载 `macOS-universal.dmg`，打开后把 TermFerry 拖到「应用程序」。
- Windows x64 下载 `Windows-x64-setup.exe` 安装，也可以下载 `Windows-x64-portable.exe` 直接运行。应用使用 Microsoft Edge WebView2，安装包可以在缺少运行时的时候引导安装。

首次打开若提示「无法验证开发者」，两种处理方式：

- 右键点击应用 → 选择「打开」→ 再点「打开」（一次即可）
- 或到「系统设置 → 隐私与安全性」点击「仍要打开」

> 这是因为当前使用的是 ad-hoc 签名。若要分发给其他人且不想让对方看到提示，  
> 需购买 Apple Developer 证书（$99/年）做正式签名 + Apple 公证（notarization），  
> 详见下方「分发给他人」。

### 系统要求

- macOS 10.13 或更高（Apple Silicon 与 Intel 通用，universal 二进制）
- Windows x64，需 Microsoft Edge WebView2 运行时
- 目标服务器需可从本机访问 SSH

### 窗口拖动

macOS 上可按住窗口顶部的空白标题栏拖动窗口。

> 实现说明：使用 Wails 内置的 `--wails-draggable: drag` CSS 标记，  
> 由原生层调用 `performWindowDragWithEvent:` 完成拖动。  
> 注意 WKWebView 不支持 Chromium 的 `-webkit-app-region: drag`，该方案在 macOS 上无效。

### 数据位置

- macOS：`~/Library/Application Support/ServerKeyManager/`
- Linux：`$XDG_DATA_HOME/ServerKeyManager/` 或 `~/.local/share/ServerKeyManager/`
- Windows：`%APPDATA%\ServerKeyManager\`

```
ServerKeyManager/
├── skmanager.db       # 台账数据
└── keys/              # 本工具生成的私钥（0600）
```

可用环境变量 `SKM_DATA_DIR` 覆盖数据目录。

---

## 构建

```bash
# 依赖：Go 1.26、Node.js 22、Xcode Command Line Tools（macOS）
go install github.com/wailsapp/wails/v2/cmd/wails@v2.10.1
export PATH="$(go env GOPATH)/bin:$PATH"

# 一键构建发行包（universal 二进制 + ad-hoc 签名 + DMG）
./scripts/build-macos.sh
# 产物：dist/TermFerry.app、dist/TermFerry.dmg

# 全新检出时为 Go 的前端嵌入目录创建占位文件，再启动开发模式
mkdir -p frontend/dist
touch frontend/dist/.gitkeep
wails dev
```

### 发布新版本

修改 `wails.json` 中的 `info.productVersion`。将升级日志中 `Unreleased` 下的条目移到新版本标题下，标题格式为 `## [vX.Y.Z] - YYYY-MM-DD`，并保留空的 `Unreleased` 小节。提交并推送这两个文件后，创建同版本的标签，例如：

```bash
git tag -a v1.0.1 -m "TermFerry v1.0.1"
git push origin v1.0.1
```

GitHub Actions 会打包 macOS 和 Windows。两个平台的文件就绪后，工作流会把安装包及对应版本的升级日志发布到 GitHub Releases。

### 分发给他人

当前为 ad-hoc 签名，对方首次打开需手动放行。要做到「双击即开、无任何提示」：

1. 注册 Apple Developer Program（$99/年）
2. 用 Developer ID Application 证书签名：
   ```bash
   codesign --force --deep --options runtime \
     --sign "Developer ID Application: YOUR NAME (TEAMID)" \
     TermFerry.app
   ```
3. 提交 Apple 公证（notarization）：
   ```bash
   xcrun notarytool submit TermFerry.dmg \
     --keychain-profile "AC_NOTARY" --wait
   xcrun stapler staple TermFerry.dmg
   ```

未做公证的应用会被 Gatekeeper 拦截，这是 macOS 的安全机制，不是应用缺陷。

---

## 测试

```bash
# 单元测试：sshd_config 解析与编辑语义
go test ./internal/...

# 端到端测试：需要真实 OpenSSH 服务器
docker build -t skm-testssh:latest tests/fixtures/
docker run -d --name skm-ssh1 -p 2222:22 skm-testssh:latest
go test -tags e2e ./internal/e2e/ -v
```

端到端测试覆盖：完整托管流程、关闭密码登录、纯密钥验证不回落密码、  
换钥先加后减、删除精确性、告警持续触发、配置回滚、完整业务流。

---

## 明确不做

- 不做堡垒机、不做会话录像与命令审计
- 不代理、不转发流量，只管「配置和记录」
- 不负责密码定期轮换策略的具体执行（只做提醒）
