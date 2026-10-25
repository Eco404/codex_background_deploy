# 高级使用与维护

[返回使用说明](../README.md) · [构建与测试](development.md)

本文说明命令行参数、恢复策略和文件管理。日常操作可以直接使用 `./install.sh` 的菜单；下面的命令均在安装器目录执行，路径占位符需要替换为本机实际值。

- [下载源与代理](#下载源与代理)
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

只备份并替换 code-server 自身 `lib/vscode/product.json` 的 `extensionsGallery` 对象，其他产品字段、用户设置和其他 IDE 不变。搜索地址为 `https://marketplace.visualstudio.com/_apis/public/gallery`；详情页使用 `https://marketplace.visualstudio.com/items`，资源使用微软的 `vscode-unpkg.net` 模板。当前恢复所需的原配置及校验信息保存在运行目录的 `maintenance/backups/`。已使用相同微软源时直接复用，不制造备份；解除引用也不会改动已有源。

**启用或恢复后需要手动重启 code-server。** 安装器不重启当前 IDE；“配置已校验”不代表正在运行的 IDE 已重新加载。若容器设置了 `EXTENSIONS_GALLERY` 覆盖，先在容器启动配置中处理它，否则程序拒绝声称切源成功。安装器的代理选项仅用于安装包下载，不自动配置 IDE 日后的插件网络代理。插件能否安装或更新仍取决于 Marketplace 可用性、插件发布者及 code-server 的兼容性。

在核心使用容器启动钩子、运行目录（含 `maintenance/`）持久化的前提下，后台启动时会重新检查插件源：镜像重建将其恢复为已备份的原值时可重新应用；code-server 更新后的其他产品字段保留。遇到未知插件源、缺失恢复原件或安装路径变化时停止改写并报告，需人工确认。复用的外部源只检查，不自动接管；源失效后可解除引用，再重新选择启用。仅单独启用本组件而未部署核心时，不创建额外启动钩子，可重建后手动执行 `component repair marketplace`。

卸载此组件仅恢复插件源字段，保留 IDE 已安装的插件和其他产品字段；核心卸载不会隐式删除可选组件，需分别选择卸载。后台接管功能只处理用户明确选择的扩展根目录。

## 工作方式

扩展内置 `codex` 原件先备份，再原子替换成指向本工具的启动脚本。后台 Go bridge 把 JSONL 转换为 Unix WebSocket，连接独立的 Codex app-server。关闭编辑器只结束客户端连接，后台由 systemd 或容器监督进程管理。

所有 IDE 都使用入口接管，不依赖修改 `chatgpt.cliExecutable`。每个入口有独立 ID，状态页校验当前入口文件，并显示最近连接时间；过去观察到连接不代表当前连接正常。扩展升级由文件监听与 60 秒扫描识别，只处理明确选择的根目录。新原生入口先在运行数据目录保存并校验恢复原件，再接管；删除安装器不影响这一过程。必要原件缺失或不能可靠备份时，停止相应修改并报告具体原因。

代码不改变用户认证、模型、审批策略、sandbox 或 memories。`CODEX_HOME` 默认原用户的 `~/.codex`，该目录不随核心卸载删除。关闭主机或容器会中断正在执行的任务；重建后自启动不等于任务无缝续跑。

## 崩溃后的自动恢复

安装向导提供默认勾选的“崩溃后自动重启（最多 5 次）”；取消勾选则异常退出后等待手动启动。CLI 默认开启，使用 `--no-auto-restart` 关闭：

```bash
./codex-bg install --extension-root /path/extensions --no-auto-restart
```

监督器在“预期运行”时观察到 Codex 退出，最多自动重启 5 次，分别等待 2、4、8、16、30 秒。启动失败、启动后很快退出都累计失败；只有通过协议就绪检查、连续健康运行 2 分钟后才恢复额度。进程还活着但一次健康检查超时只报告异常，不直接强杀重启。额度耗尽后显示“重试额度已耗尽”，需要明确执行 `codex-bg start` 或在服务菜单选择“启动”，才会清除失败状态并重新尝试。

运行意图、失败次数和恢复状态保存在本工具的运行目录，监督器或容器重启不会自动抹去手动停止、维护或额度耗尽状态。容器启动钩子使用内部 `autostart` 入口，遵守已保存状态；它与用户明确执行的 `start` 不同。systemd 的外层进程重启也使用同一份状态，不绕过重试限制。

`stop` 先登记手动停止，再停止进程；升级、回退、卸载先登记维护意图，由相应操作负责恢复或结束服务。关闭 VSCode、桥接连接断开不会触发 Codex 重启。直接使用 `kill` 无法可靠表达用户意图；在“预期运行”状态下，非预期退出会被视为故障。由本工具以外的程序升级或替换 Codex 前，应先通过 `codex-bg stop` 停止，完成后再 `codex-bg start`。

首页、服务菜单和 `status` / `doctor` 区分正常运行、启动中、等待重试、额度耗尽、异常退出、手动停止和维护中，并显示自动重启开关、已用次数、下次尝试时间及最近退出的信号、版本和运行时长；`inspect --json` 的 `runtime_status` 提供同样信息。时间附带时区偏移。检查缺失或损坏的状态不会创建文件或重置额度。恢复日志写入安装器目录的 `installer-data/logs`（目录不可用时仅报告，不影响后台）。自动恢复只恢复服务可用性，不自动重放请求，也不保证崩溃时的任务继续执行。

启动和清理 socket 时会通过 Linux `/proc` 和 `SOCK_DIAG` 校验子进程归属，兼容 Codex 将入口链接到内部 socket 的形式。校验成功后将监督器、子进程、内核启动标识及 socket 文件身份登记到运行目录的 `run/socket-owner.json`。监督器异常退出或容器重建后，只有确认原进程已退出、入口和目标未被替换、且没有活跃监听器，才清理已登记残留并按保存的运行意图启动；指向已消失 `/tmp` 目标的原符号链接也适用。未知、被替换或无法验证的文件继续保留，不重置停止状态和重试额度。

可使用 `./codex-bg record-socket-owner --yes` 校验并登记当前进程和 socket 的归属，不会重启后台。监督器会在子进程更换后刷新记录。内核不支持归属查询或权限不足时会报告并停止自动清理，不删除未知 socket。

## 安装与维护

先运行 `inspect` 查看候选；默认优先复用已有兼容 Codex，`--codex managed` 明确下载工具管理的版本。后台方式自动选择可用 systemd，否则识别容器；可明确指定。

```bash
./codex-bg install --extension-root "$HOME/.vscode-server/extensions" --dry-run
./codex-bg install --extension-root "$HOME/.vscode-server/extensions"

./codex-bg start
./codex-bg stop
./codex-bg repair
./codex-bg update                  # 更新本工具到当前运行的安装包版本
./codex-bg update --wait-idle 30m   # 最多等待30分钟，连续空闲后更新；仍需确认
./codex-bg update --version 0.153.4 # 仅工具管理的Codex支持升级
./codex-bg rollback TRANSACTION_ID
./codex-bg recover
./codex-bg uninstall
```

systemd 用户服务名为 `codex-bg.service`；选择 systemd 部署即注册用户服务。向导中的“启用 linger（开机无需登录即可启动，注销后继续运行）”对应 `--linger`，默认不选；未勾选时保留系统现有设置，原本未开启 linger 的用户通常需登录后才启动服务。容器创建 `$ENTRYPOINTD/codex-bg.sh`（也可 `--entrypoint-dir`），保留原镜像 entrypoint；容器模式要求用户目录、运行目录（含 `maintenance/`）和启动钩子正确持久化，安装器仅在需要保留日志与历史时持久化。容器内无法替宿主保证挂载配置。

升级、停止和卸载默认检查忙碌状态；不能确认空闲时也拒绝隐式中断。`--force` 是明确中断选择，不跳过来源、恢复材料和依赖检查。修改 CLI 命令需要交互确认，自动化用 `--yes`；安装与组件操作可用 `--dry-run` 预览。普通 CLI、help、schema 等由桥接入口转发真实 Codex，未知的窗口级 app-server 启动配置不能改变共享后台的配置。

“更新核心”也可选择等待空闲：观察连续 10 秒空闲后，再执行正常更新的管理锁和切换前检查，最长等待 30 分钟；CLI 用 `--wait-idle 24h` 等明确时限调整。等待在当前进程中进行，不自动创建常驻服务或启动项。退出、取消、超时均不会强制切换，`--wait-idle` 不能与 `--force` 同用。更新期间仍应暂停发起新任务；空闲采样不能阻止其他客户端在最后一次检查之后提交请求。

当前目录布局的更新会检查后台空闲、扩展入口校验和 CodexApp 依赖，再按事务记录执行切换。请选择不再发送新请求的空闲窗口；更新会短暂重启后台。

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

Node/Conda新安装提供shell集成开关，默认开启；`--no-shell`关闭。受支持的bash/zsh只写一个可逆配置块，Conda不自动激活base，不复制整个profile到备份。Node版本默认v22.20.0，Codex默认0.153.4，CodexApp默认0.1.90；可传明确版本。Miniconda支持官方installer版本，默认latest。

复用环境默认只解除本工具引用，不删除其目录，不擅自升级或切换外部默认版本。CodexApp 的外部 npm 安装另提供明确确认后更新或删除程序包的选项，见下文。Node出现用户新增global包、Conda有用户环境时，整目录删除会被阻止。组件安装失败保留可诊断状态，不误报成功；Node/Conda暂采用明确卸载后重装的版本维护方式，不提供原位升级。

本工具安装的组件位于运行数据目录 `~/.local/share/codex-bg/components/`，不属于可删除的安装器档案。该目录不应用来保存项目或任意私人文件；保护检查覆盖常规 Node 全局包和 Conda 环境/base 修改，不能识别所有任意文件的用途。

CodexApp 普通Linux使用独立 `codex-bg-codexapp.service`，容器由统一启动流程管理。复用已有程序也可以设置为由本工具启动，但已有外部进程不会被自动终止或收编；它有自己的Node/npm、端口、密码及HTTP检查。CodexApp错误不使核心后台停机。

CodexApp 的 npm 版本通过 `package.json` 与实际 CLI 入口关联，并使用固定 Node 执行 `--help` 验证启动能力，不要求其支持 `--version`。不会因 NVM 浮动别名失效而忽略已经存在的兼容 Node；复用后保留验证过的 Node 路径。

WebUI 密码文件可留空：默认位置已有密码文件时保留，首次创建随机密码，文件权限 `0600`。界面显示密码保存路径，不在日志显示密码；默认路径为 `~/.local/share/codex-bg/components/codexapp/password`，复用外部程序时也保存在工具自己的运行目录。显式指定密码文件仍需绝对路径，源文件和外部程序目录不会改动。单独登记外部 CLI 不会自动接管其服务；选择界面安装或 CLI `--configure` 才设置为由本工具启动。

apti只记录经它安装的包；卸载不卸载系统包。图标备份集中保存，外部图标变化时停止恢复并保留原件。程序自身下载使用 Go HTTP；官方 Codex 安装脚本及部分组件安装仍需 curl、shell、归档工具，CodexApp 需 Node/npm，系统包操作需要必要权限；它们不是 Go 核心的运行依赖。

### 更新和卸载 CodexApp

界面入口为 **部署管理 → 可选组件 → CodexApp**。更新默认检查 npm 的 `latest`，也可以指定版本；目标版本与当前版本相同时不重新安装。下载使用已选择的 npm 镜像与代理，缓存和安装临时文件保存在安装器的 `installer-data/`。更新需要可用的日志与历史目录；若此前删除了安装器，请先重新关联现存目录。

此功能需要已安装的核心管理程序支持 CodexApp 组件事务恢复（4.1.0 起）。使用旧版后台时，先在空闲窗口执行 `./codex-bg update`，不传 `--version` 即保留现有 Codex CLI 版本；这一次更新管理程序会短暂重启后台。后续单独维护 CodexApp 不重启核心。程序会在操作前检查恢复能力，不会向旧后台写入其无法处理的组件事务。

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

运行必需资料与可选档案分开保存。默认运行目录为 `~/.local/share/codex-bg/`；安装时使用 `--runtime DIR` 可指定其他位置。后台启动、扩展自动接管、组件恢复和未完成操作的恢复所需资料保存在这里，不能当作缓存删除：

```text
~/.local/share/codex-bg/
├── codex-bg                 # 已安装的管理程序
├── state.json               # 当前配置、归属和入口记录
├── run/                     # socket、运行状态和锁
├── connections/             # 最近连接记录
├── components/              # 本工具安装的组件与运行配置
└── maintenance/
    ├── directory-id         # 必要资料的身份标识
    ├── backups/             # 备份索引与当前需要的恢复原件
    ├── transactions/        # 未完成操作及恢复记录
    └── tmp/                 # 自动维护正在使用的临时文件，结束后清理
```

日志、历史备份和下载缓存保存在安装器目录下。安装器目录是 `install.sh`／发布包程序所在位置，与当前工作目录无关；可用命令前的全局 `--installer-dir DIR` 明确指定：

```text
codex-background-deploy/
├── install.sh
├── codex-bg
└── installer-data/
    ├── backups/             # 已解除引用的历史备份
    ├── logs/
    ├── cache/
    ├── tmp/
    ├── history/
    └── reports/
```

外部复用环境留在原处。systemd unit、容器钩子、扩展入口及 shell 配置块处于各自必须的位置并记录归属。跨文件系统原子替换可能短暂在目标文件旁创建替换文件，正常结束立即删除。

目录、状态和备份默认仅当前用户可读。日志约2MiB轮换一次；bridge不记录prompt/response正文，Codex原生stderr可能含自身诊断信息。系统自行产生的journal/sudo/apt记录和Codex自身用户数据不是本工具的维护缓存，不能保证清除。

**使用新版目录布局的安装，可删除整个安装器目录，不影响已安装后台的运行、重启、扩展升级后的接管或当前入口恢复。** 日志与历史目录不可用时，程序停止写入可选档案并报告，不另寻 HOME 或 `/tmp` 落盘，也不暗中重建被删除的旧安装器目录。已删除的历史日志、备份和版本回退材料不能找回；若需要下载组件或更新，先准备现存目录并重新关联：

```bash
~/.local/share/codex-bg/codex-bg data relink /new/installer-directory
```

新安装器目录需已存在，可以为空，无需带上旧 `installer-data/`。重新关联只改变可选档案位置，不搬移当前恢复原件，也不自动搬移旧档案；需要保留的历史文件请先复制。已运行程序的日志会跟随新路径。普通清理保留仍被运行时引用的文件。

安装器已不存在时，直接运行已安装程序进行检查和修复：

```bash
~/.local/share/codex-bg/codex-bg status
~/.local/share/codex-bg/codex-bg doctor
~/.local/share/codex-bg/codex-bg repair
```

若使用了自定义运行目录，执行该目录中的程序，并在命令前传入 `--runtime DIR`。

旧目录布局仅支持只读检查，不提供迁移；请先使用旧程序解除接管并卸载，再安装新版。旧恢复原件缺失时，先重新安装相关扩展补齐原件并核实恢复条件，不能直接删除仍在使用的运行目录。

运行目录中的必要原件不应删除。若入口仍是桥接脚本但对应原件缺失，既有后台可以继续运行，却不能保证完整解除接管或卸载；需补齐原件或重新安装扩展。

只读诊断同时报告实际入口校验、历史连接时间、入口维护的具体错误以及必要恢复材料状态；它不会因历史连接记录存在而声称当前连接正常。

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

备份管理统一展示运行目录中的必要恢复原件和安装器目录中的历史备份，显示来源、用途、大小、时间、实际路径、校验及引用。普通删除和 prune 跳过仍用于恢复的材料；强删要求明确选择，写入“恢复材料缺失”状态后才删内容。强制删除运行必需原件会降低恢复能力，不能与删除安装器目录等同：之后需补齐原件或重新安装扩展才能完整解除接管。恢复活跃扩展备份会同步解除其根目录接管，避免立即被自动重写。

卸载先恢复入口，再停止后台、删除本工具创建的运行文件。恢复冲突时保留依赖。日志与历史档案不会随核心卸载隐式删除，最后可在安装器目录查看或清理；组件及仍有用途的必要恢复资料按引用保留。
