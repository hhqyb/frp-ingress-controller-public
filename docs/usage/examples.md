# 接入已有服务

先设置 `DOMAIN=example.com`、`VPS_IP=203.0.113.10`，换成自己的值。

[练习站](ingress.md)的示例已经包含 Deployment、Service 和 Ingress。若业务已有 Service，只需添加 Ingress，不必再装控制器。下面各例沿用 `ingressClassName: frp`，自定义类名时同步修改。

## 真实案例：把已有的 Gitea 接进来

```bash
kubectl -n gitea get svc gitea
kubectl -n gitea get endpointslice -l kubernetes.io/service-name=gitea
```

如果看到 `3000:30300/TCP`，填左边的 **3000**，不是 NodePort 30300。先确认应用有就绪后端，按[命名空间说明](../config/namespaces.md)把 `gitea` 加入监听范围，再执行：

```bash
kubectl -n gitea create ingress gitea-frp --class=frp \
  --rule="gitea.$DOMAIN/*=gitea:3000" --dry-run=client -o yaml > gitea.local.yaml
kubectl apply --dry-run=server -f gitea.local.yaml
kubectl apply -f gitea.local.yaml
curl -I --resolve "gitea.$DOMAIN:443:$VPS_IP" "https://gitea.$DOMAIN/"
```

确认页面或登录跳转符合预期，再添加对应的 DNS 记录。此规则只发布 Web，不发布 SSH。后端必须提供 HTTP，Service 与 Ingress 同命名空间。不要在业务 Ingress 加 `spec.tls` 或 `defaultBackend`。

## 在新命名空间发布第二个网站

先创建 `apps` 命名空间并[授权监听](../config/namespaces.md)。

```bash
sed -e 's/namespace: frp-demo/namespace: apps/g' -e "s/mysite\.k8s\.example\.com/lab.$DOMAIN/g" \
  examples/mysite-tutorial.yaml > lab.local.yaml
kubectl apply -f lab.local.yaml
kubectl -n apps rollout status deploy/mysite --timeout=2m
curl -fsS --resolve "lab.$DOMAIN:443:$VPS_IP" "https://lab.$DOMAIN/"
```

## 前端和 API 共用一个域名

假设 `apps` 中有 `portal-web` 和 `portal-api` 两个 HTTP Service，端口均为 80：

```bash
kubectl -n apps create ingress portal --class=frp \
  --rule="portal.$DOMAIN/api*=portal-api:80" --rule="portal.$DOMAIN/*=portal-web:80"
```

`/api/users` 到 API，`/apix` 和 `/` 到前端。不会剥掉 `/api`。支持 WebSocket 的后端也用普通 Ingress，客户端连接 `wss://`。
