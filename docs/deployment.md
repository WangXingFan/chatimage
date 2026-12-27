# Docker 部署

首次在服务器部署及配置邮箱，见 [服务器部署与邮箱使用](server-deployment.md)。

## 部署

```bash
git clone https://github.com/WangXingFan/chatimage.git
cd chatimage
cp config.example.yaml config.yaml
```

编辑 `config.yaml` 设置 `api-key`（或通过 `.env` 的 `CHATGPT2API_AUTH_KEY` 覆盖），然后按需选择编排文件：

| 文件 | 镜像来源 | WARP 代理 | 端口 |
| --- | --- | --- | --- |
| `docker-compose.yml` | 拉取镜像 | 不带 | 3000 |
| `docker-compose.warp.yml` | 拉取镜像 | 带 | 3000 |
| `docker-compose.local.yml` | 本地构建 | 不带 | 8000 |
| `docker-compose.local.warp.yml` | 本地构建 | 带 | 8000 |

`docker-compose.resin.yml` 是叠加编排，不带端口，只追加 Resin 代理池，配合上面任意一个文件使用。

```bash
docker compose up -d
```

其他文件用 `-f` 指定，例如 `docker compose -f docker-compose.warp.yml up -d`；本地构建加 `--build`。

- 面板：`http://localhost:3000`
- API：`http://localhost:3000/v1`

仅允许本机访问时，把编排文件里的 `3000:80` 改成 `127.0.0.1:3000:80`；直接运行二进制则设置 `BIND_ADDR=127.0.0.1`（端口仍由 `PORT` 决定）。

需要持久保留 `config.yaml`、`.env`、`data/`。数据库默认 SQLite（`data/chatgpt2api.db`），可通过 `.env` 的 `DATABASE_URL` 切换为 PostgreSQL / MySQL。

## WARP / FlareSolverr 稳定代理

带 `.warp` 的编排文件用于缓解图片链路的 Cloudflare 拦截，会同时启动：

- `warp-proxy`：提供 WARP SOCKS5 出口。
- `privoxy`：把 WARP SOCKS5 转成 HTTP 代理。
- `flaresolverr`：刷新 Cloudflare clearance。
- `app`：ChatGPT2API 主服务。

使用时把 `config.yaml` 的 `proxy_runtime.enabled` 设为 `true`，也可在后台设置页保存和测试。

只有上游 OpenAI / ChatGPT 请求走稳定代理，账号邮箱、CPA 等辅助链路不受影响。代理优先级：账号自身代理 > 稳定代理 > `config.yaml` 的全局 `proxy`。

## Resin 按账号分配出口 IP

用叠加编排在主服务之外启动 `resin` 容器（Resin 代理池网关，可直接导入 Clash YAML / sing-box / URI 行等订阅）：

```bash
docker compose -f docker-compose.yml -f docker-compose.resin.yml up -d
```

本地构建改用 `-f docker-compose.local.yml -f docker-compose.resin.yml`。

1. 在 `.env` 设置 `RESIN_ADMIN_TOKEN`（Resin 面板登录密码）和 `RESIN_PROXY_TOKEN`（代理认证令牌）。
2. 打开 `http://127.0.0.1:2260`，用 `RESIN_ADMIN_TOKEN` 登录，在「订阅」里粘贴 Clash YAML 订阅地址（`?format=clash`），等节点池刷新完成。
3. 在后台「设置 → 代理与清障」开启代理，选择「Resin 按账号分配」，填写上游代理地址并保存。也可直接修改 `config.yaml` 后重启主服务。

```yaml
proxy_runtime:
  enabled: true
  egress_mode: resin
  proxy_url: http://Default:resin-proxy@resin:2260
  resource_proxy_url: ""
  clearance:
    mode: none
```

`proxy_url` 的用户名填 Resin 平台名（默认 `Default`），密码换成 `RESIN_PROXY_TOKEN` 的值。主服务在宿主机上运行时，将 `resin:2260` 换成 `127.0.0.1:2260`。只部署 Resin 时，将「凭证获取方式」设为「不启用」。

已有账号和新账号在首次请求时自动获取租约，无需重新导入。服务用账号邮箱的摘要生成稳定标识，按 `平台名.账号标识` 连接 Resin。重试、刷新令牌和主服务重启后仍使用原标识。账号手动设置的代理优先，资源代理留空时图片上传和下载也沿用账号出口。

在「账号详情 → 概况 → 账号代理」复制 Resin 账号标识，即可在 Resin 面板查询对应租约和出口 IP。叠加编排为新建的默认平台设置「偏好闲置 IP」（`PREFER_IDLE_IP`），已有平台可在面板中调整分配策略和租约时长。该策略不保证账号独占 IP。租约到期或原出口不可用时，Resin 可能分配新 IP。

## 升级

```bash
git pull
docker compose pull
docker compose up -d
```

## 常用命令

```bash
docker compose ps
docker logs -f chatgpt2api
```
