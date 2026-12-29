# FRP Ingress Controller 升级与回滚

**已用 Helm 安装公开版 v0.3.0，想升到 v0.4.0？** 依次做第 1–5 步。不用卸载，不用重新创建业务 Ingress，也不用删除证书或 Secret。第一次安装请看[从零部署](DEPLOYMENT.md)。

本文命令在能管理集群的电脑上执行，使用同一个 Bash 终端。入口是单副本，升级和回滚都会重建 Pod，请选可以短暂中断的时间。若之前安装的是离线 PVC、私有旧版或 STCP，请先看第 7 节。

## 从 v0.4.0 切换至多网关（Chart 0.5.0）

本次功能在 Chart 层实现，沿用 v0.4.0 控制器；若只升级 Chart、不启用多网关，保持 `gateways: []` 和原有配置即可。不要把 `gateways` 传给 0.4.0 Chart，旧版不会生成新入口。

从单入口迁移时，先按下文备份并记录修订。用 [多入口示例](../examples/gateways.yaml) 整理完整的新 values：移除顶层 `domainSuffix`、`frp.serverAddr` 及不再共用的 TLS / 证书参数，逐项填写原域名、原 Token Secret、控制 CA、证书和 HTTP 模式。保持原来的类名与控制器标识、监听范围。使用 `helm upgrade` 和完整的 `-f` 文件，不用 `--reuse-values`。先在测试域名验证；不要让两份 Certificate 同时写入同一个 Secret。

Deployment 从 `<release>` 改名为 `<release>-<网关名>`，并非零停机迁移。安排维护窗口：确认新证书可用，先将原 Deployment 缩容到 0，等待旧 Pod 退出释放域名，再升级并核对每个入口的代理注册与 HTTPS。若需回退，先将新网关缩容并等其退出，再按第 6 节回滚；若错误发生在创建新 Helm 修订之前，需手动恢复旧 Deployment 副本数。多个入口共享发布权限，不是租户隔离机制。

## 1. 确认升级目标，先记住怎么退回去

```bash
kubectl config current-context
helm list -A
```

找 `CHART` 以 `frp-ingress-controller-` 开头的行。`NAME` 是安装名（release），`NAMESPACE` 是入口所在的命名空间，不是 Gitea 等应用所在的命名空间。按实际输出修改下面前三行：

```bash
REL=frp-ingress
NS=frp-system
HOST=mysite.k8s.example.com
helm history "$REL" -n "$NS"
kubectl -n "$NS" get deployment "$REL"
curl -sS -o /dev/null -w 'HTTPS %{http_code}\n' "https://$HOST/"
```

`HOST` 要填已能访问的站点，不带协议或路径。记下原来的 HTTPS 状态和页面内容，登录站点有时正常返回 302。若站点现在就异常，先排除原有问题。记下 `STATUS` 为 `deployed` 那一行的 **REVISION 数字**。例如是 5，就执行：

```bash
PREV=5  # 换成你自己的数字，不是版本号 0.3.0
```

## 2. 备份配置，下载新 Chart

原来的 `my-values.yaml` 丢了也可以用下面的方法恢复。导出的是存放在 Helm 的用户配置，不包括手工用 `kubectl` 做的修改，也不包括 Secret 内容。文件可能包含敏感值，不要提交到 Git。

```bash
umask 077
WORK=$(mktemp -d "$HOME/frp-upgrade.XXXXXXXX")
cd "$WORK" || exit 1
pwd
helm get values "$REL" -n "$NS" -o yaml > before.local.yaml && cp before.local.yaml next.local.yaml
helm history "$REL" -n "$NS" > history.txt
```

记下 `pwd` 打印的目录，保留 `before.local.yaml` 不动。若导出失败、文件为空或为 `null`，先停下检查 release 名和命名空间。不要加 `--all` 将旧版全部默认值带入新版。

