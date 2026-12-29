# 网站 HTTPS 证书：二选一

## 自动签发

先执行 `kubectl get clusterissuer`，选一个 Ready 且支持目标域名 DNS-01 的签发器。示例中的 `letsencrypt-dnspod` 要换成实际名称。在网关 `spec` 下填：

```yaml
certificate:
  clusterIssuer: letsencrypt-dnspod
```

每个域名后缀创建一份 Certificate，申请 `*.后缀`，续期由 cert-manager 负责。执行 `kubectl -n frp-system get certificate` 看进度。首次签发期间 Pod 可能暂时提示挂载失败。

## 已有证书（不需要 cert-manager）

```bash
kubectl -n frp-system create secret tls my-web --cert=fullchain.pem --key=privkey.pem
```

把上面的配置替换成 `certificate: {secretName: my-web}`，不要同时填写两个字段。证书必须覆盖该网关所有目标网站，否则拆分网关。通配证书只覆盖一级子域名。

修改后 `kubectl apply -f gateway.yaml`。Secret 挂载更新后，frpc 默认每 30 秒检查证书变化。用新建 HTTPS 连接验证实际证书。控制通道证书另见[凭据](credentials.md)。
