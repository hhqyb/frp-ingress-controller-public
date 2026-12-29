# 单服务器、单域名

适用：一台 VPS 发布多个 *.example.com 网站。

先完成[凭据导入](credentials.md)和[业务命名空间授权](namespaces.md)。从仓库根目录复制到仓库外，已有文件不要覆盖。下面是新装示例；已有网关请保留原名称，直接更新原文件。

一台服务器只需要 `vps01-token` 和对应的控制 CA。

## 1. vps01：[示例文件](../../examples/single-server.yaml)

```bash
mkdir -p "$HOME/frp-config/vps01"
cp -n examples/single-server.yaml "$HOME/frp-config/vps01/gateway.yaml"
```

```yaml
apiVersion: networking.frp.io/v1alpha1
kind: FrpGateway
metadata:
  name: vps01
  namespace: frp-system
spec:
  server:
    address: frps.example.com
    port: 7000
    tokenSecret: vps01-token
    tls: {caSecretName: vps01-ca}
  domains: [example.com]
  http: {mode: redirect}
  certificate: {clusterIssuer: letsencrypt-dnspod}
```

## 修改后应用

打开上面复制的文件，修改 `address`、`port`、`domains` 和 `clusterIssuer`。服务器地址要能从集群解析，并匹配控制证书；自备证书见[网站证书](certificate.md)。80 未启用时把 `redirect` 换成 `disabled`。网站 DNS 指向对应 VPS。

```bash
kubectl apply -f "$HOME/frp-config/vps01/gateway.yaml"
kubectl -n frp-system get frpgw -w
```

等目标网关 READY 为 true，按 Ctrl+C 退出，再[发布网站](../usage/ingress.md)。以后只需重新应用改过的文件。删除本地文件不会自动删除集群里的网关。
