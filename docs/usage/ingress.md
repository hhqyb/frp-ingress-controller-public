# 发布第一个网站

先确认网关 Ready，已[授权监听](../config/namespaces.md) `frp-demo`。在仓库根目录执行，命名空间已存在则跳过创建：

```bash
DOMAIN=example.com
VPS_IP=203.0.113.10
kubectl create namespace frp-demo
```

改成你的域名后缀和 VPS 地址，再执行：

```bash
sed "s/k8s\.example\.com/$DOMAIN/g" examples/mysite-tutorial.yaml > mysite.local.yaml
kubectl apply -f mysite.local.yaml
kubectl -n frp-demo rollout status deploy/mysite --timeout=2m
curl -fsS --resolve "mysite.$DOMAIN:443:$VPS_IP" "https://mysite.$DOMAIN/"
```

看到 **“上线成功”** 就说明从 VPS 到业务 Pod 的 HTTPS 链路已通。再用浏览器打开 `https://mysite.你的后缀/`。如果只有 `--resolve` 能访问，先查 DNS。**第一次部署到这里就完成了。**

只撤练习站：`kubectl delete -f mysite.local.yaml`。已有 Service 直接看[接入案例](examples.md)。
