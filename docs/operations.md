# 高级使用与维护

[返回使用说明](../README.md) · [构建与测试](development.md)

本文说明命令行参数、恢复策略和文件管理。日常操作可以直接使用 `./install.sh` 的菜单；下面的命令均在安装器目录执行，路径占位符需要替换为本机实际值。

- [下载源与代理](#下载源与代理)
- [Codex 与 IDE 的网络代理](#codex-与-ide-的网络代理)
- [code-server 的微软官方插件源](#code-server-的微软官方插件源)
- [工作方式](#工作方式)
- [崩溃后的自动恢复](#崩溃后的自动恢复)
- [安装与维护](#安装与维护)
- [可选组件与外部环境](#可选组件与外部环境)
- [文件位置](#文件位置)
- [备份与清理](#备份与清理)

## 下载源与代理

首次确认安装、组件安装或需要下载的更新前，向导要求选择网络设置；也可在“部署管理 → 下载设置”修改。本次界面会话内复用已选设置，不写入全局 npm/Conda 配置或后台服务环境。

| 下载项 | 国内镜像预填值 |
|---|---|
| npm（Codex 原生包、CodexApp） | `https://repo.huaweicloud.com/repository/npm` |
| Node 安装包 | `https://repo.huaweicloud.com/nodejs` |
| Miniconda 安装包 | `https://mirrors.ustc.edu.cn/anaconda/miniconda` |

默认优先采用实测可用的华为云源。2026-10-13 检查时，测试到的华为 Miniconda 地址返回 HTML 网页而非安装脚本，因此 Miniconda 采用中科大；可手动改为同样验证过 x64/ARM64 安装包的北外源 `https://mirrors.bfsu.edu.cn/anaconda/miniconda`。这里配置的是安装包镜像，不是 Conda 软件包 channel。下载结果会检查脚本头，网页响应不会交给 shell 执行。

选择镜像后可逐项修改预填地址。Codex 镜像安装读取固定版本的原生架构包并校验 SHA512，核心仍不需要 Node/npm。镜像选择不会替换 IDE 插件库；code-server 的微软官方插件源是独立的可选组件。代理独立选择“不使用”“输入代理地址”或“继承当前环境”，支持 HTTP(S) 和 SOCKS5；预览与日志不会显示代理密码。

```bash
./codex-bg install --extension-root /path/extensions --mirrors --no-proxy
./codex-bg component install node --path managed --node-mirror https://repo.huaweicloud.com/nodejs
./codex-bg component install miniconda --path managed --proxy http://192.168.5.100:7890
```

CLI 默认使用官方源并沿用代理环境；修改仍需确认或显式 `--yes`。这些选项控制安装包下载与安装子进程，不修改日后的 apt、Conda channel 或其他用户软件配置。

## Codex 与 IDE 的网络代理

安装向导提供默认不选的 **Codex 网络代理**。已有部署可在 **部署管理 → Codex 网络代理** 中查看、设置或恢复。它控制 Codex 日常运行及所选 IDE 扩展的网络访问，与上面的下载设置独立；配置下载代理不会顺便开启此功能。

确认后同步设置两个位置：

| 文件 | 修改的字段 |
|---|---|
| 后台使用的 `CODEX_HOME/.env`，默认 `~/.codex/.env` | `HTTP_PROXY`、`HTTPS_PROXY`、`ALL_PROXY` 及小写形式；`NO_PROXY` / `no_proxy` 保留已有绕过地址并加入本地回环地址 |
| 所选 IDE 的 `settings.json` | `http.proxy`、`http.proxySupport: "override"`、`http.fetchAdditionalSupport: true` |

代理地址支持 `http://` 和 `https://`，例如 `http://192.168.5.100:7890`。预览会列出绝对路径并隐藏代理凭据。这里配置的 IDE HTTP 代理会影响同一 IDE 中遵循该设置的其他扩展，**不是只针对 Codex 插件**；它不改变 Codex 的模型、认证或审批设置。

默认设置位置依部署方式不同，程序只从选择的插件目录匹配目标，不会批量改写所有已发现的 IDE：

| 部署方式 | 常见设置文件 |
|---|---|
| code-server | `~/.local/share/code-server/User/settings.json` |
| Linux 本地 VS Code | `~/.config/Code/User/settings.json` |
| VS Code Remote SSH | `~/.vscode-server/data/Machine/settings.json` |
| VS Code Insiders Remote SSH | `~/.vscode-server-insiders/data/Machine/settings.json` |

如果使用自定义 `--user-data-dir`、远端数据目录或其他未识别布局，请在预览中核对实际位置并通过 `--ide-settings` 指定绝对路径。Remote SSH 应修改目标远端的 Machine 设置，不应填写用于连接其他主机的本地 VS Code 用户设置。多个 IDE 需要分别明确选择。

```bash
# 安装时配置；省略 --codex-proxy 则不改代理
./codex-bg install --extension-root "$HOME/.local/share/code-server/extensions" \
  --codex-proxy http://192.168.5.100:7890 --dry-run

# 已有部署：只读查看，或预览/确认修改
./codex-bg proxy-config show
./codex-bg proxy-config set --codex-proxy http://192.168.5.100:7890 --dry-run
./codex-bg proxy-config set --codex-proxy http://192.168.5.100:7890

# 自定义 IDE 路径；多个路径可重复 --ide-settings
./codex-bg proxy-config set --codex-proxy http://192.168.5.100:7890 \
  --ide-settings /absolute/ide/User/settings.json

# 恢复首次由本工具修改前的代理字段
./codex-bg proxy-config restore --dry-run
./codex-bg proxy-config restore
```

这些命令要求核心使用当前目录布局；Go 4.x 的旧布局请先执行「部署管理 → 更新核心」，无需卸载。修改不会自动重启后台或 IDE：保存后等待任务空闲，在服务菜单重启后台，再重新加载目标 IDE。工具为新启动的 Codex 进程读取已登记的 `.env` 代理字段，覆盖继承的旧代理值；已有进程继续使用启动时的环境。IDE 工作区设置或其他更高优先级配置仍可能影响实际行为，应以目标进程的联网结果确认。工具不发送真实模型请求来验证代理。

程序按字段修改 `.env` 和 JSONC，保留无关配置和注释，先在 `installer-data/backups/` 保存恢复资料，再执行修改。核心卸载会先恢复由本工具设置的代理字段；字段已被其他程序更改、或恢复原件缺失时停止卸载并保留服务，应先核对冲突。删除安装器或 `installer-data/` 不改变当前生效的代理，但会失去原配置备份，不能保证自动恢复。未完成修改的完整事务也保存在安装器资料内；资料仍在时可用 `./codex-bg recover` 恢复。

回滚核心前，先执行 `./codex-bg proxy-config restore` 恢复代理配置，再按需回滚；避免旧管理程序无法处理当前代理记录。

代理文件的 UID、GID 和权限会随备份记录。文件属于补充组时直接保留；如 `coder:root`、可读的 root 所有文件或可遍历但不可写的父目录，预览会说明需要 `sudo`。确认后只对登记的临时文件和目标路径执行必要操作，保留原归属，不递归调整目录权限。没有免密或缓存授权时，先执行 `sudo -v` 后重试，不要以 root 运行整个安装器。失败回滚恢复事务前的内容与归属；正常恢复代理字段保留用户当前的其他配置和权限。

已有文件的 POSIX ACL 一并保存和恢复。运行用户不可读的配置、只读挂载、特殊权限、硬链接及无法原样保留的权限信息会明确报告；这类情况不会自动放宽权限。权限恢复所需备份和安装器临时操作记录都在 `installer-data/`；删除后不能凭空恢复原有权限信息。

## code-server 的微软官方插件源

在安装向导的“可选组件”，或“部署管理 → 可选组件”中选择“微软官方插件源 (marketplace)”。仅在容器内识别到 code-server 的安装目录时显示，默认不选。此选项把该 code-server 的整个插件库从 Open VSX 切换到微软官方 Marketplace，供用户在 IDE 中搜索、安装和更新插件；安装器不再单独下载或导入 Codex 插件，原 `extension install` 命令与 `--extension-source` 参数已移除。

```bash
./codex-bg component install marketplace --dry-run
./codex-bg component install marketplace
./codex-bg component repair marketplace    # 校验；原插件源被镜像重置时重新应用
./codex-bg component uninstall marketplace # 恢复原插件源，或解除复用记录
# 与核心一起选择
./codex-bg install --extension-root "$HOME/.local/share/code-server/extensions" --component marketplace
```

安装器备份 code-server 自身的 `lib/vscode/product.json`，只修改顶层的 `extensionsGallery`。使用内置 Open VSX 的版本可能省略此字段，启用时自动添加，卸载时移除。原有插件源配置会在卸载时恢复，同时保留 code-server 更新过的其他字段。搜索地址为 `https://marketplace.visualstudio.com/_apis/public/gallery`，详情页使用 `https://marketplace.visualstudio.com/items`，资源使用微软的 `vscode-unpkg.net` 模板。恢复材料保存在 `installer-data/backups/`。已使用相同微软源时直接复用。

**启用或恢复后需要手动重启 code-server。** 安装器不重启当前 IDE；“配置已校验”不代表正在运行的 IDE 已重新加载。若容器设置了 `EXTENSIONS_GALLERY` 覆盖，先在容器启动配置中处理它，否则程序拒绝声称切源成功。下载代理不自动配置 IDE 日后的插件网络代理；如需设置，请单独选择“Codex 网络代理”并确认其对该 IDE 其他扩展的影响。插件能否安装或更新仍取决于 Marketplace 可用性、插件发布者及 code-server 的兼容性。

核心使用容器启动钩子且运行目录持久化时，后台启动会重新检查插件源。若安装器中的原配置备份仍完整，镜像重建将插件源恢复为原值时可重新应用；code-server 更新后的其他产品字段保留。删除 `installer-data/` 不改变已经配置好的插件源，但镜像重置后可能需要重新配置，此项限制不影响 Codex 后台和插件入口接管。遇到未知插件源、缺失恢复原件或安装路径变化时停止改写并报告，需人工确认。复用的外部源只检查，不自动接管；源失效后可解除引用，再重新选择启用。仅单独启用本组件而未部署核心时，不创建额外启动钩子，可重建后手动执行 `component repair marketplace`。

卸载此组件仅恢复插件源字段，保留 IDE 已安装的插件和其他产品字段；核心卸载不会隐式删除可选组件，需分别选择卸载。后台接管功能只处理用户明确选择的扩展根目录。

## 工作方式

扩展内置 `codex` 经稳定性检查后，原子替换成指向本工具的启动脚本，**不备份原插件可执行文件**。后台 Go bridge 把 JSONL 转换为 Unix WebSocket，连接独立的 Codex app-server。关闭编辑器只结束客户端连接，后台由 systemd 或容器监督进程管理。

所有 IDE 都使用入口接管，不依赖修改 `chatgpt.cliExecutable`。每个入口有独立 ID，状态页校验当前入口文件，并显示最近连接时间；过去观察到连接不代表当前连接正常。扩展升级由文件监听与 60 秒扫描识别，只处理明确选择的根目录。后台更新入口时只使用运行数据目录；删除安装器不影响这一过程。入口正在写入、带有未知桥接标记或归属无法确认时保留原状并报告。解除接入或卸载时，只移除与登记校验值一致的本工具启动脚本；原生入口和已被插件管理器移除的入口保持原状，被外部改动的桥接脚本会阻止删除。需要恢复插件自带程序时，由用户重新安装 Codex 插件，不删除整个插件目录或用户数据。

代码不改变用户认证、模型、审批策略、sandbox 或 memories。`CODEX_HOME` 默认原用户的 `~/.codex`，该目录不随核心卸载删除。关闭主机或容器会中断正在执行的任务；重建后自启动不等于任务无缝续跑。

## 崩溃后的自动恢复

安装向导提供默认勾选的“崩溃后自动重启（最多 5 次）”；取消勾选则异常退出后等待手动启动。CLI 默认开启，使用 `--no-auto-restart` 关闭：

```bash
./codex-bg install --extension-root /path/extensions --no-auto-restart
```

监督器在“预期运行”时观察到 Codex 退出，最多自动重启 5 次，分别等待 2、4、8、16、30 秒。启动失败、启动后很快退出都累计失败；只有通过协议就绪检查、连续健康运行 2 分钟后才恢复额度。进程还活着但一次健康检查超时只报告异常，不直接强杀重启。额度耗尽后显示“重试额度已耗尽”，需要明确执行 `codex-bg start` 或在服务菜单选择“启动”，才会清除失败状态并重新尝试。

运行意图、失败次数和恢复状态保存在本工具的运行目录，监督器或容器重启不会自动抹去手动停止、维护或额度耗尽状态。容器启动钩子使用内部 `autostart` 入口，遵守已保存状态；它与用户明确执行的 `start` 不同。systemd 的外层进程重启也使用同一份状态，不绕过重试限制。

`stop` 先登记手动停止，再停止进程；升级、回退、卸载先登记维护意图，由相应操作负责恢复或结束服务。关闭 VSCode、桥接连接断开不会触发 Codex 重启。直接使用 `kill` 无法可靠表达用户意图；在“预期运行”状态下，非预期退出会被视为故障。由本工具以外的程序升级或替换 Codex 前，应先通过 `codex-bg stop` 停止，完成后再 `codex-bg start`。

首页、服务菜单和 `status` / `doctor` 区分正常运行、启动中、等待重试、额度耗尽、异常退出、手动停止和维护中，并显示自动重启开关、已用次数、下次尝试时间及最近退出的信号、版本和运行时长；`inspect --json` 的 `runtime_status` 提供同样信息。时间附带时区偏移。检查缺失或损坏的状态不会创建文件或重置额度。服务的恢复日志写入运行目录的 `logs/`，不依赖安装器目录。自动恢复只恢复服务可用性，不自动重放请求，也不保证崩溃时的任务继续执行。

启动和清理 socket 时会通过 Linux `/proc` 和 `SOCK_DIAG` 校验子进程归属，兼容 Codex 将入口链接到内部 socket 的形式。校验成功后将监督器、子进程、内核启动标识及 socket 文件身份登记到运行目录的 `run/socket-owner.json`。监督器异常退出或容器重建后，只有确认原进程已退出、入口和目标未被替换、且没有活跃监听器，才清理已登记残留并按保存的运行意图启动；指向已消失 `/tmp` 目标的原符号链接也适用。宿主机确已重启时，允许挂载设备号变化，但仍核对 inode、ctime、用户、文件类型与权限，以及链接和监听状态；同一次启动内仍严格匹配设备号。未知、被替换或无法验证的文件继续保留，不重置停止状态和重试额度。

监督程序在进入 Codex 重试循环之前失败，例如无法恢复旧 socket，也会保留具体启动阶段和原因。最近一条摘要位于运行目录 `run/startup-failure.json`，`status` / `doctor` 会显示；服务启动的追加记录位于运行目录 `logs/startup-YYYY-MM-DD.log`。成功启动不会删除这条历史摘要，应结合当前服务状态判断是否仍故障。安装器被删除或不可用时，服务仍在运行目录保存摘要和日志，不重建安装器目录；运行目录本身不可写时无法保证保存。

### 共享后台与多窗口诊断

后台启动时固定使用 IDE 身份 `codex_vscode`，状态查询、健康检查和维护检查不会抢占该身份。在 CLI 支持相应启动能力且配置层可确认时，补充 `features.code_mode_host=true` 默认值，并采用插件的 `--analytics-default-enabled` 启动选项；已有显式功能配置和 analytics 退出设置仍由 CLI 处理。无法确认配置层或能力时不强加功能默认值。不会复制任意窗口的整个环境，也不修改认证、模型、审批或沙箱配置。

当前后台的启动配置摘要位于 `run/launch-profile.json`，与进程身份关联；过期或缺失时显示无法验证。摘要描述共享进程启动时可确认的配置，不代表每个项目的请求级配置。窗口接入时比较启动要求，差异、未知选项只进入审计日志，继续使用现有后台，不自动重启。已经运行的进程不会临时采用新窗口的参数。安装器的“更新核心”在空闲后切换程序，新启动的后台才应用对应启动逻辑。

对于通过插件接入的新建普通持久会话，桥接器按当前连接握手返回的后台版本判断。Codex CLI 0.172.0 及以上收到的 `thread/start` 请求中，显式指定的 `historyMode: "legacy"` 自动改为 `"paginated"`，包括插件预建的普通会话。已有会话保留创建时的历史模式。

每个桥接连接具有独立 `connection_id`；多个窗口即使共享同一个扩展绑定、使用相同请求 ID，仍各自使用独立 WebSocket。服务审计日志 `logs/bridge-YYYY-MM-DD.log` 记录连接建立和退出、启动差异、请求方法和 ID、方向、响应错误码及转发耗时。请求在桥接端被观察到与转发完成分别记录；成功初始化只证明握手成功，不保证编辑、分支或队列功能均兼容。`connections/` 中的最近连接记录是历史信息，不代表窗口当前在线；记录写入失败不影响连接。

审计不保存请求参数、响应正文、错误全文或完整环境。日志经独立有界队列写入；队列满、日志不可写或并发写入争用时允许丢失诊断，消息仍按上述规则转发。超过 128 KiB 的消息仅跳过审计解析，正常转发；丢弃数量、跳过数量和未完成请求数在 `audit_summary` 中汇总。存储持续不可用或进程被强制终止时，汇总也可能无法落盘，因此日志没有记录不能证明请求没有发生。

`doctor` 区分协议握手与插件功能验证，并显示启动摘要和审计路径。诊断不创建真实业务线程，不调用模型、不进行编辑或分支操作；也不会自动重放超时请求。当前多窗口传输测试不等同于真实插件隐藏页面、队列竞争及恢复流程的界面验收。

可使用 `./codex-bg record-socket-owner --yes` 校验并登记当前进程和 socket 的归属，不会重启后台。监督器会在子进程更换后刷新记录。内核不支持归属查询或权限不足时会报告并停止自动清理，不删除未知 socket。

## 安装与维护

先运行 `inspect` 查看候选。默认优先复用终端 PATH 中的兼容 Codex，保存入口路径以跟随符号链接更新。`--codex managed` 新装时通过 npm 全局安装 `@openai/codex`，可传 `--version` 指定版本。优先使用现有 Node 和 npm，缺少时先安装 Node。系统全局目录不可写时使用用户前缀 `~/.local`。全局软件包由 npm 管理，卸载核心会保留它。已有独立版继续使用原有版本管理方式。后台自动选择可用的 systemd 或容器，也可明确指定。

卸载后重新部署时，选择原扩展根目录。安装器识别仍有插件清单和 Linux 平台目录的 Codex 扩展，并在安装时补建缺失的桥接入口。自动巡检会跳过尚未写入入口的插件。

```bash
./codex-bg install --extension-root "$HOME/.vscode-server/extensions" --dry-run
./codex-bg install --extension-root "$HOME/.vscode-server/extensions"

./codex-bg start
./codex-bg stop
./codex-bg repair
./codex-bg update                  # 更新本工具到当前运行的安装包版本
./codex-bg update --dry-run        # 只读预览，含 Go 4.x 旧目录布局升级计划
./codex-bg update --wait-idle 30m   # 最多等待30分钟，连续空闲后更新；仍需确认
./codex-bg update --version latest # 将本工具安装的独立版 Codex CLI 更新到最新版
./codex-bg rollback TRANSACTION_ID
./codex-bg recover
./codex-bg uninstall
```

systemd 用户服务名为 `codex-bg.service`；选择 systemd 部署即注册用户服务。向导中的“启用 linger（开机无需登录即可启动，注销后继续运行）”对应 `--linger`，默认不选；未勾选时保留系统现有设置，原本未开启 linger 的用户通常需登录后才启动服务。容器创建 `$ENTRYPOINTD/codex-bg.sh`（也可 `--entrypoint-dir`），保留原镜像 entrypoint；容器模式要求用户目录、运行目录（含 `maintenance/`）和启动钩子正确持久化，安装器仅在需要保留安装备份、操作历史和回退资料时持久化。容器内无法替宿主保证挂载配置。

升级、停止和卸载默认检查忙碌状态；不能确认空闲时也拒绝隐式中断。`--force` 是明确中断选择，不跳过来源、恢复材料和依赖检查。修改 CLI 命令需要交互确认，自动化用 `--yes`；安装与组件操作可用 `--dry-run` 预览。普通 CLI、help、schema 等由桥接入口转发真实 Codex，未知的窗口级 app-server 启动配置不能改变共享后台的配置。

“更新核心”也可选择等待空闲：观察连续 10 秒空闲后，再执行正常更新的管理锁和切换前检查，最长等待 30 分钟；CLI 用 `--wait-idle 24h` 等明确时限调整。等待在当前进程中进行，不自动创建常驻服务或启动项。退出、取消、超时均不会强制切换，`--wait-idle` 不能与 `--force` 同用。更新期间仍应暂停发起新任务；空闲采样不能阻止其他客户端在最后一次检查之后提交请求。

更新会检查后台空闲、扩展入口校验和 CodexApp 依赖，再按事务记录执行切换。Go 4.x 的旧布局由同一个「更新核心」操作升级，确认前列出目录与资料变动；不会只凭布局编号判断程序版本。请选择不再发送新请求的空闲窗口；更新会短暂重启后台。已不再运行的 Codex CLI 旧版本归档至 `installer-data/releases/`；当前运行版本和未完成更新仍需使用的版本留在运行目录。同一布局内的回退先校验所需资料并把目标版本恢复到运行目录，再切换服务；不会从安装器归档路径直接运行 CLI。缺失的备份或版本包会在切换前阻止回退。目录布局升级执行失败会恢复原部署；成功后不能回滚到旧布局。

## 可选组件与外部环境

Node、Miniconda、CodexApp 在普通Linux和容器都可选，默认关闭。容器额外提供满足能力条件的 apti、code-server 图标和微软官方插件源。已有兼容环境是默认推荐，也可指定现有路径，或通过本工具单独安装一份。

```bash
./codex-bg component list
./codex-bg component install node --path /existing/bin/node
./codex-bg component install node --path managed
./codex-bg component install miniconda --path managed
./codex-bg component install codexapp --password-file /private/password --port 8214
# 密码留空：首次生成默认密码；复用现有 CodexApp 时 --configure 明确设置为由本工具启动
./codex-bg component install codexapp --configure --port 8214
# 若明确允许同时补装私有Node：再加 --with-node
./codex-bg component configure codexapp --password-file /private/password --port 8214
./codex-bg component uninstall branding
```

Node 和 Miniconda 新安装默认启用终端集成，CodexApp 同时安装 Node 时也可以选择。安装器优先使用 `$SHELL` 指定的 Bash 或 Zsh。变量为空或指向 sh、dash 时依次查找 Bash 和 Zsh。其他终端可手选目标或跳过。安装器只写入自己的配置块，Conda 默认不自动激活 base。

终端集成失败后，可在「部署管理 → 可选组件 → node / miniconda → 配置 / 修复终端集成」选择目标。对于留有版本记录的安装失败项，安装器会先检查实际程序和版本。也可以在安装器目录执行以下命令。

```bash
./install.sh component configure miniconda --shell bash
./install.sh component configure node --shell zsh
./install.sh component configure node --no-shell
```

识别到 code-server 容器后，「可选组件」显示「code-server 图标替换 (branding)」。可使用自动检测的目录，也可手动输入含 `favicon.ico`、`favicon-dark-support.svg` 和四个 PWA 图标的 media 目录绝对路径。命令行使用 `./install.sh component install branding --media-dir /实际路径/src/browser/media`。安装前检查图标文件和目录写入权限。

Node 默认版本为 v22.20.0，CodexApp 默认为 0.1.90。Codex CLI 的 npm 全局安装和独立安装（`--codex standalone`）均默认使用 latest，也可以通过 `--version` 指定版本。Miniconda 支持指定官方安装器版本，默认 latest。

复用环境默认只解除本工具引用，不删除其目录，不擅自升级或切换外部默认版本。CodexApp 的外部 npm 安装另提供明确确认后更新或删除程序包的选项，见下文。Node出现用户新增global包、Conda有用户环境时，整目录删除会被阻止。组件安装失败保留可诊断状态，不误报成功；Node/Conda暂采用明确卸载后重装的版本维护方式，不提供原位升级。

本工具安装的组件位于运行数据目录 `~/.local/share/codex-bg/components/`，不属于可删除的安装器档案。该目录不应用来保存项目或任意私人文件；保护检查覆盖常规 Node 全局包和 Conda 环境/base 修改，不能识别所有任意文件的用途。

CodexApp 普通Linux使用独立 `codex-bg-codexapp.service`，容器由统一启动流程管理。复用已有程序也可以设置为由本工具启动，但已有外部进程不会被自动终止或收编；它有自己的Node/npm、端口、密码及HTTP检查。CodexApp错误不使核心后台停机。

CodexApp 的 npm 版本通过 `package.json` 与实际 CLI 入口关联，并使用固定 Node 执行 `--help` 验证启动能力，不要求其支持 `--version`。不会因 NVM 浮动别名失效而忽略已经存在的兼容 Node；复用后保留验证过的 Node 路径。

WebUI 密码文件可留空：默认位置已有密码文件时保留，首次创建随机密码，文件权限 `0600`。界面显示密码保存路径，不在日志显示密码；默认路径为 `~/.local/share/codex-bg/components/codexapp/password`，复用外部程序时也保存在工具自己的运行目录。显式指定密码文件仍需绝对路径，源文件和外部程序目录不会改动。单独登记外部 CLI 不会自动接管其服务；选择界面安装或 CLI `--configure` 才设置为由本工具启动。

apti只记录经它安装的包；卸载不卸载系统包。图标备份保存在 `installer-data/backups/`，删除后当前图标仍有效，但失去原图标的自动恢复能力；外部图标变化时停止恢复并保留现状。程序自身下载使用 Go HTTP；官方 Codex 安装脚本及部分组件安装仍需 curl、shell、归档工具，CodexApp 需 Node/npm，系统包操作需要必要权限；它们不是 Go 核心的运行依赖。

### 更新和卸载 CodexApp

界面入口为 **部署管理 → 可选组件 → CodexApp**。更新默认检查 npm 的 `latest`，也可以指定版本；目标版本与当前版本相同时不重新安装。下载使用已选择的 npm 镜像与代理，缓存和安装临时文件保存在安装器的 `installer-data/`。更新需要可用的安装器资料目录；若此前删除了安装器，打开管理界面会按绑定路径重建，也可重新关联现存目录。

此功能需要已安装的核心支持当前组件事务布局。Go 4.x 的旧目录布局先通过「更新核心」升级，再维护 CodexApp。当前布局内单独维护 CodexApp 不重启核心。程序会在操作前检查恢复能力，不会向旧后台写入其无法处理的组件事务。

```bash
# 本工具安装的 CodexApp：先预览，再确认更新
./codex-bg component update codexapp --dry-run
./codex-bg component update codexapp
# 指定版本时增加 --version，例如 --version 0.1.90

# 复用的外部 npm 安装：显式允许维护这个程序包
./codex-bg component update codexapp --manage-external --dry-run
./codex-bg component update codexapp --manage-external

# 默认卸载：本工具安装的程序会删除；外部程序只解除引用
./codex-bg component uninstall codexapp
# 如确认同时删除外部 CodexApp 程序包
./codex-bg component uninstall codexapp --manage-external --dry-run
./codex-bg component uninstall codexapp --manage-external
```

`--manage-external` 只授权这次操作，不会自动把其他复用环境改为由本工具管理。只支持能够可靠识别的 CodexApp 专用 npm 安装目录；共享 npm 目录、全局安装或归属不明的路径不会被猜测后删除。预览中请核对实际程序路径。非交互执行仍需 `--yes`；`--dry-run` 仅预览，不停服务或修改安装。

更新先准备并验证候选程序，再短暂停止 WebUI、切换版本并检查健康；失败时恢复旧版本及原运行状态。密码、端口、固定 Node 路径和桥接配置保留，原本停止的 WebUI 不会因更新自动启动。更新和卸载 CodexApp 均不会重启共享 Codex 后台，也不删除用户的 Codex 认证、会话或项目。WebUI 更新后重新打开或刷新网页即可。

若操作被强制中断，选择 **运行与维护 → 恢复未完成事务**，或执行 `./codex-bg recover`。恢复只处理这次 CodexApp 操作，校验已登记的下载进程和文件后清理或恢复；不会重启核心，也不会覆盖无法确认来源的改动。

## 文件位置

按数据的使用方分为两处：安装器的工作资料在 `installer-data/`；已安装服务的状态、日志和自动维护文件在 `~/.local/share/codex-bg/`。程序、软件环境、当前部署配置和入口绑定是实际运行资源，安装时写入运行目录。使用 `--runtime DIR` 可指定其他运行位置。

```text
~/.local/share/codex-bg/
├── codex-bg                 # 已安装的管理程序
├── codex                    # 桥接启动入口
├── state.json               # 当前配置、归属、组件与插件入口记录
├── operation.lock           # 管理操作互斥锁
├── run/                     # socket、进程身份、重试状态、启动失败摘要和服务临时目录 tmp/
├── connections/             # 插件最近连接记录，不含聊天正文
├── logs/                    # 后台、bridge、CodexApp 和服务启动日志
├── components/              # 当前使用的软件环境、CodexApp 配置和密码
└── maintenance/
    ├── transactions/        # 后台自动替换文件的短期恢复记录
    └── tmp/                 # 后台自动维护临时文件，完成后清理
```

安装器位置由 `install.sh`／发布包程序的位置确定，与当前工作目录无关；首次部署保存绝对路径，之后沿用该绑定。可用命令前的全局 `--installer-dir DIR` 指定首次安装位置。

```text
codex-background-deploy/
├── install.sh
├── codex-bg
└── installer-data/
    ├── backups/             # 全部配置、图标、插件源等恢复备份及索引
    ├── logs/                # 安装器执行日志，不含服务持续产生的日志
    ├── cache/               # 下载包与受控安装/构建缓存
    ├── tmp/                 # 安装、解压、验证的临时文件
    ├── transactions/        # 未完成安装或维护操作的完整事务、恢复记录
    ├── history/             # 已完成操作记录
    ├── releases/            # 不再运行、仅供回退的 Codex CLI 旧版本
    └── reports/             # 导出的诊断、验证报告
```

不再保存插件内置 Codex 原件，也没有运行目录中的备份库。配置等备份即使仍用于卸载恢复，其内容和索引也保存在 `installer-data/backups/`；运行配置只保留必要的引用与当前设置。

安装器开始修改时，会在运行目录登记一个小型维护状态，让后台知道当前是安装、更新还是组件操作；完整事务和恢复材料保存在安装器目录。操作完成后清除维护状态。**请等安装、更新或恢复操作完成后再删除安装器资料。** 操作中途删除会丢失恢复依据，后台仍保留维护保护并报告，不能自动当作已经完成或重新启用服务。

用户原有 `.codex` 认证、会话和项目留在原处；复用的软件环境也不搬移。systemd unit、容器钩子、扩展入口和 shell 配置块位于各自必须的位置并登记归属。原子替换可短暂在目标文件旁创建替换文件，完成后清理，中断后根据对应操作方的记录清理。

目录、状态和备份默认仅当前用户可读。服务日志和安装器日志都按本机日期分文件，例如 `bridge-2026-11-08.log`；每类最多保留 7 份，且仅保留当天及前 6 天范围内的文件，即使不足 7 份也会删除范围外的文件。按本机日历日期计算范围，不按固定小时数计算；单文件不设大小上限，不因文件增大而暂停记录。旧的同名 `.log`、`.log.1` 按修改日期判断是否过期，并计入 7 份上限；其他未知文件不自动删除。

写入新日期日志时执行清理；后台在启动及每分钟维护检查时也清理不再写入的服务日志，打开安装器时清理安装日志。程序未运行期间不执行清理，下次启动时处理积存的过期文件。清理不创建日志或缺失目录，也不跨越服务与安装器的目录边界。并发争用或存储失败允许丢弃日志，不使后台因日志写入错误退出。Codex 原生 stderr 可能含自身诊断信息；操作系统自行产生的 journal/sudo/apt 记录和 Codex 自身用户数据不属于此保留策略。

后台与 CodexApp 启动时使用运行目录中的 `run/tmp/`，不会继承安装器的临时目录、下载缓存或构建工具链路径；用户已有的外部环境和代理设置保留。

**对于已正常完成部署和维护、使用当前目录布局的安装，删除整个安装器目录不影响服务运行、重启或插件升级后的自动接管。** 服务日志继续写入运行目录。删除会失去安装器日志、全部恢复备份、事务历史和版本回退资料；不改变当前生效的配置，但之后不能保证恢复原代理、图标或插件源，也无法使用已删除的版本包回退。

再次不带子命令打开安装器（`./install.sh` 或已安装的 `codex-bg`）时，程序按状态中保存的绝对路径创建缺失的安装器资料目录和子目录；移到新位置的程序仍优先使用原绑定。创建失败时说明原因，仍可查看状态和诊断。此操作只准备空目录，不恢复已删除文件。显式只读命令、帮助、预览和服务自动运行不会触发重建。

若要改用另一位置，先准备现存目录并重新关联：

```bash
~/.local/share/codex-bg/codex-bg data relink /new/installer-directory
```

新目录可以为空。重新关联只改变安装器资料位置，不移动运行目录和服务日志，也不自动搬迁原备份。需要继续恢复配置或回退时，应先完整复制 `installer-data/`；程序校验目标目录中的备份并更新其路径。空的新目录不显示旧位置记录，缺失的当前恢复备份会另行告警。

安装器不存在时仍可用安装后的程序检查运行状态：

```bash
~/.local/share/codex-bg/codex-bg status
~/.local/share/codex-bg/codex-bg doctor
~/.local/share/codex-bg/codex-bg logs
```

需要手动安装、修复或更新时，先打开管理界面重建资料目录，或用 `data relink` 关联现存目录。若使用自定义运行目录，请在命令前传入 `--runtime DIR`。

当前目录布局使用 `maintenance_version = 3`；该编号与程序的 v3.x 主版本没有对应关系。已安装的 Go 4.x 可通过「部署管理 → 更新核心」或 `update` 升级到当前布局，不需要卸载。打开安装器不会自动转换旧布局，升级预览会先验证已安装程序版本并列出资料目录；确认后再校验资料、执行升级。升级前，其余修改操作提示先更新核心，未完成事务仍可通过「运行与维护 → 恢复未完成事务」查看恢复要求。本次更新中断用新版恢复；已有旧版事务需先使用已安装程序恢复。升级成功后不提供跨布局回滚。

旧布局升级仅更新核心，保留当前 Codex CLI 版本，不接受同时指定 `--version`。需要更新本工具安装的 Codex CLI 时，请在目录布局升级成功后再执行普通更新。

v3.x 及更早部署脚本不在迁移支持范围内；未知程序版本或无法确认来源的布局也不会自动转换。不要通过手改 `maintenance_version` 绕过验证或删除仍在使用的运行目录。

只读诊断报告入口校验、最近连接时间、自动维护结果和配置恢复材料的可用性；历史连接记录不代表当前连接正常。插件原件不再属于恢复材料检查范围。

## 备份与清理

```bash
./codex-bg backup list
./codex-bg backup show BACKUP_ID
./codex-bg backup path BACKUP_ID
./codex-bg backup verify BACKUP_ID
./codex-bg backup restore BACKUP_ID
./codex-bg backup delete BACKUP_ID
./codex-bg backup delete BACKUP_ID --force
./codex-bg backup prune
./codex-bg data status
./codex-bg data clean logs
./codex-bg data clean cache
./codex-bg data clean tmp
```

备份列表只读取当前绑定的 `installer-data/backups/`，显示来源、用途、大小、时间、实际路径、校验和引用。用于当前配置恢复的备份与纯历史备份存放在同一目录，不会因引用状态改变而搬到运行目录。删除整个 `installer-data/` 后，备份内容与索引一同消失，列表为空；运行配置对已丢失材料的引用用于诊断告警，不会生成旧备份列表。

普通删除和 `prune` 跳过仍用于恢复的备份；强制删除需要明确确认，并登记对应恢复能力缺失。删除代理、图标或插件源备份不影响当前配置生效，但后续恢复或卸载可能因缺少原件停止。请通过对应组件或代理维护命令恢复仍被使用的备份，避免直接覆盖活跃配置。

“查看日志”和 CLI `logs` 同时列出服务日志与安装器日志及其路径；任一目录有可读的普通日志文件，菜单就可使用。两处都没有日志或不可读时说明原因，固定菜单入口不代表有旧日志。`data clean logs` 仅清理 `installer-data/logs/`，不会删除服务日志；服务日志使用自身的轮换策略。

`data clean cache` 和 `data clean tmp` 只处理安装器的相应目录，保护仍被运行使用的路径和未完成操作。`releases/` 中的历史版本包不属于普通缓存清理；删除安装器会一并失去这些回退材料。

核心卸载先处理代理等配置恢复，再移除本工具自己的插件启动脚本、停止后台并清理登记的运行文件。不会恢复原插件可执行文件，卸载后请重新安装 Codex 插件；插件目录中的其他文件和用户认证、会话保留。入口被外部改动、配置恢复材料缺失或组件仍依赖核心时，会保留相关依赖并报告。可选组件分别卸载，安装器资料及服务日志不会被隐式删除。
