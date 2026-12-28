# 邮箱接入

管理员在侧栏「邮箱」中管理邮箱服务和收件箱。此模块提供收信能力，可配合现有浏览器 OAuth 登录手动读取验证码。

## 支持的服务

| 类型 | 服务 | 接入方式 |
| --- | --- | --- |
| `cloudflare_temp_email` | CloudflareTempMail | 创建邮箱、接入已有地址 |
| `cloudmail_gen` | CloudMailGen | 创建邮箱、接入已有地址 |
| `moemail` | MoEmail | 创建邮箱 |
| `inbucket` | Inbucket | 创建邮箱、接入已有地址 |
| `duckmail` | DuckMail | 创建邮箱 |
| `gptmail` | GptMail | 创建邮箱、接入已有地址 |
| `tempmail_lol` | TempMail.lol | 创建邮箱 |
| `yyds_mail` | YYDSMail | 创建邮箱 |
| `ddg_mail` | DuckDuckGo Email Protection + Cloudflare 收件箱 | 创建转发别名 |
| `outlook_token` | Outlook / Hotmail | 接入已有邮箱凭证，Graph / IMAP 收信 |

1. 在「邮箱服务」添加连接，填写服务地址、域名和凭证，保存。
2. 在「收件箱」点击「接入邮箱」，选择创建或接入已有邮箱。可按邮箱、服务名或接入日期筛选，批量移除仅作用于本页勾选项。
3. 点击「收信」查看最近 20 封邮件；六位数字验证码可点击复制。开启「自动收信」后，页面可见时每 5 秒刷新，关闭弹窗后停止。

「仅注册失败或取消」筛选的是启用此功能后记录的未完成任务邮箱。历史邮箱不会被自动标记。移除前请确认不再需要本地收件凭证。

服务字段在页面提示中说明。域名可用逗号或换行分隔。修改连接时，密钥留空会保留原值；已有连接不能更换服务类型。停用连接后不能创建邮箱或收信。

## Outlook / Hotmail

邮箱凭证每行一条：

```text
email----password----client_id----refresh_token
```

密码列可留空，收信仅使用 `client_id` 和 `refresh_token`。接入邮箱时地址留空，会选择下一个尚未接入的地址；也可指定凭证中已有的地址。

`auto` 优先尝试 Microsoft Graph，失败后尝试 IMAP；也可单独选择协议。授权须包含所选协议的邮件读取权限。Microsoft 返回的新 `refresh_token` 会保存到该收件箱，即使后续读取邮件失败也会保留。

Graph 请求使用项目的全局代理；IMAP 使用 TLS 直连，默认 `outlook.office365.com:993`。移除收件箱会删除该收件箱已更新的凭证，重新接入前应确认持有有效的 refresh token。

## DuckDuckGo 转发

填写 DuckDuckGo Token、转发目标的 Cloudflare 收件服务地址与固定收件箱 JWT。转发规则需提前在 DuckDuckGo 中配置。本项目按完整收件地址过滤转发邮件；无法确认收件地址的邮件不会显示在别名收件箱中。

## 管理 API

以下接口均需要管理员 Bearer 密钥：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/api/mail/types` | 服务类型及配置字段 |
| GET / POST | `/api/mail/providers` | 服务列表 / 添加服务 |
| POST / DELETE | `/api/mail/providers/:id` | 修改 / 删除服务 |
| GET / POST | `/api/mail/mailboxes` | 邮箱列表 / 接入邮箱 |
| DELETE | `/api/mail/mailboxes` | 批量移除本地邮箱（请求体 `ids`） |
| DELETE | `/api/mail/mailboxes/:id` | 移除本地邮箱 |
| GET | `/api/mail/mailboxes/:id/messages` | 收信并提取验证码 |

创建服务请求包含 `name`、`type`、`enabled` 和 `config`（字符串键值对象）。接入邮箱请求包含 `provider_id`，可选 `username`（创建前缀）、`address`（已有地址）。

邮箱列表支持 `provider_id`、`query`（邮箱或服务名）、`failed_only=true` 和 RFC 3339 时间范围 `from`（含）、`before`（不含）。传入 `page` 或 `page_size` 启用分页，每页最多 100 条。两者都省略时仍返回全部匹配项。响应中的 `total` 是匹配总数，`provider_counts` 是各服务未筛选的邮箱总数。

服务配置和收件凭证保存在项目数据库，列表及创建响应不会返回密钥或 Token。删除服务同时删除其本地收件箱；移除操作不删除远端邮箱。邮件正文只以纯文本显示，不执行邮件中的 HTML 或脚本。

这些适配从旧 Python 版本迁移，外部服务的可用性和授权要求以实际服务为准。启用邮箱服务后，可在「自动注册」页面批量创建 ChatGPT 账号，见 [register.md](register.md)。
