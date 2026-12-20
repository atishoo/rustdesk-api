# 卡皮远控 API

本地账号以邮箱作为唯一登录标识，不再提供用户名登录。个人资料可修改昵称、上传头像；头像保存在 API 的 `data/avatars` 目录，请随 API 数据目录持久化。LDAP 密码登录同样按邮箱查询目录；外部 OAuth 自动注册要求提供有效邮箱，昵称默认取显示名或邮箱前缀。

[English Doc](README_EN.md)

本仓库提供 Go API 和内置 Web Client。管理控制台由 [rustdesk-web](https://github.com/atishoo/rustdesk-web) 独立构建和发布。


<div align=center>
<img src="https://img.shields.io/badge/golang-1.23-blue"/>
<img src="https://img.shields.io/badge/gin-v1.9.0-lightBlue"/>
<img src="https://img.shields.io/badge/gorm-v1.25.7-green"/>
<img src="https://img.shields.io/badge/swag-v1.16.3-yellow"/>
<img src="https://goreportcard.com/badge/github.com/lejianwen/rustdesk-api/v2"/>
<img src="https://github.com/lejianwen/rustdesk-api/actions/workflows/build.yml/badge.svg"/>
</div>

## 搭配[lejianwen/rustdesk-server]使用更佳。
> [lejianwen/rustdesk-server]fork自 RustDesk Server 上游仓库
> 1. 解决了使用API链接超时问题
> 2. 可以强制登录后才能发起链接
> 3. 支持客户端websocket



# 特性

- PC端API
    - 个人版API
    - 登录
    - 地址簿
    - 授权登录
      - 支持`github`, `google` 和 `OIDC` 登录，
      - 支持`web后台`授权登录
      - 支持`LDAP`(AD和OpenLDAP已测试), 在管理控制台服务配置中启用
    - i18n
- Web Admin
    - 用户管理
    - 设备管理
    - 地址簿管理
    - 标签管理
    - OAuth 管理
    - 服务配置（含 LDAP）
    - 登录日志
    - 链接日志
    - 文件传输日志
    - 快速使用web client
    - i18n
    - 为单台设备创建 Web Client 分享链接
    - server控制(一些官方的简单的指令 [WIKI](https://github.com/lejianwen/rustdesk-api/wiki/Rustdesk-Command))
- Web Client
    - 自动获取API server
    - 自动获取ID服务器和KEY
    - 自动获取地址簿
    - 接收者登录后可通过分享链接远程连接指定设备
- CLI
    - 重置管理员密码

## 功能


### API 服务 
基本实现了PC端基础的接口。支持Personal版本接口。

配置本部署的 API 地址后，在客户端账户页面登录。客户端通过 `GET /api/peers` 获取当前账号下可按设备 ID 唯一定位的设备。此接口对管理员同样生效。管理员可在管理控制台管理全站设备。

远程 Computer Use 的 HTTPS 配置、设备登记和真机验收见 [远程 Computer Use](docs/COMPUTER-USE-ZH.md)。

### IP 归属地

API 使用 [ip2region 官方 Go 实现](https://github.com/lionsoul2014/ip2region/tree/cba49ef11b4051bc25334a3c5712715d636de90d/binding/golang)离线查询 IPv4 和 IPv6，不请求第三方定位服务。登录日志、连接审计、文件审计及设备最近心跳在写入 IP 时同步保存归属地，控制台直接展示保存的值。黑白名单、流量统计、IP 封禁和 IP 变更命令中的地址也会保存至 `ip_locations` 并显示归属地。服务器地址、可信代理和直连目标仍按连接配置处理。

归属地包括数据库提供的国家、省、市和运营商；内网和本机地址单独标注，无效或未收录的地址显示“未知”，空地址不生成地区。审计保留客户端上报的 IP，登录及心跳沿用可信代理配置后的请求 IP。现有记录不回填。

新数据库首次启动时按当前模型建表。已有数据库启动时不自动改表，也不按版本执行结构升级；已有部署需要单独补齐缺失的结构；不修改 `versions`，不转换、回填旧记录。

`gin.resources-path` 指向的目录须包含 `ip2region/ip2region_v4.xdb` 和 `ip2region/ip2region_v6.xdb`，缺失或格式错误时 API 拒绝启动。标准构建与镜像会随 `resources` 打包这两个文件。启动时验证并全量载入（约 46 MiB），所有请求复用同一查询器；更新数据库后重启 API 生效。

当前 Go 依赖和两个 XDB 均固定于上游提交 `cba49ef11b4051bc25334a3c5712715d636de90d`。数据来自该提交的 `data/`，许可见 `resources/ip2region/LICENSE.md`（Apache-2.0 或 MIT）。更新时从同一官方版本同时替换 IPv4、IPv6 文件并验证查询结果。当前 SHA-256：

- `ip2region_v4.xdb`：`4ed5d3398f0a72346a6cec780c57601bb6977fa4f29e9682cd60a66e3478c542`
- `ip2region_v6.xdb`：`1f0be1ffbbc3e4eeef10f354e01355f22f57ec649a496a17fd602539f3d384c1`

### 同账号设备免输密码

在 `capylink.device-credential-key` 配置独立的 32 字节加密密钥（标准 Base64 编码），或设置 `CAPYLINK_API_CAPYLINK_DEVICE_CREDENTIAL_KEY`。例如使用 `openssl rand -base64 32` 生成。留空时关闭此功能，格式错误时 API 拒绝启动。

使用本仓库的 Compose 部署时，仅更新镜像仍默认关闭免输密码。按以下步骤启用：

1. 执行一次 `openssl rand -base64 32`，将结果保存到 Compose 同目录的 `.env`：`CAPYLINK_API_CAPYLINK_DEVICE_CREDENTIAL_KEY=生成的密钥`。后续部署继续使用此值。
2. 两端原生 App 都更新到包含同账号免密功能的版本，配置同一部署的 API 地址（支持 HTTP 和 HTTPS）和正确的 ID Server 公钥。
3. 执行 `docker compose up -d --force-recreate capylink-api`，重建 API 容器以应用配置。
4. 两端 App 登录同一账号；升级前已登录的 App 先退出账号再重新登录。被控端首次凭据刷新成功（最多约 30 秒）后即可连接，并可关闭 GUI，保持后台服务运行。仅在 Web 控制台登录不能代替 App 登录。

被控端目前支持新版 Flutter 桌面 App 和 Android App；旧版 Sciter 客户端（包括 Windows 32 位版本）不会上传凭据。账号能登录不代表已启用设备免输密码。

两端原生 App 须指向同一部署，并配置正确的 ID Server 公钥。登录同一账号、设备 ID 与 UUID 完整且已确认归属后，被控端为该账号生成独立随机连接凭据，API 使用 AES-256-GCM 加密后保存到上传设备的登录会话。它不读取或修改设备永久密码。连接时根据账号归属、完整设备身份、设备公钥和当前挑战盐取得凭据，继续遵循被控端的连接确认、权限和 2FA 设置。

App 登录后将账号状态同步给被控端后台服务，由后台每 30 秒刷新凭据；API 与被控端的授权租约均为 90 秒。关闭 GUI 不会停止后台续期。退出账号时，被控端立即清除本地凭据，并尝试删除云端密文；后台停止、网络中断或账号失效导致无法续期时，凭据最多再有效 90 秒。后台将账号授权加密保存，并绑定当前部署及设备 ID/UUID；在同一 OS 账号和后台配置作用域内，后台重启后会重新向 API 验证，成功后才恢复免密租约，无需打开 GUI。退出账号会清除持久授权，部署或设备身份改变后不会复用原授权。退出或撤销上传会话、删除设备、修改设备 ID/UUID 后，API 不再提供该会话的凭据。已下发的副本无法远程销毁，控制端只在当前连接内存中使用，失效由被控端租约控制。

这些接口支持 HTTP 和 HTTPS。API 加密密钥只用于服务端保存密文；更换密钥后，在线 App 重新上传才会恢复免输密码。

原生桌面的“最近连接同步到地址簿”由后台统一提交和重试。启用该选项后，关闭主界面不会停止已登记的同步任务；仍运行的远程会话会继续将本用户的最近记录送入后台，网络恢复后补交待办。后台加密保存待同步记录，不读取其他 OS 用户的最近连接目录；退出或更换账号、部署后不复用原待办。个人地址簿按完整连接目标匹配已有记录，同步设备资料和已记住的密码哈希，保留原有标签与别名，不自动添加新目标。Android、Web 与 iOS 沿用各自现有同步路径。

### Web Admin:

* 管理控制台在配套的 Web 仓库中构建。[capylink-web](https://github.com/atishoo/rustdesk-web)

* 控制台入口为 Web 服务的 `http://<your server>[:port]/_admin/`。
* 初次安装不会预置管理员账号。开启注册后，首个完成邮箱验证码注册的账号会自动成为超级管理员。

1. 管理员可通过侧栏管理用户、设备、地址簿及服务配置。
2. 普通用户可查看个人设备、地址簿、分享记录和登录日志。
3. 每个账号可以创建多个个人地址簿，分别管理设备。
4. 可以从控制台直接打开 Web Client 连接设备。
5. 每条分享链接只对应一台设备。接收者登录后可使用链接连接该设备，无法通过链接访问整个地址簿。
6. Oauth,支持了`Github`, `Google` 以及 `OIDC`, 需要创建一个`OAuth App`，然后配置到后台
    - 对于`Google` 和 `Github`, `Issuer` 和 `Scopes`不需要填写.
    - 对于`OIDC`, `Issuer`是必须的。`Scopes`是可选的，默认为 `openid,profile,email`. 确保可以获取 `sub`,`email` 和`preferred_username`
    - `github oauth app`在`Settings`->`Developer settings`->`OAuth Apps`->`New OAuth App`
      中创建,地址 [https://github.com/settings/developers](https://github.com/settings/developers)
    - `Authorization callback URL`填写`http://<your server[:port]>/api/oidc/callback`
      ，比如`http://127.0.0.1:21114/api/oidc/callback`
7. 登录日志
8. 链接日志
9. 文件传输日志
10. 服务配置与命令

    - **服务配置**：在侧栏打开“服务配置”，核对 API、ID Server、Relay Server、应用和 LDAP 配置。
    - **大模型配置**：在“服务设置”中可同时配置多个服务商。自定义服务按 Chat Completions、Responses 和 Anthropic Messages 分开配置。可从服务商目录检测模型，也可手动添加模型 ID，并设置显示名称、每百万 Token 输入和输出积分及展示顺序。收费对话先预扣积分，再按上游用量合计向上取整结算，成功后才显示回复。已经收到模型输出但上游缺少用量时，缺少的部分按预扣所用的预算计算。实际费用超出可用积分时会退回预扣，并提示积分不足。登录用户可从桌面墙右下角打开对话并选择已配置的模型。自定义服务及 Ollama 只填主机地址时自动使用 `/v1`，显式填写的路径直接使用。API 地址须能从 API 进程访问，有 API Key 时使用 HTTPS。
    - **简单命令**：打开“服务命令” → “简单”，通过表单读取或设置服务参数。
    - **高级命令**：打开“服务命令” → “高级”，选择目标服务、发送命令并管理自定义命令。

11. **LDAP 支持**。在管理控制台的服务配置中配置 LDAP 后，可以用目录邮箱登录。启用 LDAP 或修改已启用的配置时，使用 LDAP 用户搜索范围之外的本地管理员登录，并输入其当前密码验证。同步会应用目录管理员组的权限撤回，包括仅剩一个管理员的情况。LDAP 凭据验证通过后，如果组权限查询或同步失败，本次登录会被拒绝。

设备由 App 连接本服务后注册、上报产生；管理控制台只维护已上报设备的别名，不提供手工新增或 CSV 导入、导出。个人设备标签仍由所属账号管理。

### Web Client:

网页远程和分享入口随 API 一同提供。发起远程连接前须登录账号。

控制台的“远程”页使用 Canvas 控制在线设备，支持单台、多台及全屏。控制台可部署在独立静态站点。将 Web 构建变量 `VITE_API_BASE_URL` 设为 API 服务器地址（例如 `https://api.example.com`），并确保浏览器能从该 API 站点访问 `/webclient/` 下的远控核心和音视频解码资源。API 允许跨域加载这些静态文件。

远控核心每次连接前向登录使用的管理 API 核对会话、服务地址和公钥，再读取该会话和设备路由下记住的密码。信令优先使用 `ws_host`，未配置时使用 `id_server`。核对通过后，WS 和 WSS 信令均可携带账号令牌，最终发给中继的请求不携带账号令牌。

控制台与 API 的远程资源需配套更新。`resources/web/js/src/remote.ts` 是原生页面使用的多会话入口，`crypto.ts` 提供普通入口与多会话入口共用的密码学操作，协议只在 `Connection` 中维护。执行 `resources/web/js` 下的 `npm run build` 会同时生成 `remote.js`、旧入口 `index.js`、共享连接块和 `vendor.js`；发布时同步首页及 Service Worker 缓存版本。普通 `/webclient/` 与分享入口沿用各自的启动流程。

控制台内的 Canvas 复用当前控制台登录。单独打开普通 Web Client 时，请在该页面登录，登录后自动同步 ID Server、公钥和地址簿。

内置 `/webclient/` 通过页面同源访问登录和账号配置。反向代理部署时，在同一域名转发 `/webclient/`、`/webclient-config/` 和 `/api/`。使用受管入口时，还需转发 `/config/server` 和 `/me/devices/device-credential`。

分享链接默认在 Web Client 同源访问 `/api/shared-peer`。独立部署且未转发该路由时，设置 `capylink.webclient-share-api-server` 或 `CAPYLINK_API_CAPYLINK_WEBCLIENT_SHARE_API_SERVER` 为实际 API 基础地址，例如 `https://api.example.com/capylink`。独立 Web Client 还须提供或转发 `/webclient-config/index.js`，以加载该 API 的兑换配置。

### Swagger 接口文档

发布流程会生成文档。API 默认关闭以下两个入口及其 JSON 文件，访问返回 404。如需查看，在配置文件设置 `app.show-swagger: 1`，或设置环境变量 `CAPYLINK_API_APP_SHOW_SWAGGER=1` 后重启 API。使用配套 Compose 时，把该变量写入 `.env` 后执行 `docker compose up -d capylink-api`。

1. 后台文档 `<your server[:port]>/docs/swagger/index.html`
2. PC端文档 `<your server[:port]>/swagger/index.html`
   ![api_swag](docs/api_swag.png)

### CLI

```bash
# 查看帮助
./apimain -h
```

#### 重置管理员密码
```bash
./apimain reset-admin-pwd <pwd>
```

## 安装与运行

### 相关配置

* [配置文件](./conf/config.yaml)
* 参考`conf/config.yaml`配置文件，修改相关配置。
* 如果`gorm.type`是`sqlite`，则不需要配置mysql相关配置。
* 语言如果不设置默认为`zh-CN`

OAuth 配置新增 `proxy_url` 后，已有数据库需要由部署者手动为 `oauths` 表补充 `proxy_url TEXT` 字段。新数据库会按当前模型创建该字段。

在管理控制台打开“服务配置 → LDAP 配置”填写目录连接和用户映射，保存后即时生效。新数据库会初始化 LDAP 表和账号字段。已有部署需要在启动新版 API 前，按当前模型补齐 `ldap_settings`、`ldap_account_verifications` 表和 `users.ldap_synced`、`users.ldap_permission_revision` 字段，再从页面录入 LDAP 参数。 [LDAP 模型](./model/ldapSetting.go) · [账号模型](./model/user.go)

新数据库会创建大模型配置表 `llm_settings`。服务商名称 `name` 唯一，请求规范 `provider` 可重复。沿用已有数据库的部署须按当前模型调整表结构，并为 `users` 表补齐 `llm_reserved_points`、`llm_reservation_id` 和 `llm_reservation_expiry`。 [大模型配置模型](./model/platformSetting.go) · [账号模型](./model/user.go)

未结算的积分预扣会在最后一次续租约 7 分钟后过期。API 启动、管理员读取或调整积分、用户再次发起收费对话时，会把已过期的预扣退回账号。正在运行的对话会随模型输出续租。

保存模型配置时，服务商与 API 地址相同且请求省略 `api_key`，会沿用已保存的密钥。允许无密钥的服务商可通过 `"api_key": ""` 清除密钥。

控制台按业务模块提供接口，例如 `POST /auth/login`、`GET /users/me`、`GET /devices` 和 `GET /me/devices`。原生客户端和 Computer Use 保留 `/api/` 前缀。上述接口允许任意 HTTP(S) 站点跨域调用，无需登记域名。接口仍执行登录、令牌和权限校验。跨域访问不使用 Cookie 凭据，`Origin: null` 不受信任。`app.admin-origins` 仅用于 WebAuth 和外部 OAuth 的可信回跳来源。

启用第三方 OAuth 登录时，API 默认直接访问 OAuth 提供商。若某个提供商需要 HTTP(S) 出站代理，可在该提供商的 OAuth 配置中填写 `proxy_url`。

原生客户端的 WebAuth 和首次 OAuth 绑定默认打开 `capylink.api-server` 下的 `/_admin/`。控制台使用独立域名时，将 `app.admin-url` 设为完整入口，例如 `https://console.example.com/_admin/`。仅设置 `app.admin-origins` 不会改变该入口。

管理端 OAuth 请求须携带绝对 `redirect_url`，其来源须与请求来源一致，并与 `app.admin-url` 或 `capylink.api-server` 同源，或列入 `app.admin-origins`。同源反向代理需保留原始 `Host`，将 `X-Forwarded-Proto` 设为公网协议，并在 `gin.trust-proxy` 或 `CAPYLINK_API_GIN_TRUST_PROXY` 中登记 API 的直接代理地址。

Web Client 连接统一要求登录。分享链接仍可创建，但打开链接的用户必须登录；ID Server 会收到登录令牌，配置共享 JWT 密钥后可校验令牌中的账号身份。

### 环境变量
环境变量和配置文件`conf/config.yaml`中的配置一一对应，变量名前缀是`CAPYLINK_API`，服务配置段使用 `CAPYLINK_API_CAPYLINK_*`。SQLite 数据库统一使用 `data/capylinkapi.db`。
下面表格并未全部列出，可以参考`conf/config.yaml`中的配置。

| 变量名                                                    | 说明                                                                             | 示例                           |
|--------------------------------------------------------|--------------------------------------------------------------------------------|------------------------------|
| TZ                                                     | 时区                                                                             | Asia/Shanghai                |
| CAPYLINK_API_LANG                                      | 语言                                                                             | `en`,`zh-CN`                 |
| CAPYLINK_API_APP_WEB_SSO                               | 启用 WebAuth 登录，默认关闭。配套 Compose 的 `.env` 使用同名变量 | `true` |
| CAPYLINK_API_APP_ADMIN_URL                             | 原生授权的控制台完整入口，默认使用 API 公网地址下的 `/_admin/` | `https://console.example.com/_admin/` |
| CAPYLINK_API_APP_ADMIN_ORIGINS                         | 额外的 WebAuth 和外部 OAuth 可信回跳来源，多个用英文逗号分隔，默认为空 | `http://127.0.0.1:5174` |
| CAPYLINK_API_APP_SHOW_SWAGGER                          | 是否可见swagger文档;`1`显示，`0`不显示，默认`0`不显示                                            | `1`                          |
| CAPYLINK_API_APP_TOKEN_EXPIRE                          | token有效时长                                                                      | `168h`                       |
| CAPYLINK_API_APP_CAPTCHA_THRESHOLD                     | 验证码触发次数，-1 不启用，0 一直启用。正数表示失败次数阈值，同时启用封禁时必须小于封禁阈值 | `-1` |
| CAPYLINK_API_APP_BAN_THRESHOLD                         | 同一 IP 在 10 分钟内登录失败达到阈值后，限制其密码登录及相关选项和验证码请求 30 分钟。已建立的会话与设备心跳可继续使用，0 表示关闭 | `10` |
| CAPYLINK_API_SMTP_HOST                                 | SMTP 服务器地址                                                                  | `smtp.aliyun.com`           |
| CAPYLINK_API_SMTP_USER                                 | SMTP 用户名                                                                      | `easyvcode@aliyun.com`      |
| CAPYLINK_API_SMTP_PASSWORD                             | SMTP 密码                                                                        |                               |
| CAPYLINK_API_SMTP_PORT                                 | SMTP 端口                                                                        | `465`                       |
| CAPYLINK_API_SMTP_CRYPTO                               | SMTP 加密方式，465 端口使用 `ssl`                                                | `ssl`                       |
| -----ADMIN配置-----                                      | ----------                                                                     | ----------                   |
| -----GIN配置-----                                        | ----------                                                                     | ----------                   |
| CAPYLINK_API_GIN_TRUST_PROXY                           | 信任的代理 IP 列表，以 `,` 分隔，默认为空。反向代理部署时填入实际代理地址，登录保护才能按客户端 IP 分别计数 | 192.168.1.2,192.168.1.3 |
| -----GORM配置-----                                       | ----------                                                                     | ---------------------------  |
| CAPYLINK_API_GORM_TYPE                                 | 数据库类型sqlite或者mysql，默认sqlite                                                    | sqlite                       |
| CAPYLINK_API_GORM_MAX_IDLE_CONNS                       | 数据库最大空闲连接数                                                                     | 10                           |
| CAPYLINK_API_GORM_MAX_OPEN_CONNS                       | 数据库最大打开连接数                                                                     | 100                          |
| -----MYSQL配置-----                                      | ----------                                                                     | ----------                   |
| CAPYLINK_API_MYSQL_USERNAME                            | mysql用户名                                                                       | root                         |
| CAPYLINK_API_MYSQL_PASSWORD                            | mysql密码                                                                        | 111111                       |
| CAPYLINK_API_MYSQL_ADDR                                | mysql地址                                                                        | 192.168.1.66:3306            |
| CAPYLINK_API_MYSQL_DBNAME                              | mysql数据库名                                                                      | capylink                     |
| CAPYLINK_API_MYSQL_TLS                             | 是否启用TLS, 可选值: `true`, `false`, `skip-verify`, `custom` | `false`                      |
| -----卡皮远控配置-----                                   | ----------                                                                     | ----------                   |
| CAPYLINK_API_CAPYLINK_ID_SERVER                        | 卡皮远控的id服务器地址                                                               | 192.168.1.66:21116           |
| CAPYLINK_API_CAPYLINK_RELAY_SERVER                     | 卡皮远控的relay服务器地址                                                            | 192.168.1.66:21117           |
| CAPYLINK_API_CAPYLINK_API_SERVER                       | 卡皮远控的api服务器地址                                                              | http://192.168.1.66:21114    |
| CAPYLINK_API_CAPYLINK_KEY                              | 卡皮远控的key                                                                   | 123456789                    |
| CAPYLINK_API_CAPYLINK_WEBCLIENT<br/>_MAGIC_QUERYONLINE | Web client v2 中是否启用新的在线状态查询方法; `1`:启用,`0`:不启用,默认不启用                            | `0`                          |
| CAPYLINK_API_CAPYLINK_WS_HOST                          | 自定义Websocket Host                                                              | `wss://192.168.1.123:1234`   |
| ----JWT配置----                                          | --------                                                                       | --------                     |
| CAPYLINK_API_JWT_KEY                                   | 用于校验 ID Server 登录令牌的自定义 JWT KEY；为空则不启用 JWT 校验 |                              |
| CAPYLINK_API_JWT_EXPIRE_DURATION                       | JWT有效时间                                                                        | `168h`                       |


### 运行

#### 单独运行 API 容器

以下命令只运行 API 和内置 Web Client。需要管理控制台时，请使用下方的 Compose 部署。

```bash
docker run -d --name capylink-api -p 21114:21114 \
  -v /data/capylink/api:/app/data \
  -e TZ=Asia/Shanghai \
  -e CAPYLINK_API_LANG=zh-CN \
  -e CAPYLINK_API_CAPYLINK_ID_SERVER=192.168.1.66:21116 \
  -e CAPYLINK_API_CAPYLINK_RELAY_SERVER=192.168.1.66:21117 \
  -e CAPYLINK_API_CAPYLINK_API_SERVER=http://192.168.1.66:21114 \
  -e CAPYLINK_API_CAPYLINK_KEY="$CAPYLINK_API_CAPYLINK_KEY" \
  ghcr.io/atishoo/capylink-api:ultrapro
```

#### 使用发布包

从[发布页](https://github.com/atishoo/rustdesk-api/releases)下载对应平台的 API 包。管理控制台请按 [Web 部署说明](https://github.com/atishoo/rustdesk-web#构建与部署)单独运行。

#### 源码安装

1. 克隆仓库
   ```bash
   git clone https://github.com/atishoo/rustdesk-api.git
   cd rustdesk-api
   ```

2. 安装依赖

    ```bash
    go mod tidy
    #安装swag，如果不需要生成文档，可以不安装
    go install github.com/swaggo/swag/cmd/swag@latest
    ```

3. 如需独立镜像，在 API 仓库根目录构建。
    ```bash
    docker build -f Dockerfile.dev -t capylink-api:local .
    ```

4. 运行
    ```bash
    #直接运行
    go run cmd/apimain.go
    #或者使用generate_api.go生成api并运行
    go generate generate_api.go
    ```
   > 注意：使用 `go run` 或编译后的二进制时，当前目录下必须存在 `conf` 和 `resources`
   > 目录。如果在其他目录运行，可通过 `-c` 和环境变量
   > `CAPYLINK_API_GIN_RESOURCES_PATH` 指定绝对路径，例如：
   > ```bash
   > CAPYLINK_API_GIN_RESOURCES_PATH=/opt/capylink-api/resources ./apimain -c /opt/capylink-api/conf/config.yaml
   > ```
5. 编译，如果想自己编译,先cd到项目根目录，然后windows下直接运行`build.bat`,linux下运行`build.sh`,编译后会在`release`
   目录下生成对应的可执行文件。直接运行编译后的可执行文件即可。

6. 本地联调可执行 `docker compose -f docker-compose-dev.yaml up --build` 启动 API，在 [Web 仓库](https://github.com/atishoo/rustdesk-web) 运行 `npm ci && npm run dev`。访问 `http://127.0.0.1:5174`，首个通过邮箱验证注册的账号将成为超级管理员。

#### 使用 Compose 部署 API 和管理控制台

[生产 Compose](./docker-compose.yaml) 分别运行 `ghcr.io/atishoo/capylink-api:ultrapro` 和 `ghcr.io/atishoo/capylink-web:ultrapro`。Web 容器的 Nginx 对外提供 `21114` 端口，首页跳转到 `/_admin/`，其余服务路径（包括 `/auth/`、`/devices`、`/api/`、`/webclient/`、`/webclient-config/`、`/upload/`）按原路径转发给内网 API。API 本身不再提供控制台页面。ID Server 和 Relay Server 仍使用独立的 `ghcr.io/atishoo/capylink-server:ultrapro` 镜像。

同源反代需要用 `VITE_API_BASE_URL=/` 构建 Web。当前 Web 仓库的 `.env.production` 使用固定的跨域地址，修改 Nginx 上游无法切换该地址。在 Web 仓库执行 `docker build --build-arg VITE_API_BASE_URL=/ -t capylink-web:local .`，再在 Compose 同目录的 `.env` 中填写以下配置。私有镜像需先执行 `docker login ghcr.io`。

```dotenv
CAPYLINK_WEB_IMAGE=capylink-web:local
CAPYLINK_ID_SERVER=desk.example.com:21116
CAPYLINK_RELAY_SERVER=desk.example.com:21117
CAPYLINK_API_SERVER=https://desk.example.com
CAPYLINK_API_CAPYLINK_KEY=替换为独立hbbs的完整公钥
```

`CAPYLINK_API_SERVER` 填浏览器和客户端访问的公网入口，保留非默认端口。公钥须保留末尾的 `=`。直接使用 HTTP 时，例如 `http://192.168.1.66:21114`。如由前置代理终止 HTTPS，请将请求转发到 Web 的 `21114`，保留原始 Host，覆盖 `X-Forwarded-Proto` 和 `X-Forwarded-For`，并将 `CAPYLINK_TRUSTED_PROXY` 设为 Web 实际看到的前置代理 IP。该代理入口应仅允许前置代理访问。

Web 与 API 分机部署时，在 Web 的 Compose `.env` 或容器环境中设置 `CAPYLINK_API_UPSTREAM=10.0.0.8:21114`，替换为 API 的内网主机和端口。使用同源反代时，构建 Web 前设置 `VITE_API_BASE_URL=/`。

控制台和 Canvas 网页远程均支持跨域直连。需另行对外提供 API 地址，配套 Compose 默认只发布 Web 端口。在 `.env` 设置 `CAPYLINK_API_SERVER=https://api.example.com` 和 `CAPYLINK_ADMIN_URL=https://console.example.com/_admin/`，构建 Web 时设置 `VITE_API_BASE_URL=https://api.example.com`。详见 [Web 的 API 地址配置](https://github.com/atishoo/rustdesk-web/blob/ultrapro/README.md#api-地址配置)。

API 只信任 Web 容器的固定地址。默认网段为 `172.30.211.0/24`，如有冲突可设置 `CAPYLINK_NETWORK_PREFIX`，例如 `172.25.10`。使用自有网关时，也可只将 `/`、`/_admin` 和 `/_admin/` 下的请求交给 Web，其余请求直接交给 API，并将 API 的 `gin.trust-proxy` 设为实际网关地址。

```bash
docker compose up -d
# 重新构建本地镜像后，仅更新控制台
docker compose up -d --no-deps capylink-web
# 仅更新 API
docker compose up -d --no-deps --pull always capylink-api
```

Web 容器也承担反向代理，重建时公网入口会短暂中断。通过 `CAPYLINK_WEB_IMAGE` 和 `CAPYLINK_API_IMAGE` 可分别指定带标签或摘要的完整镜像名。控制台标题和原生客户端协议在 Web 仓库配置。变更远程核心接口时需选用与 API 配套的控制台版本。

启用 JWT 时，API 与独立 hbbs 须设置相同的 `CAPYLINK_API_JWT_KEY`。hbbs 未设置该值时只检查令牌非空，API 未设置时 hbbs 会拒绝所有登录令牌。

## 其他

- [WIKI](https://github.com/lejianwen/rustdesk-api/wiki)
- [链接超时问题](https://github.com/lejianwen/rustdesk-api/issues/92)
- [修改客户端ID](https://github.com/abdullah-erturk/RustDesk-ID-Changer)
- [webclient来源](https://hub.docker.com/r/keyurbhole/flutter_web_desk)


## 鸣谢

感谢所有做过贡献的人!

<a href="https://github.com/lejianwen/rustdesk-api/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=lejianwen/rustdesk-api" />
</a>

## 感谢你的支持！如果这个项目对你有帮助，请点个⭐️鼓励一下，谢谢！

[lejianwen/rustdesk-server]: https://github.com/lejianwen/rustdesk-server
