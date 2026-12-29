# 单服务器、单域名

适用：一台 VPS 发布多个 *.example.com 网站。

先按[配置导航](../CONFIGURATION.md)准备凭据和监听权限。复制[完整示例](../../examples/single-server.yaml)到 `gateway.yaml`，替换服务器地址、域名和签发器。端口 80 不可用时把 `redirect` 换成 `disabled`。

```yaml
apiVersion: networking.frp.io/v1alpha1
kind: FrpGateway
metadata:
  name: east
  namespace: frp-system
spec:
  server:
    address: frps.example.com
    port: 7000
    tokenSecret: frp-ingress-auth
    tls: {caSecretName: frp-ca}
  domains: [example.com]
  http: {mode: redirect}
  certificate: {clusterIssuer: letsencrypt-dnspod}
```

```bash
kubectl apply -f gateway.yaml
kubectl -n frp-system get frpgateway -w
```

等所有目标网关 READY 为 true，按 Ctrl+C 退出，再[发布网站](../usage/ingress.md)。后续修改同名资源重新 apply。移除整个网关需要显式删除，不能只删文件中的一段。
