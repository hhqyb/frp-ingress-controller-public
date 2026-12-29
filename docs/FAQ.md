# 出错时先看这里

| 现象 | 先查什么 |
|---|---|
| `ImagePullBackOff` | `kubectl -n frp-system describe pod`，看节点拉取镜像的报错 |
| `FailedMount` 持续出现 | 检查 Token Secret、网站 TLS Secret 和选用的 CA Secret 是否在 `frp-system` |
| `x509` / 登录失败 | 核对控制端口、Token、CA 和证书名；[控制通道校验](FRP-7000-TLS.md) |
| `router config conflict` | 检查旧 frpc 是否还注册着相同域名；不要直接停共享 frps |
| `404` | 检查域名、路径、类名和命名空间是否在监听范围 |
| `503` / `502` | 检查 Service 名、端口、重复规则和 Endpoint；后端应为 HTTP |


```bash
kubectl -n frp-system get frpgateway,deploy,pod
kubectl -n frp-system logs deploy/frp-ingress-manager --tail=30
```

`Ready=false` 时先看 MESSAGE，再查对应 `kubectl -n frp-system logs deploy/实际入口名 -c frpc --tail=30`。若显示 namespace not granted，请核对[权限范围](config/namespaces.md)。同一后缀或父子后缀不能重复申领；创建时间早的优先，同秒按名称排序。校验失败时旧入口可能仍在服务，撤销发布要删除对应 Ingress 或网关。