```bash
CHART=frp-ingress-controller-0.4.0.tgz
curl -fL -o "$CHART" "https://github.com/hhqyb/frp-ingress-controller-public/releases/download/v0.4.0/$CHART"
openssl dgst -sha256 "$CHART"
helm show chart "./$CHART"
```

确认版本为 `0.4.0`，且 **tgz 文件**的 SHA-256 为 `1cc9583e9112ea6ba71d09b88f8fb675f277ddb210b90f598215b683b99a2d19`。不一致就停止。下文镜像摘要是另一个值，不要混用。

## 3. 修改副本，只动镜像和 HTTP 模式

```bash
nano next.local.yaml
```

找到现有的 `image:`，修改其下的三项，其他字段照留。`http:` 与 `image:`、`frp:` 同级，已有就修改，不要写两遍。**以下只是要改的部分，不是完整文件。**

```yaml
image:
  repository: ghcr.io/hhqyb/frp-ingress-controller-public
  tag: v0.4.0
  digest: sha256:a99386b9e12064175900b3d4ed3fc32c8d5c6e12230ceba99750c939e3771c3b

http:
  mode: redirect
```

`digest` 优先于 `tag`。如果只想用标签，改成 `digest: ""`，不要留下旧摘要。保留原来的域名后缀、IngressClass、命名空间模式、证书和控制通道校验配置。nano 中按 Ctrl+O、回车保存，Ctrl+X 退出。

| `http.mode` | 适合谁 | 已匹配的 HTTP 请求 |
|---|---|---|
| `redirect`（默认） | 希望访客自动转到 HTTPS | 返回 308，保留路径和查询参数，目标端口为 443 |
| `disabled` | 暂时不想改变 v0.3.0 行为，或 80 已被占用 | 本项目不注册 HTTP，其他服务仍可能响应 |
| `proxy` | 确实需要兼容明文 HTTP 的应用 | 直接交给后端，应用仍可能自行跳转；不要用于敏感登录 |

`redirect` 和 `proxy` 要求 VPS 的 frps 已有 `vhostHTTPPort = 80`，防火墙放行 TCP 80，且相同的 HTTP 通配域名没有被其他代理占用。**不确定时先用 `disabled`**。仅端口在监听不能证明它属于 frps。若需修改共享 frps 配置，先安排维护窗口，不要直接重启。三个模式都保留 HTTPS。

命名空间设置**二选一**，升级不要求切换模式：

```yaml
# 默认白名单：列出所有要保留的业务命名空间
watchAllNamespaces: false
watchNamespaces: [apps, gitea]
```

```yaml
# 全局：新命名空间也能自动纳入监听
watchAllNamespaces: true
watchNamespaces: []
```

## 4. 预检通过后原地升级

```bash
helm template "$REL" "./$CHART" -n "$NS" -f next.local.yaml > rendered.local.yaml
helm upgrade "$REL" "./$CHART" -n "$NS" -f next.local.yaml --dry-run=server > preview.local.txt
```

上面两条都没有报错再继续。预检不会实际切换，也不能证明 FRP 注册或镜像拉取会成功。正式命令不加 `--install`，避免拼错名字后创建第二套入口。

```bash
helm upgrade "$REL" "./$CHART" -n "$NS" -f next.local.yaml --wait --timeout 5m
```

## 5. 先看 Pod，再从外网验收

```bash
helm list -n "$NS"
kubectl -n "$NS" get pods -l "app.kubernetes.io/instance=$REL"
kubectl -n "$NS" get deploy "$REL" -o jsonpath='{.spec.template.spec.containers[?(@.name=="controller")].image}{"\n"}'
kubectl -n "$NS" logs "deploy/$REL" -c frpc --tail=40
```

确认 Chart 为 `0.4.0`、Pod 为 `2/2 Running`、控制器镜像摘要与第 3 步一致。等待 `login to server success` 和 `start proxy success`。默认代理名是 `ingress`；开启 HTTP 时还要看到 `ingress-http` 注册成功。如果改过 `frp.proxyName`，日志前缀也会不同。Pod 就绪可能早于 FRP 登录。

