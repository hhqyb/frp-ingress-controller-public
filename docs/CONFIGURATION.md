# 配置入口

[管理器装好](DEPLOYMENT.md)后，只需准备一次服务器和权限，然后选一份网关配置。

## 1. 准备

1. 每台 VPS 二选一：[已有 frps，只检查和补缺项](frp/existing.md)｜[从零安装 frps](frp/install.md)。确保控制端口可达、443 空闲或由 frps 监听。
2. [导入 Token 和控制 CA](config/credentials.md)，再[选择网站证书](config/certificate.md)。两种证书用途不同。
3. [授权业务命名空间](config/namespaces.md)。默认只监听 `frp-system`，练习站需授权 `frp-demo`。
4. 在 DNS 添加网站 A 记录指向对应 VPS，例如 `mysite.example.com`，也可使用 `*.example.com`。别覆盖已有业务。`frps.example.com` 必须能从集群解析到控制服务器。

## 2. 只选一种配置

| 你的环境 | 看这里 |
|---|---|
| 一台 VPS，`blog.example.com`、`git.example.com` | [单服务器、单域名](config/single-server.md) |
| 一台 VPS，`*.example.com` 和 `*.example.net` | [单服务器、多域名](config/single-multi.md) |
| 两台 VPS，各管一组域名 | [多服务器、多域名](config/multi-server.md) |

一个主域名下面有多个网站，仍然选**单域名**。同一组服务器配置用一份 FrpGateway；不同 Token、HTTP 策略或签发器需要分开建。每个后缀一个独立 Pod。域名填后缀，不加 `*.`，不支持裸域、重复或父子重叠的后缀。

## 3. 发布网站

[第一个示例网站](usage/ingress.md)｜[已有 Gitea、新命名空间、前端和 API](usage/examples.md)｜[HTTP 三种模式](config/http.md)｜[排错](FAQ.md)

修改同一份网关 YAML 后重新 `kubectl apply -f ~/frp-config/vps01/gateway.yaml`。管理器约每 10 秒检查一次。Ready 表示路由控制器就绪且所需 FRP 代理已注册，不保证 DNS、证书链和后端一定正常。

**管理权限**：仅允许可信管理员写入 `frp-system` 的网关、Secret 及工作负载。管理器能在该命名空间创建 Deployment 并引用 Secret，不要与不受信任的业务共用。不同网关共享 IngressClass 和工作负载权限上限，不是租户隔离边界。
