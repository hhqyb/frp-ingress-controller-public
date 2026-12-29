# 哪些命名空间能发布网站？

网关只能缩小管理员授予的范围，不能给自己提权。默认仅 `frp-system`。第一次配置业务权限时，管理员选下面一种。以下命令只适用于已经安装的管理器模式，保留当前镜像等设置。

## 指定命名空间（推荐）

以 `frp-demo` 和 `gitea` 为例。先确认两个命名空间都存在；若只练习，创建 `kubectl create namespace frp-demo` 并从列表中去掉 `,gitea`。

```bash
helm upgrade frp-ingress ./deploy/chart -n frp-system --reuse-values \
  --set watchAllNamespaces=false --set 'watchNamespaces={frp-demo,gitea}' --wait
```

列表是完整授权范围，后续扩展时保留原有项。不要删掉仍在使用的授权。

## 所有命名空间

仅用于信任所有相关 Ingress 创建者的集群。新建命名空间也会被监听。

```bash
helm upgrade frp-ingress ./deploy/chart -n frp-system --reuse-values \
  --set watchAllNamespaces=true --set-json 'watchNamespaces=[]' --wait
```

`--set-json` 需要 Helm 3.10+。两种方式都只授予业务 Service、Ingress 的 list/watch 权限。

## 单个网关缩小范围

不填时继承上述授权。只想让 vps01 接入 Gitea，就在它的 `spec` 下添加 `watchNamespaces: [gitea]`，再执行 `kubectl apply -f ~/frp-config/vps01/gateway.yaml`。不要同时填 `watchAllNamespaces: true` 和非空列表。检查 `kubectl -n frp-system get frpgw`。
