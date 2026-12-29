# 从 v0.3.0 或 v0.4.0 升级到 v0.5.0

适用于用 Helm 安装的公开版、单个 HTTPS 入口。**不用卸载，不用找回原来的 `my-values.yaml`，也不会自动开启多网关。** 升级会重建入口 Pod，网站可能短暂中断。请在同一个终端按顺序执行，报错就停下来。

## 1. 找到要升级的服务，备份配置

```bash
kubectl config current-context
helm list -A
```

找到 `CHART` 以 `frp-ingress-controller-` 开头的那行。记下 `REVISION` 数字，回滚时要用。把下面前两行改成该行的 `NAME` 和 `NAMESPACE`：

```bash
REL=frp-ingress
NS=frp-system
umask 077
WORK=$(mktemp -d "$HOME/frp-upgrade.XXXXXXXX") && cd "$WORK" && pwd
helm get values "$REL" -n "$NS" -o yaml > before.yaml
```

记下打印的备份目录。`before.yaml` 保存原来的 Helm 配置，不要上传到 Git。若文件为空或只有 `null`，不要继续。

## 2. 下载新版安装包

```bash
PKG=frp-ingress-controller-0.5.0.tgz
curl -fL -o "$PKG" "https://github.com/hhqyb/frp-ingress-controller-public/releases/download/v0.5.0/$PKG"
helm show chart "./$PKG"
```

看到 **`version: 0.5.0`** 就对了。`appVersion: 0.4.0` 是正常的：多网关功能由 Chart 提供。下一步会同时把镜像更新到 v0.5.0。

## 3. 选好 HTTP 模式，执行升级

- 想让 HTTP 自动跳转 HTTPS：保留 `MODE=redirect`。
- 想跟 v0.3.0 一样只提供 HTTPS，或不确定 VPS 是否开了 `vhostHTTPPort = 80`：改成 `MODE=disabled`。
- 原来就在使用明文 HTTP 转发，想保持不变：改成 `MODE=proxy`。

```bash
MODE=redirect
helm upgrade "$REL" "./$PKG" -n "$NS" -f before.yaml \
  --set-string image.repository=ghcr.io/hhqyb/frp-ingress-controller-public \
  --set-string image.tag=v0.5.0 \
  --set-string image.digest=sha256:91789801a2e5e94a3d3e016cfbd488bac54324966d58d42bad67a52ac686ffd0 \
  --set-string http.mode="$MODE" --wait --timeout 5m
```

上面的命令保留原有域名、证书、IngressClass 和命名空间监听配置。等到显示 `STATUS: deployed`，再做下一步。

## 4. 确认网站能打开

```bash
helm list -n "$NS"
kubectl -n "$NS" get pods
kubectl -n "$NS" logs "deploy/$REL" -c frpc --tail=30
```

确认 `CHART` 为 `frp-ingress-controller-0.5.0`，入口 Pod 为 `2/2 Running`，日志出现 `start proxy success`。开启 HTTP 时，HTTPS 和 HTTP 两个代理都要注册成功。

打开原来的网站，确认 HTTPS 页面正常。若选了 `redirect`，再把下方地址换成你的站点，检查是否返回 `308`，且 `Location` 指向同一站点的 HTTPS 地址：

```bash
curl -sS -D - -o /dev/null http://app.example.com/
```

**网站正常，升级就完成了。下面两项按需操作。**

## 网站异常才回滚

先运行 `helm history "$REL" -n "$NS"`，确认第 1 步记下的旧修订号。下面的 `5` 是示例，替换成你自己的数字：

```bash
helm rollback "$REL" 5 -n "$NS" --wait --timeout 5m
```

回滚后再检查原来的 HTTPS 网站，不要先卸载。

## 想增加第二个域名？

先完成上面的单入口升级。再看[多网关部署案例](DEPLOYMENT.md#59-多网关一次安装发布两组域名)和[双网关配置示例](../examples/gateways.yaml)。迁移时把原入口也写进 `gateways`，移除顶层 `domainSuffix` 和 `frp.serverAddr`。先准备各自的 Secret，在维护窗口释放旧代理的通配域名，再让新网关接管。不要同时注册同一个通配域名。
