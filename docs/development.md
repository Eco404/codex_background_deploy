# 构建与测试

[返回使用说明](../README.md) · [高级使用与维护](operations.md)

以下命令在源码仓库根目录执行。普通用户使用仓库附带的预编译程序即可，无需准备开发环境。

源码可用 Go >=1.24 构建，无需在用户机器安装 Go。当前使用第 3 版目录布局：安装器的备份、完整事务、缓存和回退版本归入 `installer-data/`；服务的状态、日志、连接记录与自动维护文件归入运行目录。插件原件不备份，服务自动接管不依赖安装器。TOML 解析器作为 Go 构建依赖编入单文件程序，用户无需安装额外运行环境。

```bash
. scripts/go-env.sh
# 若未将Go放进installer-data/cache/toolchain/go，请先提供系统go
go test ./internal/app ./cmd/codex-bg
go build -trimpath -o codex-bg ./cmd/codex-bg
bash scripts/build.sh
# 可选真实CLI测试，不使用生产认证或Provider
CB_TEST_CODEX=/absolute/codex go test ./internal/app -run TestRuntimeRealCodex -count=1
/path/to/venv/bin/python scripts/test_background.py
# 安装界面：真实 PTY，模拟安装回调，不部署任何软件
go test ./internal/app -run '^TestUI' -count=1
go test -c -o installer-data/tmp/ui-tests ./internal/app
/path/to/venv/bin/python scripts/test_ui.py
# 插件源：隔离临时安装目录内验证切换、恢复、镜像重置与失败保护
go test ./internal/app -run Marketplace -count=1
# Codex/IDE 代理：隔离配置文件内验证路径选择、JSONC/.env 修改和恢复
go test ./internal/app ./cmd/codex-bg -run 'CodexProxy|ProxyConfig' -count=1
# 配置权限：当前组/补充组、保留 UID/GID/ACL、受限提权和中断恢复
go test ./internal/app -run 'ConfigFile|CodexProxy.*(Foreign|Sudo|Permission|Ownership|BackupReuse|ChangedNew)' -count=1
# 真实 Codex 子进程的代理环境与完整 CLI 流程，不发送模型请求
CB_TEST_CODEX=/absolute/codex /path/to/venv/bin/python scripts/test_proxy_config.py
# 宿主机重启恢复：模拟 boot 与挂载设备号变化，不重启真实容器
go test ./internal/app -run 'SocketRecovery|StartupFailure' -count=1
# 目录边界、无插件备份的接管/解除、配置备份删除和回退保护
go test ./internal/app -run 'Hooks|Detach|Attach|Backup|Rollback|InstallerStartup|Logs' -count=1
# Go 4.x 旧布局升级：仅复制指定程序到隔离目录，不操作其原部署
CB_TEST_OLD_MANAGER=/absolute/old-codex-bg \
  go test ./internal/app -run '^TestLayoutUpgradeRealOldManager$' -count=1
# 最早的 Go 4.0 无 control.json，额外指定其布局与控制协议
CB_TEST_OLD_MANAGER=/absolute/codex-bg-4.0 \
  CB_TEST_OLD_LAYOUT=0 CB_TEST_OLD_NO_CONTROL=1 \
  go test ./internal/app -run '^TestLayoutUpgradeRealOldManager$' -count=1
# CodexApp：真实 Node/npm、本地假 npm 源和独立 Codex 后台，无模型请求
CB_TEST_NODE=/absolute/node CB_TEST_CODEX=/absolute/codex \
  /path/to/venv/bin/python scripts/test_codexapp.py
```

构建缓存、测试临时文件与报告均在 installer-data 下。`dist/codex-bg-linux-amd64`、`dist/codex-bg-linux-arm64` 和 `dist/SHA256SUMS` 纳入 Git；修改 Go 源码后应运行 `bash scripts/build.sh`，将这三个文件一同提交。根目录的本机 `codex-bg` 副本、完整 tar.gz 安装包及维护资料仍忽略，不重复存入仓库。

构建脚本也生成各架构完整 tar.gz，包含 README 和 `docs/` 使用文档。完整安装包可直接解压运行。仅在单独使用 `install.sh`、没有本地程序或 `dist/` 预编译文件时，才需要通过 `CODEX_BG_DOWNLOAD_BASE=https://...` 指定真实下载地址。已有根目录 `codex-bg` 时脚本优先使用它；拉取新版预编译文件后，可移除安装器目录的该副本，再运行 `./install.sh` 重新校验提取。此操作不删除已部署到运行目录的后台程序，后台版本更新仍通过“更新核心”执行。包内 checksum 校验防止传输损坏，签名发布流程尚未建立。

隔离测试覆盖 Go 协议、EOF/握手超时、独立进程组、入口归属与配置备份、环境复用、组件与终端集成、TUI 确认流程。端到端脚本用本地假 Responses 服务验证唯一客户端断开后任务完成、扩展更新自动接管、更新/回退/卸载以及无测试进程残留。解除接入的预期是只删除本工具自己的启动脚本，之后由用户重新安装插件，不再断言恢复原插件二进制。

`runtime_contract_test.go` 覆盖启动参数默认值、显式配置、未知配置层、版本能力不足、快照过期和非阻断差异报告。真实 CLI 测试在独立 HOME/CODEX_HOME 验证健康探测先连接后，空测试线程仍保持 IDE originator；通过 config/read 验证功能默认值和 analytics 显式退出，不发送模型请求。

