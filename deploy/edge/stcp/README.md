# STCP 模式的服务器侧文件

`frp.mode: stcp` 是 v0.2 之前唯一的部署方式。现在默认的 `https` 模式只需要服务器上有一个 frps；STCP 模式在服务器上还要多运行一个 visitor 和一个终止 TLS 的反向代理，证书也要同步到服务器。

只有在下面两种情况下才使用它：

- frps 的 `443` 不能用于本项目，也不方便新增一个 HTTPS 入口端口。
- 后端需要访客的真实 IP 地址。

## 目录内容

| 路径 | 内容 |
|---|---|
| `frps-control.toml`、`frp-ingress-control.service` | 只监听私网地址的第二个 frps，供集群连接。集群无法安全地连接现有 frps 时使用 |
| `frpc-visitor.toml`、`frp-ingress-visitor.service` | 连接私网 frps 的 STCP visitor，只监听 `127.0.0.1:18080` |
| `Caddyfile`、`frp-ingress-https.service` | Caddy 在 `127.0.0.1:18443` 终止 TLS，转给 visitor |
| `frpc-public.toml`、`frp-ingress-public.service` | 用现有 frps 把 `18443` 注册为公网域名 |
| `sync-certificate.sh` | 把集群里续期后的证书同步到服务器并重启 Caddy |
| `helm-values.yaml` | 上面这套部署对应的 Helm values（`frp.mode: stcp`） |
| `visitor/` | frps 可以直接连接时使用的 visitor 模板，以及 Caddy、nginx 的参考配置 |

`.toml` 中的 `{{ … }}` 由安装时的 Go 模板渲染，`LoadCredential` 注入的路径在运行时才确定。这些文件不含任何凭据。文件中的地址、域名和 FRP 用户名是一套实际环境的取值，使用前换成你自己的。

## 部署顺序

1. 集群侧：按 `docs/DEPLOYMENT.md` 第 3 节准备命名空间、Secret 和证书，values 以本目录的 `helm-values.yaml` 为基础，`frp.serverAddr` 指向集群能访问的 frps。
2. 服务器侧：安装 `frp-ingress-control`（仅当集群不能直接连接现有 frps 时）、`frp-ingress-visitor`、`frp-ingress-https`、`frp-ingress-public` 四个单元，顺序不能颠倒。
3. 证书：用 `sync-certificate.sh` 把集群里的证书 Secret 送到服务器：

   ```bash
   bash deploy/edge/stcp/sync-certificate.sh root@你的服务器 default
   ```

每次证书续期后都要重新执行第 3 步，这是 STCP 模式需要人工维护的地方。

## 从 STCP 迁移到 https 模式

迁移后服务器上只保留原来的 frps，`frp-ingress-*` 四个单元、Caddy、私网 frps 和证书同步脚本都可以删除。控制器不需要改动，Ingress 也不需要改动。

前提：现有 frps 的配置里有 `vhostHTTPSPort = 443`，集群能访问它的 `bindPort`。

1. 停止服务器上的公网注册单元，释放 `*.你的后缀` 这个域名。frps 不允许两个客户端注册同一个域名，先做这一步，否则集群里的 frpc 注册会失败：

   ```bash
   sudo systemctl disable --now frp-ingress-public
   ```

2. 集群侧的 Secret `frp-ingress-auth` 里的 `token` 需要换成现有 frps 的 token（之前放的是私网 frps 的 token）：

   ```bash
   kubectl -n frp-system delete secret frp-ingress-auth
   kubectl -n frp-system create secret generic frp-ingress-auth --from-file=token=token
   ```

3. 修改 values：`frp.mode` 改为 `https`，`frp.serverAddr` 和 `frp.serverPort` 指向现有 frps，删除 `frp.tls.caSecretName`；现有 frps 没有配置证书时设置 `frp.tls.verify: false`。`frp.user` 不要与服务器上其他客户端相同。

4. 升级 release。Pod 会因为配置变化而重建：

   ```bash
   helm upgrade frp-ingress ./deploy/chart -n frp-system -f my-values.yaml --wait
   kubectl -n frp-system logs deploy/frp-ingress -c frpc --tail=20
   ```

5. 用公网域名验证访问正常后，删除服务器上的其余单元和文件：

   ```bash
   sudo systemctl disable --now frp-ingress-https frp-ingress-visitor frp-ingress-control
   sudo rm -f /etc/systemd/system/frp-ingress-*.service
   sudo systemctl daemon-reload
   sudo rm -rf /etc/frp-ingress /opt/frp-ingress
   ```

`/etc/frp-ingress/` 包含证书私钥和 token，删除前确认第 4 步已经验证通过。不要停止或删除原有的 `frps.service`。

迁移后后端不再能拿到访客的真实 IP，详见 README 的"两种模式"。
