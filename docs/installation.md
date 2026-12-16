# 安装与维护

只有一台服务器时，按[首页的安装步骤](../README.md)操作即可。默认安装会让这台机器同时运行面板和节点，无需再装一次 Agent。公开状态页默认关闭。

## 只装面板，节点放在其他机器上

```sh
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/install-master.sh \
  | sudo sh -s -- --no-standalone --non-interactive
```

在「服务器」点「添加服务器」，把生成的命令粘贴到新机器上执行。命令里有一次性令牌，请勿公开或发给他人。需要避免令牌留在命令历史中时，可下载[节点安装脚本](../scripts/install-agent.sh)，运行 `sudo sh install-agent.sh`，按提示输入令牌。

## 找回面板地址

默认安装会随机选择端口。请打开安装结束时显示的完整管理地址。忘记地址时，可以在服务器上查看启动日志。

| 安装方式 | 查看日志 |
| --- | --- |
| systemd | `journalctl -u w-ui-master -n 30 --no-pager` |
| OpenRC | `tail -n 30 /var/log/w-ui-master.log` |
| Docker Compose | `docker compose logs --tail 30 w-ui-master` |

如果地址正确但打不开，请核对安装结果中的防火墙提示和云服务器的安全组。安装时可用 `--listen` 指定端口，重新运行安装脚本默认保留原端口。更多说明见[节点端口与网络诊断](network-management.md)。

## 开关公开状态页

进入「系统设置」→「探针模块」，可以直接开启或关闭，无需重启。安装脚本也支持 `--with-probe` 和 `--no-probe`。如果还要删除探针历史记录和自定义皮肤，才使用 `--purge-probe`。

## Docker 部署

在 Linux 上安装 Git 和 Docker Compose 后执行以下命令。

```sh
git clone https://github.com/hajimilvdou/w-ui.git
cd w-ui
docker compose up -d --build
docker compose logs --tail 30 w-ui-master
```

[默认配置](../docker-compose.yml)使用端口 `12889`，数据保存在挂载到 `/var/lib/w-ui` 的卷中。

## 升级和备份

升级前先[备份主控数据](v2.2.26.md)。升级主控后也请更新远程服务器的 Agent，等服务器重新同步。批量更新见[远端节点更新说明](agent-updates.md)。

从旧版 Skyline 升级时，请先保存端口和带宽设置。旧版冗余选项不会自动开启新版首包双发。用过独立限速的端口，请在「节点」→「狂暴加速」检查限速值。留空或填 `0` 表示共享带宽，独立限速可填 `5` 到 `20000` 之间的整数，单位为 Mbps。

## 卸载 W-UI（脚本安装）

先备份，再下载[卸载脚本](../scripts/uninstall.sh)预览将要清理的文件。以下命令只预览，不会停止服务或删除数据。

```sh
curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/uninstall.sh -o /tmp/w-ui-uninstall.sh
sudo sh /tmp/w-ui-uninstall.sh --dry-run
```

确认清单后，按需选择**一条**命令。

| 目的 | 命令 |
| --- | --- |
| 卸载程序，保留数据库和证书 | `sudo sh /tmp/w-ui-uninstall.sh --keep-data --yes` |
| 只卸载远程节点 | `sudo sh /tmp/w-ui-uninstall.sh --agent --yes` |
| 卸载主控和节点，清理清单中的数据 | `sudo sh /tmp/w-ui-uninstall.sh --yes` |

如需保留节点身份，加 `--keep-identity`。还需要保留未上报的流量时，再加 `--keep-pending-traffic`。

## 从源码构建

在 Linux 上准备 Go 1.26、Node.js 22 和 npm，在仓库根目录执行以下命令。

```sh
npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web run build
CGO_ENABLED=0 go test -count=1 ./...
SKIP_WEB=true bash scripts/build-release.sh
```

生成的主控、节点程序和校验文件在 `dist/` 目录。也可以直接下载[已发布的版本](https://github.com/hajimilvdou/w-ui/releases/latest)。
