# 多服务器、多域名

适用：两台 VPS 各用自己的地址、Token 和 CA。给任一 domains 数组加后缀就能扩展。

先完成[凭据导入](credentials.md)和[业务命名空间授权](namespaces.md)。从仓库根目录复制到仓库外，已有文件不要覆盖。下面是新装示例；已有网关请保留原名称，直接更新原文件。

| 服务器 | 网关 | Token / 控制 CA | 网站证书 |
|---|---|---|---|
| `frps.example.com` | `vps01` | `vps01-token` / `vps01-ca` | `*.example.com` |
| `frps.example.net` | `vps02` | `vps02-token` / `vps02-ca` | `*.example.net` |

**只新增第二台时，跳过第一台的复制和应用。** 两份配置各自独立。如果偏好一个文件，也可以改用[合并版 YAML](../../examples/multi-server.yaml)，两种方式选一种。

## 1. vps01：[示例文件](../../examples/vps01/gateway.yaml)

```bash
mkdir -p "$HOME/frp-config/vps01"
cp -n examples/vps01/gateway.yaml "$HOME/frp-config/vps01/gateway.yaml"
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

## 2. vps02：[示例文件](../../examples/vps02/gateway.yaml)

```bash
mkdir -p "$HOME/frp-config/vps02"
cp -n examples/vps02/gateway.yaml "$HOME/frp-config/vps02/gateway.yaml"
```

```yaml
apiVersion: networking.frp.io/v1alpha1
kind: FrpGateway
metadata:
  name: vps02
  namespace: frp-system
spec:
  server:
    address: frps.example.net
    port: 7000
    tokenSecret: vps02-token
    tls: {caSecretName: vps02-ca}
  domains: [example.net]
  http: {mode: redirect}
  certificate: {clusterIssuer: letsencrypt-dnspod}
```

## 修改后应用

打开上面复制的文件，修改 `address`、`port`、`domains` 和 `clusterIssuer`。服务器地址要能从集群解析，并匹配控制证书；自备证书见[网站证书](certificate.md)。80 未启用时把 `redirect` 换成 `disabled`。网站 DNS 指向对应 VPS。

```bash
kubectl apply -f "$HOME/frp-config/vps01/gateway.yaml"
kubectl apply -f "$HOME/frp-config/vps02/gateway.yaml"
kubectl -n frp-system get frpgw -w
```

等目标网关 READY 为 true，按 Ctrl+C 退出，再[发布网站](../usage/ingress.md)。以后只需重新应用改过的文件。删除本地文件不会自动删除集群里的网关。
