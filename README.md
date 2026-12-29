# FRP Ingress Controller

FRP Ingress Controller 把**没有公网入口的 Kubernetes 集群里的 Web 服务**发布到一台有公网 IP 的服务器上。业务仍然使用 `ClusterIP` Service；开放哪个域名、哪些路径，由标准的 `networking.k8s.io/v1` Ingress 决定。新增或修改路由只需要改 Kubernetes 清单，不需要为每个服务开公网端口，也不需要重启 FRP。

典型用法：发布家庭或内网集群里的站点和应用；让前端和 API 共用一个域名；提供 HTTPS 和 WebSocket 入口。不适用于直接暴露数据库、SSH 等非 HTTP 协议。

**v0.6.1**：Helm 装管理器，FrpGateway 配服务器和域名，Ingress 发布网站。使用配套的 v0.6.1 镜像，不要用旧镜像启动管理器。

## 从这里开始

1. [部署、升级、卸载](docs/DEPLOYMENT.md) — 首次安装不用填写服务器、Token 或域名。
2. [选择配置方案](docs/CONFIGURATION.md) — [单服务器单域名](docs/config/single-server.md) · [单服务器多域名](docs/config/single-multi.md) · [多服务器多域名](docs/config/multi-server.md)。
3. [发布第一个网站](docs/usage/ingress.md) — 或直接[接入已有 Gitea、前端和 API](docs/usage/examples.md)。

| 我想做什么 | 文档 |
|---|---|
| 准备 VPS | [已有 frps](docs/frp/existing.md) · [全新安装](docs/frp/install.md) |
| 设置认证 | [Token 与 CA](docs/config/credentials.md) · [控制通道身份校验](docs/FRP-7000-TLS.md) |
| 选择访问策略 | [HTTP 模式](docs/config/http.md) · [网站证书](docs/config/certificate.md) · [命名空间权限](docs/config/namespaces.md) |
| 维护旧版本 | [旧版迁移](docs/config/migration.md) · [升级至 v0.5.0](docs/UPGRADE.md) · [旧版多入口 values](examples/gateways.yaml) |
| 网站打不开 | [常见问题](docs/FAQ.md) |

## 工作原理

```text
浏览器
  → 服务器公网 :443，frps 按 TLS 域名（SNI）转发加密数据
  → FRP 隧道（集群主动连接 frps，服务器不需要能访问集群）
  → 集群内 Pod：frpc 边车终止 TLS，控制器按 Host 和路径路由
  → 同命名空间的 Service
```

管理器只处理所在命名空间的 FrpGateway。每个后缀生成一套单副本 Deployment 和配置，按需创建 Certificate。网关删除后由 Kubernetes 根据 ownerReferences 回收关联资源。不要让不受信任的用户修改网关。单副本更新可能短暂中断。

支持 Exact、Prefix、WebSocket 和有 ClusterIP 的 NodePort Service。使用 Service 端口而非 nodePort。不支持裸域、正则改写、HTTPS 上游、业务 Ingress 的独立 TLS 或默认后端。兼容模式仍支持 [STCP](deploy/edge/stcp/)。

## 开发与验证

`internal/gateway` 管理网关，`internal/controller` 监听路由，`internal/routing` 负责请求转发。`deploy/chart/crds` 定义网关 API。镜像构建见 [CI 工作流](.github/workflows/images.yml)，目标为 Linux AMD64 和 ARM64。构建镜像不会更新线上部署。

```bash
make test                 # 单元测试
make lint                 # go vet 与 Helm lint
make test-integration     # 需要设置 FRP_TEST_BIN_DIR，指向含 frpc、frps v0.72.0 的目录
```
