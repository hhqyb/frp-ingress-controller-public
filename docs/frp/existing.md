# 已有 frps：先检查，只补缺少的项

**A1. 找到正在用的配置。** 以下以 systemd 管理的 FRP 0.72.0、TOML 格式、Token 认证为例。若用 Docker，请查看容器启动参数和挂载的配置文件，不要在宿主机另起一套 frps。

```bash
sudo systemctl status frps --no-pager
sudo systemctl show frps -p ExecStart
sudo ss -ltnp | grep -E ':(80|443|7000)\b'
```

从 `ExecStart` 找到程序路径和 `-c` 后面的配置路径，再改下面两行。不要直接打印整个配置，里面可能有 Token。

```bash
BIN=/usr/local/bin/frps
CONF=/etc/frp/frps.toml
sudo grep -E '^[[:space:]]*(bindAddr|bindPort|vhostHTTPPort|vhostHTTPSPort|auth.method|transport.tls.certFile)[[:space:]]*=' "$CONF"
```

| 检查项 | 已有配置怎么处理 |
|---|---|
| `bindPort` | 例如现有值 `17000`，就保留它，网关 `spec.server.port` 也填 `17000`。集群必须能连到这个端口。 |
| `vhostHTTPSPort = 443` | 已有就不改。缺失且 443 空闲才添加。若 443 已由 Nginx、Caddy 或别的进程占用，先解决端口归属，不要停掉原站点。 |
| `vhostHTTPPort = 80` | 需要 HTTP 跳转或代理时才用。80 已占用或只需 HTTPS，可以不加，网关填 `http.mode: disabled`。 |
| Token、控制证书 | 复用原凭据。不要改其他客户端使用的 Token、TLS 策略或现有代理。若仅支持 OIDC 或强制客户端证书，本教程的 Token 配置不能直接使用。 |

**端口和认证都符合要求？返回[配置导航](../CONFIGURATION.md)，不用重启。** 先确认没有其他 frpc 注册同一通配域名，且安全组放行 443、可选的 80，以及集群到控制端口的连接。

**A2. 确实缺少端口时才修改。** 示例：原来只有 `bindPort = 17000`，想启用 HTTPS 和自动跳转。先备份：

```bash
BACKUP="$CONF.bak.$(date +%Y%m%d-%H%M%S)"
sudo cp -p "$CONF" "$BACKUP"
echo "$BACKUP"
sudoedit "$CONF"
```

把缺少的行加到 TOML **顶层**，放在第一个 `[表名]` 之前。已存在的键不要重复添加，不要拿下面两行覆盖整个文件。

```toml
vhostHTTPSPort = 443
vhostHTTPPort = 80
```

重启共享 frps 会短暂断开现有客户端。选好维护时间，先检查配置，通过后才重启：

```bash
sudo "$BIN" verify -c "$CONF" && sudo systemctl restart frps
sudo systemctl is-active frps
sudo ss -ltnp | grep -E ':(80|443)\b'
```

若服务使用 systemd `LoadCredential`，直接运行 `verify` 可能访问不到运行时凭据，应在相同凭据环境下验证，不能跳过校验强行重启。若重启后原业务异常，在同一终端执行 `sudo cp -p "$BACKUP" "$CONF" && sudo systemctl restart frps` 恢复。确认原业务正常后，**返回[配置导航](../CONFIGURATION.md)**。
