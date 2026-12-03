# W-UI

<p align="center">
  <strong>轻量级多协议代理管理与自适应内核拥塞控制面板（可选探针模块化架构）</strong>
</p>

<p align="center">
  <a href="https://github.com/hajimilvdou/w-ui/actions/workflows/ci.yml"><img src="https://github.com/hajimilvdou/w-ui/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/hajimilvdou/w-ui/actions/workflows/release.yml"><img src="https://github.com/hajimilvdou/w-ui/actions/workflows/release.yml/badge.svg" alt="Release" /></a>
  <a href="https://github.com/hajimilvdou/w-ui/releases"><img src="https://img.shields.io/github/v/release/hajimilvdou/w-ui?include_prereleases" alt="Latest Release" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue.svg" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/Platform-Linux%20amd64%20%7C%20arm64-2ea44f.svg" alt="Linux amd64 / arm64" />
  <img src="https://img.shields.io/badge/Go-1.26-00ADD8.svg" alt="Go 1.26" />
</p>

---

> [!CAUTION]
> **免责声明 / Legal Disclaimer**
>
> **本项目仅供网络协议研究、Linux 内核拥塞控制实验（TCP Brutal / BBR+FQ）以及个人服务器运维学习与技术交流使用。**
>
> 1. 严禁将本项目用于任何违反使用者所在国家或地区法律法规的用途，亦禁止用于任何未经授权的网络穿透、恶意攻击或商业非法经营行为。
> 2. 使用者下载、编译、部署或运行本项目即视为完全知晓并同意：一切使用行为及其产生的任何直接或间接后果、法律责任均由使用者本人自行承担，**项目作者及所有贡献者概不负责，亦不承担任何连带责任**。
> 3. 请务必在遵守当地法律法规及服务商条款（ToS）的前提下进行技术学习与实验测试。

---

## 核心特性

### 1. 探针模块可插拔解耦（默认纯代理模式）
- **默认关闭公开探针**：全新安装即运行在「纯代理面板模式」——根路径 `/`、`/api/probe/*`、`/ws/probe`、`/manifest.webmanifest` 全部返回零指纹空壳 `404`；Agent 自动停止 30s 三网拨测并将心跳降至 10s，SQLite 零时序落库，极度隐蔽且节省小内存 VPS 资源。
- **按需即插即用**：安装脚本交互式可选开启（或传入 `--with-probe`），运行中亦可在 **系统设置 → 探针模块** 一键热开启 / 热关闭（无需重启服务），不需要时支持 **一键卸载并彻底清理** 全部探针历史记录与自定义皮肤包（面板按钮或 `--purge-probe`）。

### 2. W-UI S13 融合自适应 TCP Brutal v2 内核加速引擎
- 内置生产级 **S13「内核队列感知自适应融合引擎」**（基于 Linux `tcp-brutal` v2 + `sch_fq`）：
  - **零额外系统调用**：直接复用 `TCP_INFO` 中的 `Notsent_bytes` 与 `Unacked` 感知真实内核队列饥饿度；
  - **250ms / 350ms / 500ms 动态时钟周期**：空闲省 CPU、抢占突变自动提频；
  - **弹性注水公平调度（按用户 IP 分组）**：多连接下载狂抢时单线程流媒体/网页绝不饿死，轻载保活连接不浪费公池带宽；
  - **3 档丢包自动增益 + 三触发平滑防自崩**：在 15%–20% 极烂随机丢包下零误杀，在真实超售拥塞崩盘时迅速降档保护链路。
- 完整 1C1G 实机 36 组配对 / 72 次压测对比数据详见 👉 **[BENCHMARK.md](./BENCHMARK.md)**。

### 3. 全栈代理与自动化运维能力
- **多协议支持**：VLESS (REALITY / Vision / WS / gRPC / XHTTP)、AnyTLS、Hysteria2（含端口跳跃防火墙自动同步）、Trojan、VMess、Shadowsocks 2022 / AEAD、SOCKS5 / HTTP。
- **双交互视图**：同时提供极简新手向导「流口水模式」与全功能专业管理台（节点 / 服务器 / 用户 / 套餐 / 证书 / 中转链式转发 / 订阅模板 / 流量明细）。
- **零指纹隐蔽与安全架构**：随机管理路径与用户中心路径分离、独立 Cookie 作用域、单域名伪装 / 双域名隔离、Mode C 443 TLS SNI 零拷贝分流、支持自动申请域名 ACME 证书及 Let's Encrypt 短效 IP-HTTPS 订阅证书。
- **极小内存适配**：内置自适应 `GOMEMLIMIT` / `GOGC` 内存控制与 SQLite WAL 读写分离，从 256MB–512MB 微型 VPS 到 1C1G 千兆节点均可稳定运行。
- **单二进制 + GitHub Actions 自动构建**：前端静态资源通过 `go:embed` 编译进单一静态二进制，零外部运行依赖，支持 `linux/amd64` 与 `linux/arm64` 及面板在线热更新。

---

## 实机性能对比速览（1C1G VPS · 72 次真实内核对照）

