# HTTP 三种模式

在 `~/frp-config/vps01/gateway.yaml` 的 `spec` 下修改 `http: {mode: redirect}`，然后执行 `kubectl apply -f ~/frp-config/vps01/gateway.yaml`。同一网关的所有域名一起生效，变更时可能短暂重连。

| mode | HTTP 访问 | frps 要求 |
|---|---|---|
| `redirect`（默认） | 命中路由后 308 跳转 HTTPS，保留路径和查询参数 | `vhostHTTPPort = 80` |
| `proxy` | 明文代理，不适合登录和敏感数据 | `vhostHTTPPort = 80` |
| `disabled` | 不注册 HTTP 代理 | 无需 80 |

HTTPS 始终需要 `vhostHTTPSPort = 443`。用 `curl -I http://mysite.example.com/` 查看实际响应。disabled 不会关闭 VPS 上其他服务的 80 端口。
