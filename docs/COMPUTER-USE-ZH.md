# Computer Use 远程调用接口

目标设备在已登录的普通权限 Capylink 主界面中运行 Computer Use。客户端通过校验证书的 HTTPS 轮询，使用设备私钥签署 `/poll`、`/result` 和 `/cancel`，并复用本机 MCP 执行器处理请求。截图和控件结果通过同一 HTTPS API 回传。

## 部署

在目标电脑以登录桌面的普通用户启动 Capylink，配置自托管 HTTPS API 并登录目标账号。用同一用户执行 `capylink --computer-use --device-identity` 获取设备 ID、UUID 和 Ed25519 公钥。部署管理员通过可信渠道核对这三个值，把它们与设备所属账号的数字 ID 一起写入 API 配置，然后重启 API。

```yaml
capylink:
  computer-use-devices:
    - device-id: "目标设备 ID"
      device-uuid: "目标设备 UUID"
      owner-id: 123
      public-key: "设备导出的 Base64 公钥"
```

客户端的 API 地址使用可信 HTTPS 证书。API 在反向代理后运行时，将该代理配置为 `gin.trust-proxy`，并由代理覆盖 `X-Forwarded-Proto`，只向 HTTPS 调用方开放 Computer Use 路径。设备和 API 的时钟需要保持同步。更换设备密钥或所有者时，由部署管理员重新核对和登记。

远程 Computer Use 默认关闭。用登录桌面的普通用户执行 `capylink --computer-use --enable-remote` 并重新打开主界面，授权当前配置的部署。若首次导出时尚无设备密钥，先执行启用命令并重新打开主界面，再导出和登记公钥。设备未登记或 API 返回鉴权拒绝后，重新打开主界面或重新登录以恢复轮询。执行 `capylink --computer-use --disable-remote` 可关闭远程执行。macOS 还需要开启本机 Computer Use 桥接并在窗口中批准远程会话。

## 调用

调用方使用已有账号令牌访问 API。每个 MCP 会话生成一个新的 `caller_session` UUID，并在该会话的每次请求中携带。请求同时包含目标 `device_id`、`device_uuid` 和标准 MCP JSON-RPC 请求。

```http
POST /api/computer-use/request
Authorization: Bearer <account-token>
Content-Type: application/json
```

```json
{
  "device_id": "目标设备 ID",
  "device_uuid": "目标设备 UUID",
  "caller_session": "5b6239ce-4c1f-4713-a03d-3699ec98487f",
  "request": {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {
      "name": "list_apps",
      "arguments": {}
    }
  }
}
```

接口同步等待目标设备处理并返回 MCP JSON-RPC 响应。先发送 `initialize` 和 `tools/list`，再按同一设备顺序发送 `get_app_state`、动作和 `end_session`。每台设备同时处理一个请求。远程 `snapshot_id` 是字符串，动作必须使用同一调用方会话最近返回的值。会话切换、重建或空闲两分钟后需要重新观察。macOS 会结束上一会话的批准，再为新会话显示标明远程来源的授权弹窗。JSON-RPC 请求 ID 可以是字符串，或介于 `-(2^53-1)` 与 `2^53-1` 之间的整数。

设备所有者和管理员可以操作已登记且仍归属登记账号的设备。API 在交付前再次核对调用方权限。关闭桌面主窗口会停止轮询并结束远程 Computer Use 会话。API 以最近 45 秒内通过认证的轮询为在线依据。结果上传重试受原请求的截止时间约束，客户端再次领到同一个请求时会重传首次结果。动作超时后，应先重新观察桌面状态再决定是否重试。

## 真机验收

### API 联调

- [ ] 准备一台已登录 API 账号的 macOS、Windows 或 Linux 设备，确认设备的 `device_id`、`device_uuid` 和在线状态。
- [ ] 使用同一账号令牌调用 `initialize`、`tools/list` 和 `list_apps`，确认响应来自目标设备。
- [ ] 对两个后台窗口分别执行 `get_app_state`、`click` 和 `type_text`，确认动作进入指定窗口，前台窗口不被切换。
- [ ] 使用 `snapshot_id` 过期或重复发送动作，确认客户端拒绝旧观察结果。
- [ ] 并发发送两个请求，确认同一设备只有一个请求成功排队，另一个收到会话占用错误。
- [ ] 让目标设备离线、注销 API 账号或断开 API Server，确认调用方分别收到离线或超时错误。
- [ ] 使用无权账号和其他设备的 `device_uuid`，确认 API 返回拒绝结果。
- [ ] 确认明文 HTTP、无效证书和未登记设备公钥均无法使用 Computer Use。
- [ ] 保持客户端远程功能关闭，确认设备没有发送 Computer Use 轮询。启用后只允许经应用配置的代理访问 API，确认轮询和结果上传正常。
- [ ] 让一次结果上传超时，确认设备再次领到同一请求时只重传首次结果，并能继续领取新请求。
- [ ] 在请求等待交付时撤销调用方令牌，确认请求以权限拒绝结束，设备没有收到该动作。
- [ ] 在等待长轮询时注销、切换部署或打开 `stop-service`，确认返回的旧请求未派发到桌面。
- [ ] 让设备所有者和管理员交错使用两个 `caller_session`，确认任一会话的 `snapshot_id` 无法用于另一个会话，且恢复后需要重新观察。

### 平台验收

- [ ] Windows 和 Linux 保留一个普通远控子窗口并关闭主窗口，确认普通远控继续运行、Computer Use 停止轮询、在线状态在 45 秒内到期。重新打开主窗口，确认轮询恢复，动作需要先重新观察。
- [ ] Linux 同一用户打开两个主实例，确认观察和后续动作由同一个执行器处理。关闭该实例的主窗口，确认另一个实例接手轮询。
- [ ] macOS 14 或更新版本确认本机和远程授权弹窗的来源不同，并验证辅助功能和屏幕录制权限。远程调用方断开两分钟后，本机 MCP 能申请会话。交错切换远程调用方时，新会话能收到独立授权弹窗。
- [ ] Windows 安装版保持系统服务运行，在登录桌面用普通权限打开主界面，确认设备能轮询且动作由该用户进程执行。确认管理员窗口返回 `background_unavailable`，标题重复时必须使用 `window:<handle>`。
- [ ] Linux 安装服务后，确认自动重开的主界面能接收请求。X11 验证窗口截图、AT-SPI 控件操作和软件光标。Wayland 验证 AT-SPI 控件操作，并确认软件光标在此环境下的表现。
- [ ] 在窗口 A 持续输入和移动鼠标，同时通过远程 Computer Use 操作窗口 B，确认 A 的输入和前台焦点保持正确。
- [ ] 回归普通远控的「显示我的光标」功能。
