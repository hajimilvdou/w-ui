# W-UI 开放 API v1

适用于订单系统、客服后台和用量看板。以下是 v2.4.2 全部 8 个对外接口。可将 [OpenAPI 3.0 文件](openapi.json) 导入接口工具，再把服务地址替换成面板显示的实际地址。

## 先创建密钥

1. 主管理员进入「用户」→「API 密钥」，复制**接口地址**。它包含管理路径和 `/api/v1/`，不要再拼一次。示意地址为 `https://panel.example.com/管理路径/api/v1/`。
2. 每个系统分别起名，勾选需要的权限。可选本地到期时间，留空长期有效。生成后只显示一次原文，服务端保存摘要。把密钥放在业务服务器的密钥管理服务或环境变量里。
3. 从业务后端通过 HTTPS 发请求。请求头为 `Authorization: Bearer <密钥>`，写请求使用 `Content-Type: application/json`。仅用密钥鉴权，管理员 Cookie 不会补充权限。携带业务密钥调用管理接口会被拒绝。不要把密钥放在网页脚本、查询参数、截图或日志里。

示例假设业务环境已提供 `WUI_API_BASE`（保留最后的斜杠）和 `WUI_API_KEY`。先尝试读取套餐。

```sh
curl -fsS -H "Authorization: Bearer $WUI_API_KEY" "${WUI_API_BASE}plans"
```

管理路径变更后请重新复制地址。换密钥时先创建并替换新密钥，确认对接后撤销旧密钥。撤销或到期后新请求会被拒绝。恢复数据库或迁移后必须重新签发。主管理员可在操作审计中按密钥编号核对开通、续期和停启记录。

## 权限和路径

以下路径均接在接口地址后，`{id}` 为正整数用户编号。只授予写权限不会一并获得查询权限。所有接口都只接受 API 密钥，密钥无法进入管理端、管理账号、读取备份或操作系统。

| 方法 | 路径 | 所需权限 | 成功结果 |
| --- | --- | --- | --- |
| GET | `plans` | `plans.read` | 200 套餐数组 |
| POST | `users` | `users.create` | 201 用户编号及到期时间 |
| GET | `users` | `users.read` | 200 用户数组 |
| GET | `users/{id}` | `users.read` | 200 单个用户 |
| POST | `users/{id}/renew` | `users.renew` | 200 新到期时间 |
| PUT | `users/{id}/enabled` | `users.status` | 200 当前启用状态 |
| GET | `servers` | `servers.read` | 200 服务器数组 |
| GET | `traffic` | `traffic.read` | 200 本周期流量数组 |

请求和响应为 JSON。列表无结果返回 `[]`。时间采用带时区的 RFC 3339，日期采用 `YYYY-MM-DD`。字节数按 64 位整数处理。请保留服务端返回时间的原始精度。

## 1. 获取套餐并开通用户

`GET plans` 按编号升序返回所有套餐。示例中 `default_expire_days` 为默认天数，`traffic_limit_bytes` 为流量额，`speed_limit_kbps` 为限速，`max_connections`、`max_online_ips` 为连接数和在线 IP 限制。天数为 0 表示长期，其余额度为 0 表示不限制该项。

```json
[{"id":3,"name":"月度","default_expire_days":30,"traffic_limit_bytes":10737418240,"speed_limit_kbps":5000,"max_connections":0,"max_online_ips":2}]
```

`POST users` 接受以下字段。每次只开通一个账号，使用现有套餐。账号开通后启用，用户中心默认开放基础功能。

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `username` | 是 | 去除首尾空白后 1 至 64 个字符，不能重名 |
| `password` | 是 | 用户中心初始密码，6 至 72 个 UTF-8 字节，由业务系统安全生成和交付 |
| `plan_id` | 是 | 现有套餐的正整数编号 |
| `expire_days` | 否 | 正整数天数，传 0 或省略则沿用套餐默认天数 |

以下示例使用 Node.js，密码从环境变量 `WUI_MEMBER_PASSWORD` 读取。请把用户名和套餐编号换成实际值。

```js
const response = await fetch(new URL('users', process.env.WUI_API_BASE), {
  method: 'POST',
  headers: {
    Authorization: `Bearer ${process.env.WUI_API_KEY}`,
    'Content-Type': 'application/json'
  },
  body: JSON.stringify({
    username: 'member-101',
    password: process.env.WUI_MEMBER_PASSWORD,
    plan_id: 3,
    expire_days: 30
  })
})
const result = await response.json()
if (!response.ok) throw new Error(`HTTP ${response.status} ${result.error}`)
console.log(result.id, result.expire_at)
```