```bash
curl -sS -D - -o /dev/null "http://$HOST/?from=upgrade"
curl -sS -o /dev/null -w 'HTTPS %{http_code}\n' "https://$HOST/"
```

使用存在的路由测试；若只配置了 `/app`，将两条 URL 的路径都改成 `/app`。第一条不要加 `-L`，否则会跟随跳转。默认应看到 `308` 和 `Location: https://你的域名/?from=upgrade`。第二条应和升级前一致，再打开业务页面确认内容。不要用 `-k` 跳过证书校验。`disabled` 不要求 80 返回特定状态；`proxy` 以实际应用响应为准。

## 6. 失败时回滚

若原来正常的 HTTPS 站点无法恢复，先确认没有其他人正在发布，再退回第 1 步记录的成功修订。若换过终端，先重新设置 `REL`、`NS`、`HOST` 和 `PREV`。

```bash
helm history "$REL" -n "$NS"
helm rollback "$REL" "$PREV" -n "$NS" --wait --timeout 5m
helm history "$REL" -n "$NS"
kubectl -n "$NS" logs "deploy/$REL" -c frpc --tail=30
curl -sS -o /dev/null -w 'HTTPS %{http_code}\n' "https://$HOST/"
```

回滚会生成新的 REVISION，这是正常的。Helm 不会还原 DNS、VPS 配置、外部 Secret、业务数据或被覆盖的 PVC 文件。不要先 `helm uninstall`，否则可能丢失可回滚的历史。

## 7. 其他版本和特殊安装

| 起点 | 升级时需注意 |
|---|---|
| 早期 STCP | 保留 `frp.mode: stcp`、原用户、密钥与 visitor；HTTP 行为由外部反代管理。改为 HTTPS 隧道是另一次迁移，见 [STCP 参考](../deploy/edge/stcp/README.md) |
| 公开 v0.2 → v0.3 | v0.3 新增全命名空间开关，默认不扩大权限；旧白名单可继续用 |
| 公开 v0.3 → v0.4 | 新增默认 HTTP 308；老用户想维持仅 HTTPS，选 `disabled` |
| 旧私有版 → 公开版 | 先比较现有 `kubectl get ingressclass` 的 CONTROLLER 和新 Chart 渲染值。标识不一致时不能直接覆盖；需另建类名并规划域名交接，勿同时注册同一通配域名 |
| `offlineController.existingClaim` 非空 | 实际从 PVC 启动，单改镜像无效。先验证各节点能拉镜像，切换时清空该字段，旧卷保留用于回退 |

后续版本沿用“记录成功修订 → 导出配置 → 下载对应 Chart → 检查变更 → 预检 → 升级 → 验收”的顺序。以[目标版本 Release](https://github.com/hhqyb/frp-ingress-controller-public/releases) 的说明、包名和摘要为准，不要照搬本页的 v0.4.0 摘要。

## 8. 常见问题

| 现象 | 先做什么 |
|---|---|
| `release: not found` | `helm list -A` 核对安装名、命名空间和集群上下文 |
| 新 Chart 仍用旧镜像 | 检查 `image.digest` 和 `offlineController.existingClaim` |
| `ImagePullBackOff` | `kubectl -n "$NS" describe pod` 看事件，核对镜像地址与节点镜像代理 |
| `FailedMount` | 检查 `kubectl -n "$NS" get certificate` 和 Secret 名；若已 2/2 且证书就绪，早期告警可能已经恢复 |
| HTTPS 正常、HTTP 无响应 | 看第二条代理是否注册，确认模式、frps 的 80 端口、域名冲突及 DNS。不要只看 Pod Ready |
| HTTP 404 或未跳转 | 检查实际 Host、路径、IngressClass 和监听范围；308 会被浏览器缓存，用 curl 复测 |
| `x509` 错误 | 先分清是浏览器 HTTPS 证书还是 [7000 控制证书](FRP-7000-TLS.md)，不要用关闭校验来掩盖错误 |
