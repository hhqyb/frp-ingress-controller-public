# FRP Ingress Controller

FRP Ingress Controller 把**没有公网入口的 Kubernetes 集群里的 Web 服务**发布到一台有公网 IP 的服务器上。业务仍然使用 `ClusterIP` Service；开放哪个域名、哪些路径，由标准的 `networking.k8s.io/v1` Ingress 决定。新增或修改路由只需要改 Kubernetes 清单，不需要为每个服务开公网端口，也不需要重启 FRP。

典型用法：发布家庭或内网集群里的站点和应用；让前端和 API 共用一个域名；提供 HTTPS 和 WebSocket 入口。不适用于直接暴露数据库、SSH 等非 HTTP 协议。

## 1. 工作原理

```text
浏览器
  → 服务器公网 :443，frps 按 TLS 域名（SNI）转发加密数据
  → FRP 隧道（集群主动连接 frps，服务器不需要能访问集群）
  → 集群内 Pod：frpc 边车终止 TLS，控制器按 Host 和路径路由
  → 同命名空间的 Service
```

| 组件 | 位置 | 作用 |
|---|---|---|
| `frps` | 服务器，一个进程 | 接收公网 `443`，按域名把流量交给集群。不解密，不需要证书 |
| `frpc` 边车 | 集群内 Pod | 用集群里的证书终止 TLS，把请求转成 HTTP |
| 控制器 | 同一个 Pod | 监听限定命名空间的 Ingress，维护路由表，把请求转发到 Service |

### 两种模式

| | `https`（默认，推荐） | `stcp` |
|---|---|---|
| 服务器上需要什么 | 只有 frps | frps、一个 STCP visitor、一个终止 TLS 的反向代理 |
| 证书放在哪里 | 集群里 | 服务器和集群各一份，续期时要同步 |
| 后端能否拿到访客真实 IP | 不能 | 能 |
| 适用 | 绝大多数场景 | frps 的 `443` 无法用于本项目，或后端需要真实 IP |

两种模式的控制器完全相同，切换只改 Helm 的 `frp.mode`。STCP 模式的文件在 `deploy/edge/stcp/`。

### 需要知道的限制

- 通配证书只覆盖一级子域名：`blog.k8s.example.com` 可以，`a.blog.k8s.example.com` 不行。控制器本身不限制层级，证书决定层级。
- 控制器不路由后缀本身：`domainSuffix` 是 `k8s.example.com` 时，Host 为 `k8s.example.com` 的请求返回 `404`。
- `https` 模式下后端拿不到访客的真实 IP，`X-Forwarded-For` 是隧道内部地址。
- 只提供 HTTPS 入口，没有 `80` 端口跳转。

> 公开版使用 `example.com/frp-ingress-controller` 作为 IngressClass 标识。旧版实例不能直接覆盖升级：先以不同类名安装，验证新入口，再迁移 Ingress。

## 2. 快速开始

完整的分步骤教程（含 DNS、证书、应用案例、卸载）见 **[docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)**。最小的 Helm values 如下：

```yaml
image:
  repository: ghcr.io/hhqyb/frp-ingress-controller-public
  digest: sha256:<Actions 摘要里的摘要>
imagePullSecrets:
  - name: ghcr-pull

domainSuffix: k8s.example.com     # 发布域名后缀
watchNamespaces: [frp-demo]        # 允许发布业务的命名空间，必须已存在

frp:
  mode: https
  serverAddr: frps.example.com      # frps 的地址
  serverPort: 7000
  existingSecret: frp-ingress-auth # 含 token 键的 Secret
  tls:
    verify: false                  # frps 未配置证书时

certificate:
  secretName: frp-ingress-web-tls   # 含 tls.crt、tls.key 的 Secret
  certManager:
    enabled: true                   # 由 cert-manager 签发，否则自行创建上面的 Secret
    issuerRef: {group: cert-manager.io, kind: ClusterIssuer, name: <你的 ClusterIssuer>}
```

```bash
kubectl create namespace frp-system frp-demo
kubectl -n frp-system create secret generic frp-ingress-auth --from-file=token=token
helm upgrade --install frp-ingress ./deploy/chart -n frp-system -f my-values.yaml --wait
kubectl apply -f examples/mysite-tutorial.yaml
```

服务器上还没有 frps 时，参考配置在 `deploy/edge/frps/`。

## 3. 使用用例

下面的示例以 `frp-demo` 命名空间、`k8s.example.com` 后缀为例，换成你自己的即可。

### 用例 A：给已有服务加一个 HTTPS 域名

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: my-app
  namespace: frp-demo
