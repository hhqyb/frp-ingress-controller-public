# 从旧 Helm 配置迁移

仅适用于公开版 HTTPS 入口。原私有版若 IngressClass 的 `spec.controller` 不是 `example.com/frp-ingress-controller`，不要原地切换。STCP 和离线 PVC 继续使用旧模式。

## 只升级，不改配置方式

保留原来的 `domainSuffix`、`frp.serverAddr` 或 `gateways` 会继续渲染旧版工作负载，不会自动转换为 FrpGateway。先确认目标镜像已发布或可拉取。旧版本之间的操作见[历史升级手册](../UPGRADE.md)。

```bash
helm history frp-ingress -n frp-system
helm get values frp-ingress -n frp-system -o yaml > legacy.yaml
kubectl apply --server-side -f deploy/chart/crds/
helm upgrade frp-ingress ./deploy/chart -n frp-system -f legacy.yaml --wait --timeout 5m
```

旧 values 中固定的镜像摘要优先于 tag；需要更新镜像时同时调整。核对 `kubectl -n frp-system get deploy` 和原站点。

## 切换到 FrpGateway（可选，有中断）

1. 备份 `legacy.yaml`，记下成功的 Helm 修订号。按[配置导航](../CONFIGURATION.md)准备 `~/frp-config/vps01/gateway.yaml`，先别应用。复用 Token Secret；控制证书必须受信任。提前确认旧 Certificate 被移除时证书是否会一起被删除，必要时准备独立证书。新签发可能需要等待。
2. 在 `manager.yaml` 中只保留原 `ingressClass`、`watchNamespaces` 或 `watchAllNamespaces`、必要的资源和拉取设置。镜像必须支持管理器。不要保留旧域名、服务器地址或 gateways。先执行 `helm template frp-ingress ./deploy/chart -n frp-system -f manager.yaml`，确认仅生成管理器 Deployment。
3. 维护窗口执行下方命令。先等旧 frpc 退出、释放域名，再应用网关。不要同时注册两个相同后缀。

```bash
kubectl apply --server-side -f deploy/chart/crds/
helm upgrade frp-ingress ./deploy/chart -n frp-system --reset-values -f manager.yaml --wait --timeout 5m
kubectl -n frp-system get pods
```

```bash
kubectl apply -f ~/frp-config/vps01/gateway.yaml
kubectl -n frp-system get frpgateway,deploy
```

4. 等 Ready 后逐一验证原网站。失败回滚时，先确认 `~/frp-config/vps01/gateway.yaml` 只包含这次新建的网关，再 `kubectl delete -f ~/frp-config/vps01/gateway.yaml --cascade=foreground`，等待新入口退出，再 `helm rollback frp-ingress 原修订号 -n frp-system --wait`。不要删除共享 CRD。
