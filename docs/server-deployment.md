# 服务器部署与邮箱使用

仓库：<https://github.com/WangXingFan/chatimage>。镜像：`ghcr.io/wangxingfan/chatimage:latest`，支持 Linux amd64 / arm64。

## 1. 安装 Docker

以下以 Ubuntu / Debian 服务器为例，已有 Docker Engine 和 Compose 插件可跳过。先安装 Git、curl、OpenSSL，再使用 Docker 官方安装脚本：

```bash
sudo apt-get update
sudo apt-get install -y git curl openssl ca-certificates
curl -fsSL https://get.docker.com -o get-docker.sh
sudo sh get-docker.sh
sudo systemctl enable --now docker
sudo docker compose version
```

后续命令以 root 执行；其他用户在 `docker` 命令前加 `sudo`。

## 2. 下载配置并启动

```bash
sudo mkdir -p /opt/chatimage
sudo chown "$(id -u):$(id -g)" /opt/chatimage
git clone https://github.com/WangXingFan/chatimage.git /opt/chatimage
cd /opt/chatimage
cp config.example.yaml config.yaml
umask 077
printf 'CHATGPT2API_AUTH_KEY=%s\n' "$(openssl rand -hex 32)" > .env
mkdir -p data
docker compose pull app
docker compose up -d app
docker compose ps
docker compose logs --tail=100 app
```

`.env` 中生成的 `CHATGPT2API_AUTH_KEY` 是管理员登录密钥，也是管理员 API 密钥；可在服务器上用 `cat .env` 查看。此环境变量会覆盖示例配置中的默认密钥。重新部署时保留现有 `.env`，不要重复生成密钥。

访问 `http://服务器IP:3000`，输入该密钥，确认页面版本为 `2.2.2` 或更高，侧栏出现「邮箱」「自动注册」。API 地址为 `http://服务器IP:3000/v1`。

直接访问需在云服务器安全组及服务器防火墙允许 TCP 3000。若通过 Nginx / Caddy 配置 HTTPS 域名访问，可将 `docker-compose.yml` 中的 `3000:80` 改成 `127.0.0.1:3000:80`，反代到 `127.0.0.1:3000`；流式请求需关闭代理缓冲并设置足够长的超时。容器内部保持默认监听地址。

配置文件必须是实际文件，先执行 `cp config.example.yaml config.yaml` 再启动，避免 Docker 将不存在的路径创建成目录。

## 3. 配置邮箱服务

进入「邮箱 → 邮箱服务 → 添加服务」，按已部署或已购买的邮箱服务填写参数。邮箱适配不会自动部署 MoEmail、CloudflareTempMail 等第三方服务，也不会提供其凭证。

常见选择：

| 服务 | 必填信息 |
| --- | --- |
| CloudflareTempMail | 服务地址、管理员密码、域名 |
| MoEmail | 服务地址、API Key；域名可选 |
| CloudMailGen | 服务地址、管理员邮箱和密码、域名 |
| Inbucket | 服务地址、域名 |
| Outlook / Hotmail | 邮箱凭证，选择自动 / Graph / IMAP |
| DuckDuckGo 转发 | DuckDuckGo Token、Cloudflare 转发目标服务地址、收件箱 JWT |

服务地址填写邮箱服务的 API 根地址，域名填写其可收信域名；多个域名以逗号分隔。Docker 内的 `localhost` / `127.0.0.1` 指当前应用容器，同一 Compose 网络中的邮箱服务应填写容器服务名，例如 `http://moemail:3000`，外部服务填写实际地址。

Outlook 凭证每行一条：

```text
邮箱地址----密码----client_id----refresh_token
```

密码列允许留空，示例：

```text
example@outlook.com--------你的client_id----你的refresh_token
```

Graph 需要邮件读取权限；IMAP 需要相应 IMAP OAuth 权限并能连接 `outlook.office365.com:993`。自动模式优先 Graph，失败后尝试 IMAP。IMAP 使用 TLS 直连，不使用 HTTP 代理。

保存后进入「收件箱 → 接入邮箱」，选择服务并创建邮箱或接入已有地址。Outlook 地址留空时会依次接入尚未接入的邮箱。点击「收信」查看最近邮件和验证码；「自动收信」每 5 秒刷新，关闭弹窗后停止。错误提示会显示实际失败原因。

完整服务清单、字段说明和管理 API 见 [mail.md](mail.md)。启用邮箱服务后，可在侧栏「自动注册」选择服务、设置数量与并发并开始注册，流程与管理 API 见 [register.md](register.md)。

## 4. 导入 ChatGPT 账号并使用

1. 「号池 → 导入」选择浏览器 OAuth 登录、Token、认证 JSON 或 CPA / Sub2API 来源。
2. 需要邮件验证码时，到「邮箱」找到对应地址收信，再回授权页面填写。
3. 账号导入成功后，在「创作台」使用对话、生图等功能，或在「密钥」创建普通用户密钥供 API 客户端调用。

需要批量创建账号时，可在「自动注册」页面选择已启用的邮箱服务并开始注册，成功后自动写入号池。邮箱连接和 ChatGPT 账号分别维护；仅接入邮箱不会自动创建 ChatGPT 账号。

## 5. 备份与升级

默认数据库为 `data/chatgpt2api.db`，包含账号、邮箱连接、收件凭证等数据。务必保留 `data/`、`config.yaml`、`.env`。默认 SQLite 推荐短暂停止应用后备份，避免复制到未完成写入的数据库：

```bash
cd /opt/chatimage
docker compose stop app
umask 077
tar -czf "/opt/chatimage-backup-$(date +%Y%m%d-%H%M%S).tar.gz" data config.yaml .env
docker compose start app
git pull --ff-only
docker compose pull app
docker compose up -d app
docker compose logs --tail=100 app
```

若已改动仓库中的 Compose 文件，升级前保留改动并处理 Git 提示；不要覆盖自己的配置。使用 PostgreSQL / MySQL 时另行备份外部数据库。

需要固定镜像版本时，将 `docker-compose.yml` 的镜像替换为本次 Actions 发布的 `sha-<提交短哈希>` 标签，再执行 `docker compose pull app && docker compose up -d app`。`latest` 跟随 main 分支更新。

## 常见问题

- **找不到「邮箱」或「自动注册」**：确认使用管理员密钥，重新拉取镜像并重建容器，刷新浏览器；检查 `/version` 是否为 `2.2.2` 或更高。
- **镜像拉取超时**：检查服务器到 `ghcr.io` 的网络连接；本项目镜像不在 Docker Hub。
- **收信提示 401 / 403**：检查邮箱服务密钥、服务地址、Outlook 授权权限及 refresh token 是否有效。
- **邮箱服务部署在宿主机却连接失败**：容器内不能用 `127.0.0.1` 访问宿主机服务，改用容器可达的地址或同一 Docker 网络服务名。
- **查看运行日志**：`docker compose logs -f --tail=100 app`。
