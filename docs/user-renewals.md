# 用户续期与批量有效期变更

## 新用户的初始有效期

单人开户使用 `POST ./api/users`。勾选永久时发送 `never_expire: true`，手动指定天数时发送正整数 `expire_days`。两者都不依赖套餐默认值。

初始有效期留空或填 0 时，面板发送 `expire_days: 0` 和 `expected_default_expire_days`。后者是页面展示的套餐默认天数，0 代表永久。若提交时默认值已改变，服务端返回 HTTP 409，不创建账号。面板会重新加载套餐并保留表单，请核对后再提交。旧客户端省略该字段时仍继承写入时的默认天数。

## 已有用户的续期

管理面板在单人续期、批量续期和批量设为永久时发送可选字段 `expected_renewals`。该字段用用户 ID 作键，每项取自用户列表中的 `enabled` 和 `expire_at`。到期时间应原样回传，永久用户使用 `null`。不要通过 JavaScript 的 Date 对象重新序列化，避免丢失毫秒以下的精度。

单人请求使用 `POST ./api/users/{id}/renew`，提交 `days` 和该用户的状态。批量请求使用 `POST ./api/users/batch-action`。下面的请求会给两人续期 30 天，第二人会从永久改为限期并重新启用。

```json
{
  "action": "renew_days",
  "days": 30,
  "user_ids": [1, 2],
  "expected_renewals": {
    "1": { "enabled": true, "expire_at": "2030-01-01T00:00:00.123456789Z" },
    "2": { "enabled": false, "expire_at": null }
  }
}
```

- `renew_days` 从当前时间和原到期时间中较晚的时间开始计算，同时启用用户。
- `never_expire` 清除到期时间，同时启用用户。
- 提交状态后，服务端在写入事务内核对每个选中用户。状态缺失或与数据库不符时返回 HTTP 409，所有分块一起回滚。用户已删除时返回 HTTP 404。
- 未提交 `expected_renewals` 的旧客户端沿用原有行为。收到冲突、超时或不完整回包时，应刷新列表并核对实际结果，避免自动重试导致重复续期。
