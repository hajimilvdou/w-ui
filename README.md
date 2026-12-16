<div align="center">

<p>
  <img src="./assets/logo.svg" width="96" height="96" alt="W-UI" />
</p>

<h1>W-UI</h1>

<p><strong>轻量级多协议代理管理与自适应内核拥塞控制面板（可选探针模块化架构）</strong></p>

<p>
  <a href="https://github.com/hajimilvdou/w-ui/actions/workflows/ci.yml"><img src="https://github.com/hajimilvdou/w-ui/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/hajimilvdou/w-ui/actions/workflows/release.yml"><img src="https://github.com/hajimilvdou/w-ui/actions/workflows/release.yml/badge.svg" alt="Release" /></a>
  <a href="https://github.com/hajimilvdou/w-ui/releases"><img src="https://img.shields.io/github/v/release/hajimilvdou/w-ui?include_prereleases" alt="Latest Release" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue.svg" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/Platform-Linux%20amd64%20%7C%20arm64-2ea44f.svg" alt="Linux amd64 / arm64" />
  <img src="https://img.shields.io/badge/Go-1.26-00ADD8.svg" alt="Go 1.26" />
</p>

</div>

---

> [!CAUTION]
> **免责声明 / Legal Disclaimer**
>
> **本项目仅供网络协议研究、Linux 内核拥塞控制实验（TCP Brutal / BBR+FQ）以及个人服务器运维学习与技术交流使用。**
>
> 1. 严禁将本项目用于任何违反使用者所在国家或地区法律法规的用途，亦禁止用于任何未经授权的网络访问、恶意攻击或非法商业用途。
> 2. 使用者下载、编译、部署或运行本项目即视为完全知晓并同意：一切使用行为及其产生的任何直接或间接后果、法律责任均由使用者本人自行承担，**项目作者及所有贡献者概不负责，亦不承担任何连带责任**。
> 3. 请务必在遵守当地法律法规及服务商条款（ToS）的前提下进行技术学习与实验测试。

---

## 核心特性

### 1. 可插拔探针模块（默认关闭，纯代理模式）
- **默认静默无探针**：全新安装即运行在「纯代理面板模式」——根路径 `/`、`/api/probe/*`、`/ws/probe` 与 `/manifest.webmanifest` 全部返回零指纹空壳 `404`；Agent 自动停止 30s 三网拨测并将心跳降至 10s，SQLite 零时序落库，兼顾隐蔽性与低资源占用。
- **按需热开关与数据清理**：安装脚本交互式可选开启（或传入 `--with-probe`），运行中亦可在 **系统设置 → 探针模块** 一键免重启热开启 / 热关闭；不再使用时支持 **一键关闭并彻底清理** 全部历史时序表与自定义皮肤包（面板按钮或 `--purge-probe`）。

### 2. W-UI S13 自适应 TCP Brutal v2 拥塞控制引擎
- 内置生产级 **S13 内核队列感知自适应融合引擎**（基于 Linux `tcp-brutal` v2 与 `sch_fq`）：
  - **零额外系统调用**：直接复用 `TCP_INFO` 中的 `Notsent_bytes` 与 `Unacked` 实时感知内核发送队列负载；
  - **250ms / 350ms / 500ms 动态调控周期**：低载省算力，拥塞或突发抢占时自动提频响应；
  - **弹性注水公平调度（按客户端 IP 分组）**：高并发下载抢占时保障单线程业务不被饿死，轻载保活连接不占用冗余带宽；
  - **三档丢包自动增益与三触发防自崩**：在 15%–20% 高丢包链路下保持零误杀，在真实拥塞恶化时及时降速保护链路。
- [性能基准测试报告](./BENCHMARK.md) 记录了 1C1G 实机上历史 S13 + FQ 的 36 组配对、72 次压测。该实验没有测量新版首包双发的增量收益。

#### v2.2.21 加速配置升级