`runtime_audit_test.go` 验证双窗口同 ID 请求隔离、关闭单窗口后的继续通信、客户端与服务端请求分别关联、日志不含正文、坏 JSON 与大帧仍原样转发，以及日志积压、连接记录失败和未知启动要求不阻断协议。`log_retention_test.go` 覆盖每类最多 7 份、仅保留当天及前 6 天、时区与夏令时边界、不活跃类别的过期清理、单文件超过 16 MiB 后继续完整写入、跨进程写入争用和安装器重新绑定。`installer_startup_test.go` 验证打开安装器时清理过期安装日志。审计只收集有界元数据；省略的观察不得推断为业务请求丢失。

`scripts/test_codexapp.py` 为 CodexApp 更新与卸载提供独立 CLI 验收：创建临时 HOME、运行目录和仅本机可访问的 npm 源，用真实 npm 安装无外部依赖的测试 WebUI。覆盖预览、非交互确认、外部安装维护授权、同版本跳过、版本切换、启动失败恢复、密码和桥接配置保留、停止状态保留、两种安装来源的卸载以及共享后台不重启；另验证明确更新核心后，已配置的 WebUI 能恢复运行。它只在隔离环境启动真实 Codex，不请求模型；不调用当前机器的 CodexApp。报告保存于 `installer-data/reports/codexapp-integration.json`，详细测试文件位于 `installer-data/tmp/ca-*`。

v3.x 及更早部署脚本的迁移功能和对应测试已移除。`internal/app/runtime_integration_test.go` 提供通用运行时集成辅助程序，在隔离环境中模拟管理进程和 app-server，供运行控制、socket 恢复及 Go 4.x 升级测试使用，不依赖旧脚本。`layout_upgrade_integration_test.go` 使用指定的旧 Go 程序验证正常升级和切换失败恢复，检查原配置、外部环境及插件入口保持不变；后台协议使用模拟 Codex，不发送模型请求。

崩溃恢复测试覆盖禁用选项、最多五次重试、连续健康窗口、停止与维护抑制、监督进程重启后的额度、外部 socket 冲突和替换。端到端脚本还会终止测试专用的真实 Codex，确认自动恢复、已完成会话仍可读取、没有重放模型请求，并验证手动停止不会被容器启动钩子撤销。

宿主机重启恢复测试在隔离的真实 Unix socket 上模拟旧 boot 和设备号变化，核对仅跨 boot 允许设备号差异，其他文件身份变化与活跃监听器仍被保护。启动失败测试检查运行目录中的摘要与服务日志、成功启动保留历史失败，以及安装器目录缺失时不重建。此类测试不等于已完成真实宿主机重启验收。

资料目录测试覆盖所有配置备份及索引只保存在安装器目录、引用与强删保护、删除后所有索引消失、组件和代理恢复缺失告警，以及完整移动或重新关联空目录的不同结果。服务不能创建安装器备份；没有插件原件备份时，已有连接和插件自动更新仍工作，修改过的桥接脚本和符号链接拒绝删除。回退测试检查缺失或损坏的材料会在改变运行意图前阻止操作，历史 CLI 先恢复到独立运行目录再切换。

CLI 回退同时核对后台固定版本、`current` 与终端命令入口，并测试回退后再次更新及中断后的恢复。运行环境测试向安装器注入临时目录和包管理缓存变量，通过真实进程的 `/proc` 环境验证监督器与 Codex 使用 `run/tmp/`，且不再引用安装器缓存；CLI 直通仍保留调用者的项目工作目录。

安装器无子命令启动按绑定路径重建缺失的资料目录；只读查询、预览和服务自动运行不会重建。日志测试同时覆盖服务和安装器两个目录，以及缺失、空目录、非普通文件、不可读文件的菜单判断；日志清理只处理安装器目录。真实后台隔离测试删除整个安装器夹具，检查后台、代理运行设置与插件更新不受影响，再打开安装器确认仅重建空目录、已删除的索引不复活。

安装器完整事务位于 `installer-data/transactions/`，后台只读取运行目录中的维护状态摘要。维护中丢失完整事务会保留保护并报告，不能当作正常完成。相关测试区分核心维护与 CodexApp 独立维护，检查服务无需读取安装器事务正文。Go 4.x 的旧目录布局通过核心更新事务升级：先验证已安装程序版本、预览资料变动并确认，再执行切换；失败恢复原部署，成功后不提供跨布局回退。安装器启动和只读预览不转换旧布局。v3.x 及更早程序不支持迁移；程序版本与 `maintenance_version` 布局编号分别验证。

代理配置测试只修改临时 HOME 和 IDE 目录，不改当前用户的 `.codex/.env` 或 IDE 设置，也不发送模型请求。测试覆盖不同 IDE 的设置路径、JSONC 注释与无关字段保留、已有 NO_PROXY 合并、确认前无写入、凭据脱敏、修改冲突和事务恢复。`scripts/test_proxy_config.py` 另用隔离的真实 Codex 后台检查子进程环境、配置时不重启服务、其他 IDE 文件保持原样，以及删除安装器后既有代理继续生效、丢失恢复备份时明确拒绝声称能够还原原配置。报告写入 `installer-data/reports/proxy-config-integration.json`。配置文件校验与代理实际可达性分开验收；真实 IDE reload 后的请求是否使用代理，仍需在目标环境验证。

权限测试在已有 `sudo -n` 授权时用隔离文件验证不同所有者/所属组、失败回滚、正常恢复与卸载后的归属和 ACL。sudo 不可用时跳过需要真实提权的案例。少量不可写目录案例在 `/dev/shm` 创建并清理短暂测试目录，以排除工作区挂载对 POSIX 权限的特殊处理；不修改生产文件或父目录权限。

真实 systemd 注销、宿主容器重建、目标 VS Code 界面和实际软件网络安装需目标环境验收；源码实现不等于已经部署到当前用户或 SSH 主机。本机操作的实际结果另记于 `installer-data/reports`，不以隔离测试代替生产验收。
