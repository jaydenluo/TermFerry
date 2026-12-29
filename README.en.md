# TermFerry

[中文](README.md) · English

> [!IMPORTANT]
> **👋 Join the TermFerry QQ group: 1106556007**
>
> The group is open for TermFerry support, feature ideas, business and project cooperation, collaborative development, SSH, Linux, Docker, server operations, and casual conversation.

> [!TIP]
> **🤝 Sponsor · [TokenFLS GPT API Gateway](https://www.tokenfls.com/register?aff=6C336V8Y23QX)**
>
> **Code with AI for less, with consistent model quality and reliable API access.**
>
> TokenFLS offers limited developer registrations and focuses on API stability. **¥1 CNY buys $1 USD in credits**. Low model pricing multipliers help stretch your development budget.
>
> [Explore models and pricing at TokenFLS →](https://www.tokenfls.com/register?aff=6C336V8Y23QX)

**TermFerry is a desktop SSH client for Windows, macOS, and Linux. It combines tabbed terminals, SFTP file management, rsync folder sync, and Docker container monitoring.** Use it to move servers from password to key-based login and manage access for individual SSH users.

Use recent connections and session tabs to move between servers while checking logs, editing configuration, or deploying files. For one-off transfers, use the SFTP file tree in the workspace. For recurring deployments or backups, save a folder sync task and review what has changed before each run.

[Download the latest stable version](https://termferry.szxinjin.cn/#download) · [GitHub Releases and older versions](https://github.com/jaydenluo/TermFerry/releases) · [Changelog](CHANGELOG.md)

## Main features

The application screenshots show TermFerry v1.1.4 with demo servers, files, and metrics.

### Switch from password to SSH key login and manage per-user access

1. Create or import a key in **Keys**. In **Servers**, click the host's security status to open **User keys**.
2. Click **Set up SSH key login**, select a key, and enter the server login password if prompted. TermFerry installs the public key for the current login account and verifies that key-based login works.
3. After verification, click **Disable password login** if you want to turn off password authentication on the server. This requires root access or non-interactive sudo. TermFerry verifies key-only access before and after updating the SSH configuration and attempts to restore the configuration if the change fails.

![Setting up SSH key login for the current account](docs/readme-images/en/ssh-key-setup.png)

From the same page, create a standard user, add a new user to the server’s administrator group, or register an existing user. Select an account and click **Bind key** to set allowed source IP addresses or CIDR ranges, disable SSH forwarding, or prevent interactive terminal allocation for that public key. Each account can have multiple keys with individual restrictions. You can verify or revoke key authorizations as needed.

![Binding a public key to the release account with source, forwarding, and terminal restrictions](docs/readme-images/en/ssh-key-access.png)

### Recent connections and multi-server SSH sessions

The home screen shows up to 24 recently connected servers. Each open server retains its terminal and editor tabs as you switch. Open multiple interactive terminals, search terminal output, and reconnect after a disconnect. Connections can use multiple SSH jump hosts and an HTTP CONNECT, HTTPS CONNECT, or SOCKS5 proxy with optional username and password authentication.

![Recent connections with four demo servers ready to open](docs/readme-images/en/recent-connections.png)

![SSH workspace with server tabs, a remote file tree, and an interactive terminal](docs/readme-images/en/ssh-workspace.png)

### SFTP transfers and remote editing

Browse, filter, and bookmark remote folders. Upload or download files and folders and track their progress in the transfer queue. The context menu provides actions for creating, renaming, copying, deleting, and changing permissions. Edit remote text files in the workspace. Saving creates a `.bak` backup of the original file.

![SFTP file tree and file actions menu](docs/readme-images/en/sftp-files.png)

#### Remote image preview

Click an image in the SFTP file tree to preview it in a workspace tab. Use the side arrows to browse images in the same folder, the bottom toolbar to zoom or fit the image to the window, and drag the image to inspect details. Supported formats include PNG, JPEG, GIF, WebP, SVG, BMP, ICO, and AVIF, with a 20 MiB limit per image.

![Remote image preview with folder navigation arrows and zoom controls](docs/readme-images/en/remote-image-preview.png)

### Paste with TermFerry in your file manager

Copy local files or folders as usual, then right-click the destination. No sync task or open TermFerry window is required.

- **Windows** The installer registers **Paste with TermFerry** on folders and folder backgrounds. On Windows 11, look under **Show more options**. For portable builds, enable it in **Settings → System integration**. Re-enable it if you move the executable.
- **macOS** Move the app to Applications and launch it once. In Finder, right-click the **destination folder itself** and choose **使用 TermFerry 粘贴** under Quick Actions or Services. Disable the action in **Settings → System integration** before removing the app.

TermFerry selects concurrency and block sizes automatically. Paste operations run in order. Pause, resume, or cancel a copy. Completed files stay in place. Failures remain visible for retry. By default, fast copies finish silently. System integration settings also let you keep the window open or verify file contents.

Folders merge without deleting unrelated files. For existing files, replace, replace only if newer, or skip. You can apply a decision to all remaining conflicts. This copies regular files and folders, preserves sources, and leaves system paste shortcuts unchanged. Symbolic links and special files are skipped and reported.

### Folder comparison, mirroring, and two-way sync

Choose a local folder or browse a saved server for each endpoint. Save a one-way task for deployments and backups, or use two-way sync to propagate changes from both folders. Leave the task name blank to generate it from the selected folders.

Compare the folders to see planned changes, file sizes, and modification times before choosing what to apply. In one-way sync, overwriting a destination file with a newer or equal timestamp requires confirmation. Two-way sync uses the last matching file contents as a baseline. If a file differs on first comparison or both sides change it differently, choose the left version, the right version, or skip the file. Confirm deletions separately. You can run a fresh comparison to retry unfinished items.

![Two-way sync preview with file sizes, modification times, and conflict resolution options](docs/readme-images/en/sync-preview.png)

| Setting | Behavior |
| --- | --- |
| Incremental update | Copy missing files and update files that are newer at the source. Keep files that exist only at the destination. |
| File mirror | Replace files that differ. Select destination-only files in the preview to delete them. |
| Two-way sync | Propagate changes in both directions and resolve file conflicts individually. |
| Include and exclude | Enter one case-sensitive pattern per line. Patterns match paths relative to each root, using `/` as the separator. An empty include list allows all files. Exclusions take priority. Examples include `.git/**` and `**/*.log`. |
| Sync empty folders | Preview eligible empty folders and create missing ones at the destination. |

![Sync task editor with folders, direction, strategy, transport, and filters](docs/readme-images/en/sync-settings.png)

#### Transfer methods

- **Accelerated SFTP** suits everyday sync. It pipelines writes for large files and transfers multiple small files in parallel. For two remote hosts, the desktop client relays the data.
- **rsync delta transfer** reuses matching blocks when a destination file already exists. It requires a local endpoint and rsync 3.x on both sides, and reuses TermFerry's authenticated SSH connection for remote transfers. TermFerry can check for rsync and help install it.
- **Direct server transfer (rsync)** sends files from one remote host directly to another for one-way sync. Both hosts need rsync 3.x, and the source must be able to log in to the destination using an SSH key.

### Remote Codex CLI and Docker setup

Open **Install Codex** in the workspace to install Codex CLI with the official script or npm, configure the API URL and key, and optionally specify a model. On a host with Codex installed, you can update the API key, check and repair the command, or apply and undo the terminal copy patch.

Use **Install Docker** to check Docker Engine and Compose, install them on the remote Linux host, and edit Docker Hub registry mirrors. Applying mirror changes restarts Docker and can briefly interrupt running containers.

### Docker container logs and resource trends

Open **View containers** in the workspace to see images, status, ports, logs, and live CPU and memory usage. Filter by Compose project or sort by resource usage. The page follows the selected server tab.

![Docker container list with status, port mappings, and live resource metrics](docs/readme-images/en/docker-containers.png)

Install the server-side collector from **Resource trends** to compare CPU, memory, CPU throttling, OOM kills, and optional disk I/O across containers. Sampling defaults to every 60 seconds with 60 days of history. Both settings are adjustable. The collector runs in Docker on a Linux host with cgroup v2 and keeps sampling after the desktop app closes. The SSH user needs permission to run Docker commands.

![Resource trends comparing CPU, memory, and other metrics across containers](docs/readme-images/en/docker-resource-trends.png)

### Server and SSH key management

Filter servers by group and review latency, authentication status, and recent check results. Run health checks or provision key-based login in batches, and export OpenSSH configuration. Create or import SSH keys, inspect their server associations, and test login. Key rotation verifies the new key before removing the old public key.

![Server list with groups, authentication status, latency, and batch actions](docs/readme-images/en/servers.png)

![SSH key manager showing fingerprints and key usage controls](docs/readme-images/en/ssh-keys.png)

## Install and get started

1. Download the latest stable package for your operating system and processor architecture from the official site. Older versions are available on GitHub Releases. [Official download](https://termferry.szxinjin.cn/#download) · [GitHub Releases](https://github.com/jaydenluo/TermFerry/releases)
   - **macOS** Open the universal DMG, drag TermFerry into Applications, and launch it from there. If macOS blocks the first launch, follow the steps below.
   - **Windows x64** Run `setup.exe` or launch `portable.exe` directly. TermFerry uses Microsoft Edge WebView2, and the installer can guide you through installing the runtime.
   - **Linux x86-64 / ARM64** On Ubuntu 22.04 or later and Debian 12 or later, download the `.deb` and run `sudo apt install ./TermFerry-*.deb`. On Fedora, download the `.rpm` and run `sudo dnf install ./TermFerry-*.rpm`. Launch TermFerry from the applications menu. To upgrade, download and install the new package through your package manager.
2. Add a host address, port, and login account in **Servers**, then select SSH key or password authentication. Verify the server fingerprint on first connection.
3. Open the remote workspace to use the terminal and file tree. To sync folders, create a task in **File sync**, compare both sides, and apply the selected changes.

### Allow TermFerry to open on macOS

The macOS package on GitHub uses ad-hoc signing. If macOS says it cannot verify TermFerry on first launch, follow these steps.

1. Dismiss the alert, open **System Settings → Privacy & Security**, and scroll to **Security**.
2. Find the message that TermFerry was blocked and click **Open Anyway**.
3. Confirm in the next dialog and authenticate if prompted.

![Open Anyway button for TermFerry in macOS Privacy & Security, shown in Chinese](docs/readme-images/macos-open-anyway.png)

## Local data and credentials

Server records, sync tasks, and activity logs are stored in a local SQLite database. TermFerry keeps the paths to existing private keys and stores generated private keys in the data directory under `keys/`. If you choose to remember a password, TermFerry uses your operating system's credential store. Subsequent connections check the SSH host fingerprint saved when you first trusted the server.

| Platform | Default data directory |
| --- | --- |
| macOS | `~/Library/Application Support/ServerKeyManager/` |
| Windows | `%APPDATA%\ServerKeyManager\` |
| Linux | `$XDG_DATA_HOME/ServerKeyManager/` or `~/.local/share/ServerKeyManager/` |

TermFerry retains the original data directory name. Quit the app before copying the directory for a backup. Set `SKM_DATA_DIR` to use a different location.

To move to another computer, open **Settings → Configuration backup and migration**. Server backups include authentication settings, timeouts, heartbeats, default paths, startup scripts, ordered jump hosts, and proxy settings. Encrypted backups also include server notes, login passwords, proxy credentials, and database passwords. Configure private keys and API keys separately. Plain JSON includes startup scripts, so keep secrets out of them. Review scripts before importing as they run when a terminal opens. Choose which servers, groups, bookmarks, command shortcuts, and sync tasks to merge or replace by category. After moving between platforms, choose new local folders when prompted.

## Develop, test, and release

TermFerry uses Go 1.26, Wails v2, React, TypeScript, and SQLite. Building on macOS requires Xcode Command Line Tools.

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.13.0
export PATH="$(go env GOPATH)/bin:$PATH"
mkdir -p frontend/dist
touch frontend/dist/.gitkeep
wails dev
```

From the project root, you can also use the development script.

```bash
./scripts/dev.sh       # Desktop mode opens the TermFerry window
./scripts/dev.sh web   # Web mode is available at http://localhost:34115
```

The frontend builds with Node.js 22. Run `go test ./internal/...` for the regular test suite and `bash scripts/build-macos.sh` to build the universal macOS DMG.

To release a version, update `info.productVersion` in `wails.json`. Move the relevant changelog entries into a section titled `## [vX.Y.Z] - YYYY-MM-DD` and keep an empty `Unreleased` section. Commit the release changes to `main`, then run `./scripts/release.sh` with `jq` installed. The script validates the version and changelog and pushes the commit and matching tag to `origin` together. Pass `--dry-run` to preview the push. GitHub Actions builds the macOS, Windows, and Linux packages and attaches the version's changelog to the release. [Changelog](CHANGELOG.md) · [Release workflow](.github/workflows/release.yml)

The updater reads `latest.json` from GitHub Pages to verify the version, file size, and SHA-256 of a release. The desktop updater downloads from the official website and GitHub and uses the first package that completes and passes these checks. For the initial rollout, choose GitHub Actions under Settings → Pages → Build and deployment. Once the manifest workflow is on the default branch, run Publish update manifest to generate the manifest for the current stable release. Subsequent successful releases refresh the manifest automatically. [Update manifest workflow](.github/workflows/update-manifest.yml)

### Server-side container metrics

The collector stores metrics in the server's `termferry-container-metrics` Docker volume. The desktop app reads the history over SSH.

The Publish container collector workflow publishes the same multi-architecture image to Tencent Cloud, GitHub Container Registry (GHCR), and Docker Hub. Deployment tries the configured repositories in that order. Enable public pulls for each repository you distribute to users. Keep the named Docker volume when recreating the collector to retain its history and settings. Use `docker stop termferry-collector` to pause server-side collection and the deployment control to start it again.

GHCR uses the built-in GitHub Actions token. Set its package visibility to public after the first publish. To enable Tencent Cloud and Docker Hub, set the GitHub Actions repository variables `COLLECTOR_DOCKERHUB_IMAGE` (`docker.io/jaydenluo/termferry-collector`) and `COLLECTOR_TENCENT_IMAGE` (`ccr.ccs.tencentyun.com/jayden/termferry-collector`). The workflow publishes both `:latest` and `:v1`. The client pulls `:latest` during installation. Store the publishing credentials in Actions Secrets as `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`, `TENCENT_REGISTRY_USERNAME`, and `TENCENT_REGISTRY_PASSWORD`.