- 本版只运行 S13 TCP Brutal v2。升级前请备份旧配置，特别是 Skyline 的端口、带宽和冗余选项。新版保存时会规范化引擎字段。启用加速的端口需要已确认的共享带宽或有效独立限速，并且节点要支持 Brutal，否则新连接沿用普通 TCP。旧版 Skyline 冗余选项不会开启内置双发。
- 端口留空或填 `0` 表示共用本机带宽，独立限速填写 `5–20000` 的整数，单位 Mbps。旧值 `1–4` 需要在面板里重新确认，不会自动改成整池带宽。共享带宽是调度目标，多组最低分配值合计可能超出目标。面板会提示超订及未获内核确认的参数写入次数。
- 可选的 TC/eBPF 首包双发默认关闭。在同步时检测到内核仍提供 `skyline_cc` 或 `skyline`，节点会暂停内置双发，保留外部组件。可用算法列表无法反映独立运行的复制程序。请先核对外部服务和规则，再决定是否开启。
- 共享池的单人上限也适用于全局组，填 `0` 表示不额外限速。独立端口沿用各自的限速。同一调度组设置了多个不同的拥塞窗口增益时，取明确填写的有效值中最小的一个。
- 双发按监听端口号从小到大选取最多 1024 个符合条件的端口。仅尝试复制握手和连接开始 3 秒内的前 16 KiB 数据，目标间隔 10 ms，拥塞保护期间暂停数据副本。同一连接已有数据段正在复制时，并发到达的数据段只放行原包。
- 只有入选端口计入副本预算。节点按有效共享带宽与独立带宽之和的 5% 分配预算，上限 10 MiB/s。共享池只算一次，同一监听端口的独立限速取最大值计一次。各端口可以使用其他端口的空余额度，单个端口的副本比例可能高于 5%。

### 3. 多用户、套餐配额与独立个人订阅中心
- 初始账号是主管理员。在「用户管理」里可以新增业务管理员、复制用户中心地址、点击用户名查询用量，也可以逐人开放流量趋势、线路明细、切换模板和重置订阅。[管理员与用户中心使用说明](docs/v2.2.25.md)
- 新建套餐保存后执行自动降速、转发授权和自管线路额度。升级前的套餐请先在「套餐管理」中预览影响，再确认启用。主控和 Agent 都需要升级。[套餐规则与计费范围](docs/plan-extras.md)
- **精细化多用户管控**：按用户独立配置套餐归属、总流量配额、单用户速率限制（Kbps / Mbps）、到期时间、每月定时重置日（含重置倒计时）与启停状态；支持用户粒度实时在线监测、实时速率与历史流量明细审计。
- **套餐分级与节点授权**：通过套餐灵活绑定可访问节点集合与自定义分流规则模板，实现不同用户群体的权限隔离与一键批量同步。
- **独立「个人订阅中心」门户**：拥有独立随机访问路径（`/u-xxx/`）与独立 Cookie 会话作用域，与管理后台完全隔离；用户自助登录后可查看流量余量、限速与重置倒计时，经授权可重置订阅链接，支持分平台引导（iOS / Android / Windows / macOS）以及 **Shadowrocket / Stash / Surge / Clash (Mihomo) / Sing-box / v2rayNG** 一键深链导入与多格式二维码订阅（`auto / clash / singbox / surge / base64`）。
- **免域名 IP-HTTPS 订阅支持**：除常规域名 ACME 自动签发外，亦内置 Let's Encrypt 短效 IP-HTTPS 订阅证书自动签发与续期，无域名环境同样开箱即用。

### 4. 全栈多协议代理编排与低开销架构
- **多协议支持**：VLESS (REALITY / Vision / WS / gRPC / XHTTP)、AnyTLS、Hysteria2（含端口跳跃防火墙自动同步）、Trojan、VMess、Shadowsocks 2022 / AEAD、SOCKS5 / HTTP。
- **双模式管理界面**：同时提供极简向导模式（Drool Mode）与全功能专业管理台（节点 / 服务器 / 用户 / 套餐 / 证书 / 链式转发 / 订阅模板 / 流量明细）。
- **零指纹隐蔽与安全隔离**：管理路径、用户中心路径与公共探针物理隔离，支持单域名伪装 / 双域名隔离及 Mode C 443 TLS SNI 零拷贝分流。
- **低内存主机适配**：内置自适应 `GOMEMLIMIT` / `GOGC` 内存控制与 SQLite WAL 读写分离，覆盖 256MB 微型主机至 1C1G 千兆节点。
- **单二进制交付与自动化构建**：前端产物通过 `go:embed` 编译进单一静态二进制，无外部运行时依赖，支持 `linux/amd64` 与 `linux/arm64` 及面板在线热更新。