spec:
  ingressClassName: frp
  rules:
    - host: my-app.k8s.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: my-app      # 同命名空间的 ClusterIP Service
                port:
                  name: http      # Service 的端口名，不是容器的 targetPort
```

应用后直接访问 `https://my-app.k8s.example.com/`。前提是 DNS 已把该域名指向服务器，且证书覆盖它。

### 用例 B：前端与 API 共用一个域名

```yaml
spec:
  ingressClassName: frp
  rules:
    - host: portal.k8s.example.com
      http:
        paths:
          - path: /api
            pathType: Prefix
            backend:
              service: {name: portal-api, port: {name: http}}
          - path: /
            pathType: Prefix
            backend:
              service: {name: portal-web, port: {name: http}}
```

| 请求路径 | 命中后端 | 原因 |
|---|---|---|
| `/`、`/index.html` | `portal-web` | 命中 `/` |
| `/api/users?limit=10` | `portal-api` | `/api` 是更长的匹配 |
| `/apix` | `portal-web` | `/api` 按路径段匹配，不是字符串前缀 |

**不会剥离 `/api` 前缀**，后端收到原路径和查询参数。只开放单个地址时可写成 `Exact`，例如 `/exact.txt` 不匹配 `/exact.txt/`。最长匹配优先，同等长度时 `Exact` 优先于 `Prefix`。

### 用例 C：WebSocket

后端提供 WebSocket 升级端点（例如 `/ws`）时，为它配置普通 Ingress，客户端连接 `wss://portal.k8s.example.com/ws`。走同一个 `443`，不需要单独建隧道。

## 4. 生效边界与配置要点

- **命名空间**：安装时用 `watchNamespaces` 声明允许发布的命名空间，它们必须已存在。仅创建新 Ingress 不会自动扩大监视范围；新增命名空间要在 values 里追加后重新 `helm upgrade`。
- **Ingress**：必须显式设置 `spec.ingressClassName: frp` 并填写域名。后端 Service 与 Ingress 在同一命名空间，且有可路由的 ClusterIP 和 HTTP 端口。普通 `ClusterIP` Service 即可。
- **路径匹配**：支持 `Exact`、`Prefix`，`ImplementationSpecific` 按 `Prefix` 处理。相同 Host、路径、类型重复声明时该匹配被禁用。
- **不支持**：`spec.tls`、`spec.defaultBackend`（写入会使该 Ingress 匹配到的规则不可用）、`ExternalName`、无 ClusterIP 的 Headless Service、正则路径、路径重写、HTTPS 上游。Ingress 的 `ADDRESS` 列为空是正常的。
- **TLS**：`https` 模式在集群内终止，证书由 `certificate` 配置。SNI 与 Host 不一致的请求会被拒绝（`421`）。
- **高可用**：控制器单副本。路由增删和后端变更自动生效；Pod 重启、FRP 重连期间仍有几秒到几十秒的中断。
- **安全**：FRP token 只保护隧道，不替代业务自己的登录、授权和访问限制。

## 5. 安装与升级

**从零部署请看 [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)。** 本节只讲日常升级和离线安装。

### 升级

修改 values 后重新执行安装命令：

```bash
helm upgrade frp-ingress ./deploy/chart -n frp-system -f my-values.yaml --wait
```

控制器镜像建议用 Actions 摘要中的 `sha256:…` 摘要固定：设置 `image.repository` 和 `image.digest`，`digest` 优先于 `tag`。

### 离线 PVC

节点无法从私有仓库拉取控制器镜像时，可以把控制器二进制放进一个 PVC，Chart 会从 `/frp-bin/frp-ingress-controller` 启动它。这种方式只解决控制器镜像；frpc 的基础镜像仍需要节点能拉取。

1. 从容器归档里提取二进制。`dist/` 下有 `linux-amd64` 和 `linux-arm64` 两种，按节点架构选择：

   ```bash
   python3 - <<'PY'
   import io, json, tarfile
   src = "dist/frp-ingress-controller-0.1.0-linux-arm64.tar"   # 换成你实际拥有的归档和架构
   with tarfile.open(src) as img:
       layer = img.extractfile(json.load(img.extractfile("manifest.json"))[0]["Layers"][0]).read()
   with tarfile.open(fileobj=io.BytesIO(layer)) as fs:
       open("frp-ingress-controller", "wb").write(fs.extractfile("frp-ingress-controller").read())
   PY
   ```

2. 在 release 命名空间创建一个 PVC（`storageClassName` 换成集群里存在的），用一个挂载了它的临时 Pod 把二进制写入 PVC 根目录并赋予可执行权限。
3. 在 values 里设置 `offlineController.existingClaim` 为这个 PVC 的名字，去掉 `imagePullSecrets`，`image.repository` 可以留空。