在经典 **1+1 KVM VPS（1 vCPU `Xeon Gold 6152` / 961 MB RAM / Linux 6.8 / `tcp-brutal` v2.0.1）** 上，对 **传统 `BBR+FQ` 调优** 与 **同调优 + `W-UI S13 Brutal`** 进行了覆盖 `5M → 1G` 全 9 档带宽、低/高流量、邻居抢占、高抖动/成簇丢包/20% 丢包与 150 并发的 36 组配对实测（详见 [BENCHMARK.md](./BENCHMARK.md)）：

| 评估维度 | 传统 `BBR+FQ` 调优 | 调优 + `W-UI S13 Brutal` | 实测对比 |
|---|---:|---:|---:|
| **1G 近港干净线路极限跑满（1C1G）** | `923.88 Mbps` (CPU `7.13%`) | **`940.46 Mbps` (CPU `6.58%`)** | **顶满千兆线速**，CPU 更低 |
| **全 36 组（`5M → 1G`）有效吞吐均值** | 基准 | **平均 `+34.0%` / 中位数 `+11.8%`** | `33 / 36` 场景持平或大幅领先 |
| **高带宽档位（`≥ 100M`，24 组）** | 基准 | **平均 `+46.6%` / 中位数 `+19.1%`** | 跨洋高 BDP 丢包优势显著 |
| **多连接防饿死（18 组含 8v1 抢占）** | 平均 JFI `0.612` | **平均 JFI `0.885`（最高 `1.000`）** | 单线程平均提速 **`2.95×`**（最高 **`5.81×`**） |
| **晚高峰 6 邻居带宽抢占（100M / 500M）** | 占比 `49.6%` / `44.0%` | **占比 `82.8%` / `60.5%`** | 吞吐 **`+73.7%`** / **`+51.6%`** |
| **极端 20% 丢包（100M / 160ms±15ms）** | `24.81 Mbps` | **`43.29 Mbps`**（防自崩 `0` 误杀） | **`+74.5%`** |
| **1-vCPU 服务端平均 CPU 占用** | `4.13%` | **`4.56%`**（150 并发 `12.13%` < BBR `12.18%`） | 几乎零额外算力开销 |

---

## 快速安装

支持 Debian 11/12/13、Ubuntu 20/22/24、Rocky/Alma/RHEL 9、Fedora、Arch、Alpine（自动识别 `amd64` / `arm64`、校验 `SHA256SUMS`、配置 systemd / OpenRC 与防火墙）。

### 1. 一键安装主控（交互式向导，默认纯代理无探针模式）

```bash
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh | sudo sh
```

### 2. 非交互式快捷安装示例

```bash
# 方式 A：纯代理单机一体模式（默认关闭探针，零暴露更隐蔽）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --standalone --non-interactive

# 方式 B：单机一体模式 + 同时启用公开探针模块
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --standalone --with-probe --non-interactive
```

### 3. 事后随时开关或卸载清理探针模块

除了在 **管理面板 → 系统设置 → 探针模块** 一键免重启热开关外，也可通过命令行随时操作：

```bash
# 随时开启探针
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --with-probe --non-interactive

# 随时关闭探针（切回纯代理模式）
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --no-probe --non-interactive

# 关闭并彻底卸载清理探针历史记录与自定义皮肤
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --purge-probe --non-interactive
```

安装完成后查看首次生成的随机管理入口地址与端口：

```bash
journalctl -u w-ui-master -n 30 --no-pager
```

### 4. 添加远程受控节点（Agent）

在主控管理台「服务管理 → 新增服务器」生成一次性安装 Token 后执行：

```bash
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-agent.sh \
  | sudo sh -s -- --master "wss://YOUR_PANEL_HOST/ws/agent" --token "YOUR_ONE_TIME_TOKEN"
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

## 架构概览

```mermaid
flowchart LR
    U["浏览器 / 客户端"] --> GW["Master Gateway (零指纹 404 / SNI 443 分流)"]
    GW -->|AdminPath| ADM["Admin SPA & REST API"]
    GW -->|UserPath| USR["Friend Portal"]
    GW -->|/s/token| SUB["多格式订阅编译器 (Mihomo / Sing-box / Surge / Base64)"]
    GW -.->|仅当 probe_enabled=true| PRB["Public Probe UI / WS / Badge"]
    GW <-->|/ws/agent WSS| AG["Edge Agent (本机或远程 VPS)"]
    AG --> XR["Xray / Sing-box 协议内核"]
    AG --> BR["W-UI S13 自适应 TCP Brutal v2 控制器"]
    AG -.->|仅当 probe_enabled=true| PING["多线路 TCPing / ICMP 拨测"]
```

---

## 从源码构建

需要 **Go 1.26+** 与 **Node.js 22+**：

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

本项目内置两套开箱即用的 GitHub Actions 流水线：
- [`.github/workflows/ci.yml`](./.github/workflows/ci.yml)：每次推送或 PR 自动执行前端 TypeScript 校验与构建、Go 全量单元测试及 `linux/amd64` + `linux/arm64` 交叉编译校验。
- [`.github/workflows/release.yml`](./.github/workflows/release.yml)：推送 `v*` 标签（如 `git tag v2.2.0 && git push origin v2.2.0`）或在 Actions 页面手动触发，自动构建多架构静态二进制、生成 `SHA256SUMS` 并发布至 GitHub Releases。

---

## 开源协议

本项目基于 **[MIT License](./LICENSE)** 开源。请遵守协议条款及顶部免责声明，仅用于合法的技术学习与交流。