---

## v2.3.0 加速与配额评估

在加速控制台记录两个时段，查看首包双发的流量开销、确认速率变化和多人分速。在流量明细中提前查看服务器配额耗尽会影响哪些用户、还有哪些备用线路。[查看使用说明和 1,440 组离线对照结果](docs/v2.3.0.md)

## 实机性能对比速览

在 **1 vCPU (`Intel Xeon Gold 6152`) / 961 MB RAM / Linux 6.8 / `tcp-brutal` v2.0.1** 实机内核环境下，对 **传统 `BBR+FQ` 调优** 与 **同调优 + `W-UI S13 Brutal`** 完成覆盖 `5 Mbps → 1 Gbps` 全 9 档带宽、低/高并发流量、邻居拥塞抢占、高抖动、成簇丢包、20% 高丢包与 150 并发的 36 组严格配对对照测试（完整数据见 [BENCHMARK.md](./BENCHMARK.md)）：

| 评估维度 | 传统 `BBR+FQ` 调优 | 调优 + `W-UI S13 Brutal` | 实测对比 |
|---|---:|---:|---:|
| **1G 低延迟无丢包线速测试（1C1G）** | `923.88 Mbps` (CPU `7.13%`) | **`940.46 Mbps` (CPU `6.58%`)** | **达到千兆线速上限**，CPU 更低 |
| **全 36 组（`5M → 1G`）有效吞吐均值** | 基准 | **平均 `+34.0%` / 中位数 `+11.8%`** | `33 / 36` 场景持平或显著领先 |
| **中高带宽档位（`≥ 100M`，24 组）** | 基准 | **平均 `+46.6%` / 中位数 `+19.1%`** | 跨洋高 BDP 丢包链路优势显著 |
| **多连接抗饿死公平性（18 组 8v1 对抗）** | 平均 JFI `0.612` | **平均 JFI `0.885`（最高 `1.000`）** | 单线程平均提速 **`2.95×`**（最高 **`5.81×`**） |
| **6 外部邻居并发抢占（100M / 500M）** | 占比 `49.6%` / `44.0%` | **占比 `82.8%` / `60.5%`** | 吞吐 **`+73.7%`** / **`+51.6%`** |
| **20% 随机丢包（100M / 160ms±15ms）** | `24.81 Mbps` | **`43.29 Mbps`**（防自崩 `0` 误触发） | **`+74.5%`** |
| **1-vCPU 服务端平均 CPU 占用** | `4.13%` | **`4.56%`**（150 并发 `12.13%` < BBR `12.18%`） | 几乎无额外算力开销 |

---

## 快速安装

支持 Debian 11/12/13、Ubuntu 20/22/24、Rocky/Alma/RHEL 9、Fedora、Arch、Alpine（自动识别 `amd64` / `arm64`、校验 `SHA256SUMS`、配置 systemd / OpenRC 与防火墙）。

### 1. 一键安装主控（默认开启本机一体节点 + 纯代理无探针模式）

**v2.2.26** 首次创建主管理员后可直接选择「自己用」「多人使用」或导入旧主控的加密迁移包。[查看开通、用户诊断、定时备份和换机步骤](docs/v2.2.26.md)

```bash
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh | sudo sh
```

> 全新安装默认开启 `--standalone`（本机同时充当内置节点，打开面板即可直接部署代理，无需再单独装本机 Agent），默认关闭公开探针，并自动选取未占用的随机高位端口。如需纯主控不启用本机节点，可附加 `--no-standalone`；登录后也可随时在管理台（专业控制台与流口水模式均支持）一键启用本机节点。

### 2. 非交互式与自定义参数示例

```bash
# 方式 A：纯代理单机一体模式（默认开启本机节点、关闭探针）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --standalone --non-interactive

# 方式 B：单机一体模式 + 同时启用公开探针模块
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --standalone --with-probe --non-interactive

# 方式 C：仅安装纯主控（不启用本机内置节点，适合只管理远端 VPS）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --no-standalone --non-interactive
```