成功返回 `{"id":42,"expire_at":"2027-02-01T08:00:00Z"}`。长期账号的 `expire_at` 为 `null`。超时后先按用户名查单并核对本地订单，不能直接把重名当作开通成功。

## 2. 查询用户

`GET users?after=0&limit=100&username=member-101` 的参数全部可选。按 ID 升序，`after` 只返回大于该 ID 的用户，默认为 0。`limit` 默认 100，范围 1 至 200。下一页用本页最后一个 ID 作为 `after`。指定 `username` 时按完整用户名匹配，特殊字符请做 URL 编码。

`GET users/42` 返回单个对象，列表返回相同结构组成的数组。

```json
{
  "id": 42, "username": "member-101", "plan_id": 3, "plan_name": "月度",
  "enabled": true, "expire_at": "2027-02-01T08:00:00Z",
  "traffic_used_bytes": 1024, "traffic_limit_bytes": 10737418240, "speed_limit_kbps": 5000
}
```

`enabled` 是账号开关，到期或用完额度也可能无法使用。`traffic_used_bytes` 是用户已计费用量。流量额和限速优先取个人设置，其次取套餐值，限速字段表示配置值。查询不提供密码、UUID、订阅令牌或二维码。

## 3. 续期和停启

**续期**先读取当前到期时间，再 `POST users/42/renew`。请求包含正整数 `days` 和原样传回的 `expected_expire_at`。未到期从原日期延长，已到期从当前时间延长。续期不改变停用状态或已用流量。

```json
{"days":30,"expected_expire_at":"2027-02-01T08:00:00Z"}
```

返回 `{"expire_at":"2027-03-03T08:00:00Z"}`。长期账号或到期时间已变化会返回 409。同一笔订单重复提交原请求不会再次续期。业务系统仍应按订单号去重。遇到超时或 409，先查用户、核对已保存的原到期时间和订单记录。不要自动换成最新时间再提交。

**停启**使用 `PUT users/42/enabled`，请求和成功响应均为 `{"enabled":false}` 或 `{"enabled":true}`。必须传布尔值。重新启用不会续期或重置流量。写入成功表示主控已保存，节点同步在后台完成。

## 4. 服务器与流量

`GET servers` 返回编号、显示名、地区、最近上报时间和当前连接状态。未上报时 `last_seen_at` 可为 `null`。不返回服务器地址或安装命令。

```json
[{"id":7,"name":"A","region_code":"JP","last_seen_at":"2027-01-10T08:00:00Z","online":true}]
```

`GET traffic` 按每台服务器自己的重置日统计当前周期，通过 `server_id` 与服务器列表关联。单独授予流量权限即可取用数字。

```json
[{"server_id":7,"cycle_start":"2027-01-01","used_bytes":300,"quota_bytes":0,"rx_bytes":100,"tx_bytes":200,"mode":"both"}]
```

`rx_bytes` 为接收，`tx_bytes` 为发送，两者包含手动调整。`quota_bytes` 为周期额度，0 表示不限。`used_bytes` 已按计费方式计算，`both` 取两者之和，`up_only` 取发送，`down_only` 取接收，`max` 取较大值。请直接使用该结果，无需再加上用户流量。

## 错误处理

接口错误对象形如 `{"error":"missing scope: users.renew"}`。按 HTTP 状态处理，网关拦截或路径错误时可能返回空正文。

| 状态 | 含义和处理 |
| --- | --- |
| 400 | 缺字段、格式不符、无效套餐或日期超出 9999 年。修正输入后提交 |
| 401 | 密钥缺失、无效、撤销或已到期 |
| 403 | 当前密钥缺少所需权限 |
| 404 | 找不到用户。还要核对完整管理路径和请求来源 |
| 409 | 用户名重复，或续期时原时间已变化、账号长期有效。请先核对业务记录 |
| 500 / 503 | 数据库、写入或密钥查询异常，请检查主控日志。写请求先查结果再决定是否重试 |

只开放表中列出的业务操作。密钥的签发、撤销和管理员授权由主管理员在面板操作。