## 6. 证书续期

`https` 模式下证书只存在于集群里。启用 `certificate.certManager` 后，cert-manager 负责签发和续期；续期后的新文件由 kubelet 同步进 Pod，frpc 容器内的脚本发现变化后让 frpc 重新加载证书。整个过程不中断服务，也不重启 Pod。

```bash
kubectl -n frp-system get certificate
kubectl -n frp-system logs deploy/frp-ingress -c frpc | grep 'reload: applied'
```

使用自备证书时，更新 `certificate.secretName` 指向的 Secret 即可，生效方式相同。

## 7. 故障排查

| 现象 | 优先检查 |
|---|---|
| 域名无法解析 | A 记录是否指向服务器；通配记录只覆盖一级子域名 |
| TLS 校验失败 | 访问的域名是否在证书范围内；`kubectl get certificate` 是否就绪。不要用 `-k` 掩盖 |
| `404` | Ingress 的 `host` 拼写；命名空间是否在 `watchNamespaces` 里；`ingressClassName` 是否为 `frp`；`Exact` 是否区分尾斜杠 |
| `503` | 控制器是否就绪；Service 和端口名是否正确；是否有重复路由或使用了不支持的字段 |
| `502` 或连接被重置 | frps 上该域名的注册是否仍在；后端 Service 是否有 Ready 的 Endpoint；后端是否真的是 HTTP |
| Pod 卡在 `ContainerCreating` | 证书 Secret 是否存在；镜像是否能拉取 |
| frpc 反复重连 | `frp.serverAddr`、`frp.serverPort` 是否能从集群访问；token 是否正确 |

```bash
kubectl -n frp-system logs deploy/frp-ingress -c frpc --tail=50
kubectl -n frp-system logs deploy/frp-ingress -c controller --tail=50
kubectl -n frp-demo get endpointslice -l kubernetes.io/service-name=my-app
```

## 8. GitHub Actions 镜像构建

工作流为 `.github/workflows/images.yml`。测试包括 Go race 检查、四种配置组合的 Helm lint，以及用真实 frps 和 frpc 对两种模式的渲染结果做回环集成测试（含证书热加载）。测试通过后：

| Git 事件 | 输出 |
|---|---|
| 推送 `main` | `ghcr.io/hhqyb/frp-ingress-controller-public:sha-<完整提交 SHA>` |
| 推送版本标签 `vX.Y.Z` 或 `vX.Y.Z-rc.N` | 同名标签，如 `ghcr.io/hhqyb/frp-ingress-controller-public:v0.2.0-public.1` |
| 指向 `main` 的 PR | 只测试和构建，不推送镜像 |

镜像同时支持 `linux/amd64` 与 `linux/arm64`，使用仓库自带的 `GITHUB_TOKEN`，不会自动更新任何部署。工作流摘要会记录镜像 digest，正式部署建议用它固定版本。发布新版本：

```bash
git tag -a v0.2.1 -m "Release v0.2.1"
git push origin refs/tags/v0.2.1
```

GHCR 包是私有的，拉取时使用有该包访问权限、带 `read:packages` 的 GitHub 经典 PAT，并在 release 命名空间准备 `imagePullSecrets`。

## 9. 文件与验证

| 路径 | 内容 |
|---|---|
| `cmd/`、`internal/` | 控制器源码：Ingress 监听、路由匹配、反向代理 |
| `deploy/chart/` | Helm Chart |
| `deploy/edge/frps/` | 全新服务器上的 frps 参考配置 |
| `deploy/edge/stcp/` | STCP 模式的服务器侧文件与迁移说明 |
| `deploy/install.sh` | 创建 token Secret 并安装 Chart 的辅助脚本 |
| `docs/DEPLOYMENT.md` | 从零部署教程 |
| `examples/` | 新手练习和双域名示例 |

```bash
make test                 # 单元测试
make lint                 # go vet 与 Helm lint
make test-integration     # 需要设置 FRP_TEST_BIN_DIR，指向含 frpc、frps v0.72.0 的目录
```

v0.2 的验证记录：两种模式的渲染配置均通过真实 FRP 回环集成测试；`https` 模式在真实集群中用临时 frps 完成端到端验证，覆盖路由、`404`、`421`、证书 Secret 更新后的自动加载和 Pod 重启恢复。

参考：[Kubernetes Ingress](https://kubernetes.io/zh/docs/concepts/services-networking/ingress/)、[FRP HTTPS2HTTP 插件](https://gofrp.org/zh-cn/docs/features/common/client-plugin/)。