主控安装器接受端口号、`:端口`、`主机:端口`、`[IPv6]:端口` 或 `random`（端口范围 1–65535）。全新安装未指定 `--listen` 时会自动挑选一个未占用的随机高位端口（`10000–31999`，避开 Linux 默认临时端口段）；升级或重新运行安装器时默认保留原服务端口。主控和节点的 `--data-dir` 支持英文字母、数字、斜杠、点、下划线和短横线，相对路径按安装时的工作目录解析。

节点入口的运行时托管、按服务器覆盖、网络诊断和卸载恢复见[节点端口托管说明](docs/network-management.md)。旧版本升级默认保持手动管理，远程节点需要同步升级 Agent。

主控安装时的自动放行仅适用于通配监听。启动后，安装器会通过 `ss` 或 `netstat` 确认 `w-ui-master` 正在监听相应端口，在不启停未启用防火墙、不改动已有黑名单/fail2ban 规则的前提下，按宿主机实际生效机制自动放行并持久化：优先已启用的 `firewalld` / `UFW`，其次针对原生拦截规则的 `nftables`（插入兜底拒绝前或 `policy drop` 链尾，并经 `nft -c -f` 语法校验后原子写入配置）与 `iptables`/`ip6tables`（通过 `netfilter-persistent`、OpenRC 或已有规则文件持久化）。安装总结会明确展示放行结果并提醒同步检查云服务器安全组。安装器不会移除已有规则。

### 3. 事后开关或卸载清理探针模块

除在 **管理面板 → 系统设置 → 探针模块** 一键免重启热切换外，亦可随时通过命令行操作：

```bash
# 开启探针模块
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --with-probe --non-interactive

# 关闭探针模块（切回纯代理模式）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --no-probe --non-interactive

# 关闭并彻底清理探针历史时序数据与自定义皮肤
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --purge-probe --non-interactive
```

安装完成后，脚本会**自动在终端打印**生成的随机管理面板地址与用户中心地址；本程序不设默认弱密码，**首次打开该管理面板地址即可在网页直接设置管理员账号与密码**。

若日后忘记随机管理入口路径，可随时在服务器上执行以下命令找回：

```bash
journalctl -u w-ui-master -n 30 --no-pager
```

### 4. 部署远程受控节点（Agent）

在主控管理台「服务管理 → 新增服务器」（或流口水模式「现场接入一台新 VPS」）生成一次性安装令牌。安装 Agent 需要写入 `/usr/local/bin/w-ui-agent` 并注册 systemd / OpenRC 系统服务，因此需要管理员权限；**面板复制的命令已自动适配 root 与非 root 用户的 `sudo` 提权，直接粘贴执行即可**（无需在命令前手动加 `sudo`）。面板复制的命令包含令牌，可能保存在终端历史里；需要避免记录时，可先下载与节点版本配套的 `scripts/install-agent.sh`，再运行 `sudo sh install-agent.sh`，按提示输入令牌，输入时不会回显。

新版安装器和面板生成的 Docker 命令需要配套的节点程序支持 `--bootstrap-token`。首次注册时，节点从数据目录读取仅所有者可读写的 `w-ui-install.token`，保存长期凭据后删除该文件。注册失败时文件会保留以便重试。已有有效凭据的节点继续使用原身份。升级程序本身不会重写旧服务配置。

手动安装仍可使用原有参数。请勿把填入真实令牌的命令发到日志或工单中。

```bash
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-agent.sh \
  | $([ "$(id -u)" -eq 0 ] || echo sudo) env WUI_INSTALL_TOKEN='YOUR_ONE_TIME_TOKEN' sh -s -- --master 'wss://YOUR_PANEL_HOST/ws/agent'
```

### 5. 安全卸载（先预览逐项清单，按角色核验归属后清理）

面板卸载加速模块和独立脚本共用 `/etc/w-ui/brutal_profile.json` 中的安装清单。清单不完整、文件已替换或属于外部安装时，保留相应文件并提示核对。`--keep-identity` 保留身份、快照和相应的恢复标记。如果还要保留所有待上报流量，请同时加 `--keep-pending-traffic`。

