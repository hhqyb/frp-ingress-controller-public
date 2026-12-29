# 部署、升级、卸载 · v0.6.1

在新版源码根目录执行，先用 `kubectl config current-context` 确认集群。需要 Kubernetes 1.24+、Helm 3/4 和 kubectl。

使用与 Chart 配套的 `v0.6.1` 镜像。旧镜像不能运行管理器。首次使用时先下载对应版本：

```bash
git clone --depth 1 --branch v0.6.1 https://github.com/hhqyb/frp-ingress-controller-public.git
cd frp-ingress-controller-public
```

## 1. 部署

确认 `frp` 这个 IngressClass 未被占用。使用独立的管理命名空间，每个管理命名空间只装一个管理器。

```bash
helm install frp-ingress ./deploy/chart -n frp-system --create-namespace --wait --timeout 5m
kubectl -n frp-system get deploy,frpgateway
```

看到 `frp-ingress-manager` 为 `1/1` 就装好了。没有网关是正常现象。下一步：[选择配置方案](CONFIGURATION.md)。

## 2. 升级

下面用于已经运行管理器的版本。**旧版 values 用户请先看[迁移说明](config/migration.md)。**

```bash
helm history frp-ingress -n frp-system
helm get values frp-ingress -n frp-system -o yaml > before.yaml
kubectl apply --server-side -f deploy/chart/crds/
helm upgrade frp-ingress ./deploy/chart -n frp-system -f before.yaml --wait --timeout 5m
kubectl -n frp-system get frpgateway,deploy
```

如果 `before.yaml` 只有 `null`，去掉 `-f before.yaml`。若固定了镜像 tag 或 digest，先更新到目标版本。更新可能短暂中断；等网关重新就绪后再验收网站。回滚用 `helm rollback frp-ingress 修订号 -n frp-system --wait`，CRD 不随 Helm 回滚。

## 3. 卸载

先保存每个网关的原始清单。**删除网关会中断对应网站**，逐个核对名称再删除，等关联 Deployment 消失后才能卸载管理器。

```bash
kubectl -n frp-system get frpgateway
# 示例：仅在确认要撤掉 vps01 时执行；其他网关逐个处理
kubectl -n frp-system delete frpgateway vps01 --cascade=foreground
kubectl -n frp-system get frpgateway,deploy
```

确认没有网关，且只剩管理器：

```bash
helm uninstall frp-ingress -n frp-system --wait
```

网关删除后工作负载可能仍在退出，等 `kubectl -n frp-system get deploy,pod` 确认回收。cert-manager 签发的 TLS Secret 也可能保留，先核对归属和引用再处理。保留共享 CRD、业务 Ingress、手工创建的 Secret 和 VPS 上的 frps。不要删除共享命名空间。
