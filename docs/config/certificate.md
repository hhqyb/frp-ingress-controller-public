# 多域名网站证书怎么分？

这里配置的是浏览器访问 443 时的网站证书，不是 [frps 控制 CA](credentials.md)。**每份 FrpGateway 只能选一种证书来源。** `*.example.com` 能覆盖 `git.example.com`，不覆盖 `example.com`、`a.git.example.com` 或 `example.net`。

## A. cert-manager 自动签发（推荐）

运行 `kubectl get clusterissuer`，选择 Ready 且能为目标域名做 DNS-01 验证的签发器。下面是网关 `spec` 内的片段，替换示例名称。

```yaml
domains: [example.com, example.net]
certificate:
  clusterIssuer: letsencrypt-dnspod
```

同一台 VPS、同一个签发器：上面一份网关会申请两份证书，分别是 `*.example.com` 和 `*.example.net`。两台 VPS 则按[双服务器示例](multi-server.md)各写自己的 `domains`，签发器可相同也可不同。**不需要手动创建网站 Secret**。不同后缀要使用不同签发器时，即使只有一台 VPS 也要拆成两份网关。

应用网关后，用域名查对应的 Certificate 和 Secret，不用猜自动生成的名字：

```bash
kubectl -n frp-system get certificates -o 'custom-columns=域名:.spec.dnsNames,签发器:.spec.issuerRef.name,证书对象:.metadata.name,网站Secret:.spec.secretName'
kubectl -n frp-system get certificates
```

等每行 READY 为 True。首次签发时短暂 `FailedMount` 可能是证书还没生成。续期由 cert-manager 负责。

## B. 自备两份证书（不需要 cert-manager）

在管理机按域名放好文件。私钥只保存在受保护的位置，不能提交 Git。只有一个域名时只做第一组。

```text
~/frp-config/certs/
├── example.com/
│   ├── fullchain.pem
│   └── privkey.pem
└── example.net/
    ├── fullchain.pem
    └── privkey.pem
```

```bash
kubectl -n frp-system create secret tls example-com-tls \
  --cert="$HOME/frp-config/certs/example.com/fullchain.pem" \
  --key="$HOME/frp-config/certs/example.com/privkey.pem"
kubectl -n frp-system create secret tls example-net-tls \
  --cert="$HOME/frp-config/certs/example.net/fullchain.pem" \
  --key="$HOME/frp-config/certs/example.net/privkey.pem"
kubectl -n frp-system get secret example-com-tls example-net-tls
```

**两台 VPS**：打开[多服务器配置](multi-server.md)，把每份网关中原来的 `certificate` 整段替换掉，不保留 `clusterIssuer`。对应关系如下：

| 文件 | `domains` | `certificate` |
|---|---|---|
| `vps01/gateway.yaml` | `[example.com]` | `certificate: {secretName: example-com-tls}` |
| `vps02/gateway.yaml` | `[example.net]` | `certificate: {secretName: example-net-tls}` |

**一台 VPS、两份手动证书**：不能在 `secretName` 里写数组。创建两个不同名称的网关，共用同一台服务器的 Token 和 CA。下例只用于新建，两份资源保存在 `~/frp-config/vps01/gateway.yaml`，不要同时套用其他示例占用相同域名。

```yaml
apiVersion: networking.frp.io/v1alpha1
kind: FrpGateway
metadata: {name: vps01-com, namespace: frp-system}
spec:
  server: {address: frps.example.com, port: 7000, tokenSecret: vps01-token, tls: {caSecretName: vps01-ca}}
  domains: [example.com]
  http: {mode: redirect}
  certificate: {secretName: example-com-tls}
---
apiVersion: networking.frp.io/v1alpha1
kind: FrpGateway
metadata: {name: vps01-net, namespace: frp-system}
spec:
  server: {address: frps.example.com, port: 7000, tokenSecret: vps01-token, tls: {caSecretName: vps01-ca}}
  domains: [example.net]
  http: {mode: redirect}
  certificate: {secretName: example-net-tls}
```

如果同一张证书的 SAN 已覆盖两组网站，则可以只建一个网关、引用一个 Secret。手动证书需自行续期。

## 验证

```bash
kubectl apply -f "$HOME/frp-config/vps01/gateway.yaml"
# 仅有第二台且已准备好文件时执行下一条
kubectl apply -f "$HOME/frp-config/vps02/gateway.yaml"
kubectl -n frp-system get frpgw
```

Secret 挂载更新后，frpc 默认每 30 秒检查网站证书变化。发布网站后，用新 HTTPS 连接核对实际证书和域名。