面板生成的节点安装命令通过标准输入传递一次性令牌。复制的命令文本仍包含令牌，请勿分享，注意剪贴板和终端历史。

卸载脚本会先执行只读预检并列出逐项待删文件：验证目录规范路径、文件内容归属与角色边界（**不对数据目录或 `backups/`、`certs/`、`logs/` 执行盲目递归删除**，仅删除已核实的 W-UI 文件并以非递归 `rmdir` 清理空目录；未知或第三方文件完整保留并提示人工核对）；主控按 `/etc/w-ui/firewall-manifest` 撤回安装规则，节点按自身的端口清单和跳跃端口标记清理运行时规则，同机共存主控/节点时保守保留共享内核模块。建议先下载与当前安装同版本的 `uninstall.sh` 预览后再执行：

```bash
# 推荐第一步：下载同版本脚本并只读预览逐项清理清单（不停止服务、不删除任何文件）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/uninstall.sh -o /tmp/w-ui-uninstall.sh
sudo sh /tmp/w-ui-uninstall.sh --dry-run

# 确认清单无误后执行整机卸载（主控 + 节点 + 已核实的 W-UI 加速组件与文件）
sudo sh /tmp/w-ui-uninstall.sh --yes

# 仅卸载远端节点端 Agent（同机仍有主控时自动保留共用内核与主控数据）
sudo sh /tmp/w-ui-uninstall.sh --agent --yes

# 仅卸载程序与端口，保留数据库、证书与 /etc/w-ui/master.env 恢复配置
sudo sh /tmp/w-ui-uninstall.sh --keep-data --yes
```

---

## Docker 部署

```bash
git clone https://github.com/hajimilvdou/w-ui.git
cd w-ui
docker compose up -d --build
```

默认持久化卷挂载于 `/var/lib/w-ui`，管理入口日志可通过 `docker compose logs -f w-ui-master` 查看。

---

## 系统架构

```mermaid
flowchart LR
    U["浏览器 / 客户端"] --> GW["Master Gateway (零指纹 404 / SNI 443 分流)"]
    GW -->|AdminPath| ADM["Admin SPA & REST API"]
    GW -->|UserPath| USR["User Self-Service Portal"]
    GW -->|/s/token| SUB["多格式订阅编译器 (Mihomo / Sing-box / Surge / Base64)"]
    GW -.->|仅当 probe_enabled=true| PRB["Public Probe UI / WS / Badge"]
    GW <-->|/ws/agent WSS| AG["Edge Agent (本机或远程 VPS)"]
    AG --> XR["Xray / Sing-box 协议内核"]
    AG --> BR["W-UI S13 自适应 TCP Brutal v2 控制器"]
    AG -.->|仅当 probe_enabled=true| PING["多线路 TCPing / ICMP 拨测"]
```

---

## 从源码构建

环境要求：**Go 1.26+** 与 **Node.js 22+**：

```bash
# 1. 构建嵌入式前端（Admin / User / Probe 三区隔离产物）
cd web && npm ci && npm run typecheck && npm run build && cd ..

# 2. 运行全量单元测试
CGO_ENABLED=0 go test -count=1 ./...

# 3. 编译多架构静态二进制与 SHA256SUMS
VERSION=v2.2.0 bash scripts/build-release.sh
```

---

## GitHub Actions 自动化构建

仓库内置两套开箱即用的 CI/CD 流水线：
- [`.github/workflows/ci.yml`](./.github/workflows/ci.yml)：每次推送或 PR 自动执行前端 TypeScript 校验与构建、Go 全量单元测试及 `linux/amd64` + `linux/arm64` 交叉编译校验。
- [`.github/workflows/release.yml`](./.github/workflows/release.yml)：推送 `v*` 标签（如 `git tag v2.2.0 && git push origin v2.2.0`）或在 Actions 页面手动触发，自动构建多架构静态二进制、生成 `SHA256SUMS` 并发布至 GitHub Releases。

---

## 开源协议

本项目基于 **[MIT License](./LICENSE)** 开源。请严格遵守协议条款及顶部免责声明，仅用于合法的技术学习与交流。
