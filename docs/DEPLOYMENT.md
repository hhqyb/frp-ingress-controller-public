# 从零部署教程

> 已安装的用户不用从头再装，请看[版本升级与回滚手册](UPGRADE.md)。

这份教程带你从**一台有公网 IP 的 VPS** 和**一个能主动访问互联网的 Kubernetes 集群**出发，把集群里的 Web 服务发布到公网 HTTPS 域名上，再挂上自己的业务，最后能干净卸载。

所有示例都用下面的通用名字，换成你自己的即可：

| 教程里的名字 | 含义 | 示例值 |
|---|---|---|
| `k8s.example.com` | 发布域名后缀 | 你的域名或它的一个子域 |
| `203.0.113.10` | VPS 公网 IP | 你的 VPS |
| `frps.example.com` | VPS 的公网域名 | 也可以直接用 IP |
| `frp-system` | 放控制器的命名空间 | 任意 |
| `frp-demo` | 放业务的命名空间 | 任意 |

---

## 0. 它是怎么工作的

```text
浏览器
  │  HTTPS :443，域名 blog.k8s.example.com
  ▼
VPS ── frps：按 TLS 域名（SNI）认出"这是集群的流量"，原样转发加密数据
  │        frps 不解密，VPS 上不需要证书，也不需要别的进程
  │        集群主动连接 frps，VPS 不需要能连到集群
  ▼
K8s ── frpc 边车：在这里解密 TLS，转成 HTTP
  ▼
K8s ── 控制器 :8080：按 Ingress 里的"域名 + 路径"找到后端
  ▼
K8s ── 你的 Service（ClusterIP）→ Pod
```

| 部件 | 跑在哪 | 负责什么 |
|---|---|---|
| `frps` | VPS，一个进程 | 接收公网 `443`，按域名把流量交给集群 |
| `frpc` + 控制器 | 集群里的一个 Pod（两个容器） | 解密 TLS；按 Ingress 路由到 Service |
| 证书 Secret | 集群里 | 给 `frpc` 解密用，不会离开集群 |

以后每加一个站点，只需要写一个 Ingress，不用动 VPS，也不用重启任何东西。

### 需要知道的三个限制

1. **通配证书只覆盖一级子域名**。证书 `*.k8s.example.com` 能用于 `blog.k8s.example.com`，不能用于 `a.blog.k8s.example.com`，也不能用于 `k8s.example.com` 本身（控制器也不路由它）。
2. **后端拿不到访客的真实 IP**。frps 转发的是加密数据，`frpc` 看到的连接来自隧道内部，`X-Forwarded-For` 因此没有业务意义。需要真实 IP 时见附录 A 的 STCP 模式。
3. **HTTP 默认 308 跳转 HTTPS**。仅需 HTTPS 时设置 `http.mode: disabled`，详见第 5.8 节。

---

## 1. 准备

| 项 | 要求 | 怎么确认 |
|---|---|---|
| VPS | Linux + systemd，root 或 sudo，能访问 `7000`、`443` 和默认 `80` 端口 | 按用途放行对应端口 |
| 域名 | 能设置 A 记录 | 第 4 节会加一条 |
| 集群 | Kubernetes ≥ 1.24，有 `kubectl` 管理权限，节点能拉取 `ghcr.io` | `kubectl get nodes` |
| 工具 | `helm` ≥ 3、`git`、`openssl` | `helm version` |
| 可选 | cert-manager，且有支持你域名的 DNS-01 签发器 | `kubectl get clusterissuer` |

后面的命令都引用这几个变量。先改成你的真实值再执行；每开一个新终端都要重新设置一次：

```bash
export VPS_HOST=root@203.0.113.10        # VPS 的 SSH 目标
export VPS_PUBLIC_IP=203.0.113.10        # VPS 公网 IP
export DOMAIN_SUFFIX=k8s.example.com     # 发布域名后缀
export FRPS_ADDR=frps.example.com       # 集群访问 frps 用的地址，也可以填 IP
export RELEASE_NS=frp-system            # 控制器所在命名空间
export APP_NS=frp-demo                  # 业务所在命名空间
```

拿到代码，之后都在这个目录里操作：

```bash
git clone --branch v0.5.0 --depth 1 https://github.com/hhqyb/frp-ingress-controller-public.git
cd frp-ingress-controller-public
```

---

## 2. VPS：准备 frps

### 2.1 VPS 上还没有 frps

登录 VPS：

```bash
ssh "$VPS_HOST"
```

安装程序。下面以 amd64 为例；arm64 把包名里的 `amd64` 换成 `arm64`，并以[官方发布页](https://github.com/fatedier/frp/releases/tag/v0.72.0)给出的校验和为准：

```bash
cd "$(mktemp -d)"
curl -fsSL -o frp.tar.gz \
  https://github.com/fatedier/frp/releases/download/v0.72.0/frp_0.72.0_linux_amd64.tar.gz
echo "daf719b32ca2778770bb92955e231a07414d754378b9af328aa2642862479804  frp.tar.gz" | sha256sum -c -
tar -xzf frp.tar.gz --strip-components=1 frp_0.72.0_linux_amd64/frps
sudo install -m 0755 frps /usr/local/bin/frps
```

生成 token。所有 frpc 客户端登录时都要出示它：

```bash
sudo install -d -m 0755 /etc/frp
umask 077
openssl rand -hex 32 | sudo tee /etc/frp/frp-token >/dev/null
```

在你自己的电脑上，把仓库里的配置文件和 systemd 单元传到 VPS：

```bash
scp deploy/edge/frps/frps.toml "$VPS_HOST:/tmp/frps.toml"
scp deploy/edge/frps/frps.service "$VPS_HOST:/tmp/frps.service"
```

回到 VPS 安装并启动：

```bash
sudo install -m 0644 /tmp/frps.toml /etc/frp/frps.toml
sudo install -m 0644 /tmp/frps.service /etc/systemd/system/frps.service
rm -f /tmp/frps.toml /tmp/frps.service
sudo systemctl daemon-reload
sudo systemctl enable --now frps
systemctl is-active frps
```

`frps.toml` 监听 `7000`（客户端登录）、`443`（公网 HTTPS）和 `80`（公网 HTTP）。确认所需端口都在监听，云厂商安全组也已放行：

```bash
ss -ltn | grep -E ':(7000|80|443)\b'
```

然后回到你自己的电脑，继续第 3 节。

### 2.2 VPS 上已经有 frps

不需要安装任何东西，也不用改它的配置，只要确认它已经把 `443` 用作 HTTPS 入口。把下面的路径换成你的 frps 配置文件路径：

```bash
ssh "$VPS_HOST" 'grep -nE "^(bindPort|vhostHTTPPort|vhostHTTPSPort)" /opt/frp/frps.toml'
```

- 有 `vhostHTTPSPort = 443`，且默认模式还要有 `vhostHTTPPort = 80`，并确保目标域名没有被占用。集群会用一个新的 FRP 用户名注册 `*.k8s.example.com`，不影响这台 frps 上的其他代理。
- 没有：在配置里加上缺失的 `vhostHTTPSPort = 443` 和所需的 `vhostHTTPPort = 80` 再重启 frps。重启会短暂中断这台 frps 上的所有代理，请选合适的时间。

另外确认两点：

- 集群能访问这台 frps 的 `bindPort`。如果 frps 只监听内网地址，第 3.5 节的 `frp.serverAddr` 要填一个集群可达的地址。
- 你知道这台 frps 的登录 token，第 3.2 节要用。

### 2.3 控制通道的加密与校验

集群里的 frpc 连接 frps 的那条连接叫控制通道，它始终加密。是否校验 frps 的身份，由 Helm 的 `frp.tls.verify` 决定：

| frps 的情况 | 设置 |
|---|---|
| 没有配证书（`deploy/edge/frps/frps.toml` 的默认情况） | `frp.tls.verify: false`。连接加密，但不验证对面是不是你的 frps |
| 配了证书（`transport.tls.certFile`、`transport.tls.keyFile`） | `frp.tls.verify: true`，`frp.tls.serverName` 填证书上的名字；私有 CA 签发的再加 `frp.tls.caSecretName` |

示例 values 的 `verify: false` 只适合尚未配置证书的初次验证。已有受信任证书时不要关闭校验：把 `verify` 改为 `true`，填入证书 SAN 对应的 `serverName`。私有 CA 场景先执行 `kubectl -n "$RELEASE_NS" create secret generic frp-ingress-control-ca --from-file=ca.crt=/安全路径/ca.crt`（命名空间需已创建），再设置 `frp.tls.caSecretName: frp-ingress-control-ca`。只导入 CA 公钥证书，不导入任何私钥。配置和验收详见 [FRP 7000 控制通道身份校验](FRP-7000-TLS.md)。

---

## 3. 集群：安装控制器

### 3.1 建命名空间

```bash
kubectl create namespace "$RELEASE_NS"
kubectl create namespace "$APP_NS"
```

Chart 不会替你创建命名空间。

### 3.2 放入 frps 的 token

```bash
set -o pipefail
ssh -T "$VPS_HOST" 'sudo test -s /etc/frp/frp-token && sudo cat /etc/frp/frp-token' \
  | kubectl -n "$RELEASE_NS" create secret generic frp-ingress-auth --from-file=token=/dev/stdin
```

若复用现有 frps，请先确认实际的凭据来源；用正确的路径替换上例，或用 `--from-file=token=/安全路径/token` 从已有文件创建 Secret。若 SSH 或管道失败，先修正并重建 Secret，再继续。不要把 token 写进 Helm values 或提交到 Git。

### 3.3 准备证书

证书放在集群里，frpc 用它解密。二选一。

**方式 A：让 cert-manager 自动签发**

前提是你的 ClusterIssuer 能对 `DOMAIN_SUFFIX` 做 DNS-01 验证。在第 3.5 节的 values 里设置：

```yaml
certificate:
  secretName: frp-ingress-web-tls
  certManager:
    enabled: true
    issuerRef:
      group: cert-manager.io
      kind: ClusterIssuer
      name: letsencrypt-dnspod       # 你的 ClusterIssuer 名字
```

Chart 会创建 `Certificate` 并自动续期，续期后的证书在集群内自动生效，没有手工步骤（第 6.1 节）。

**方式 B：使用已有的证书**

准备一个 `kubernetes.io/tls` 类型的 Secret，名字与 values 里的 `certificate.secretName` 一致。证书必须覆盖你要发布的域名，通常是 `*.k8s.example.com`：

```bash
kubectl -n "$RELEASE_NS" create secret tls frp-ingress-web-tls \
  --cert=fullchain.pem --key=privkey.pem
```

这种方式下，续期需要你自己更新这个 Secret。

### 3.4 准备控制器镜像

下文采用公开的 `ghcr.io/hhqyb/frp-ingress-controller-public:v0.4.0`（Linux amd64/arm64），不需要 PAT、`imagePullSecrets` 或 PVC。示例使用版本标签；如需固定镜像摘要，升级时以发布流水线给出的摘要为准。仅使用自己构建的私有镜像时才配置 `imagePullSecrets`；完全离线的环境可参考 [离线 PVC](../README.md#离线-pvc)。

### 3.5 安装

存成 `my-values.yaml`，将域名、签发器和命名空间改成自己的值：

```yaml
image:
  repository: ghcr.io/hhqyb/frp-ingress-controller-public
  tag: v0.4.0
  digest: ""  # 固定制品时填入本版本发布摘要
  pullPolicy: IfNotPresent

ingressClass:
  name: frp
  create: true

domainSuffix: k8s.example.com
http:
  mode: redirect  # redirect / proxy / disabled

watchAllNamespaces: false          # 默认：只监听下面列出的命名空间
watchNamespaces: [frp-demo]         # 多个可写成 [frp-demo, apps]；全局模式填 []

frp:
  mode: https
  serverAddr: frps.example.com      # 集群能访问的 frps 地址
  serverPort: 7000
  existingSecret: frp-ingress-auth
  tls:
    verify: false                   # frps 没有配证书时

certificate:
  secretName: frp-ingress-web-tls
  certManager:
    enabled: true
    issuerRef:
      group: cert-manager.io
      kind: ClusterIssuer
      name: letsencrypt-dnspod     # 你的 ClusterIssuer 名字
```

安装：

```bash
helm upgrade --install frp-ingress ./deploy/chart \
  --namespace "$RELEASE_NS" -f my-values.yaml --wait --timeout 5m
```

### 3.6 确认

```bash
kubectl -n "$RELEASE_NS" get pods
kubectl -n "$RELEASE_NS" logs deploy/frp-ingress -c frpc --tail=20
```

期望 Pod 为 `2/2 Running`，frpc 日志出现 `login to server success` 和 `[ingress] start proxy success`。

如果 Pod 起不来并提示找不到 Secret `frp-ingress-web-tls`，说明还在等证书。用下面的命令看签发进度，签好后 Pod 会自动启动：

```bash
kubectl -n "$RELEASE_NS" get certificate
kubectl -n "$RELEASE_NS" describe certificate frp-ingress-web-tls  # release 名为 frp-ingress；否则用 <release>-web-tls
```

---

## 4. DNS

在 DNS 服务商添加一条 A 记录，把 `*.k8s.example.com` 指向 VPS（相对于 `example.com`，主机记录填 `*.k8s`，值为 `203.0.113.10`）。只发布几个站的话，也可以逐条添加 `blog.k8s`、`api.k8s`。

不用等 DNS 生效，先用 `--resolve` 验证整条链路。它只替换本机的域名解析，保留真实域名、SNI 和证书校验：

```bash
curl -sS -o /dev/null -w '%{http_code}\n' \
  --resolve "demo.$DOMAIN_SUFFIX:443:$VPS_PUBLIC_IP" "https://demo.$DOMAIN_SUFFIX/"
```

此时还没有业务，返回 `404` 就是正确的。

---

## 5. 发布业务

### 5.1 发布第一个站点

`examples/mysite-tutorial.yaml` 是一份带完整注释的入门清单（ConfigMap + Deployment + Service + Ingress），默认使用 `frp-demo` 命名空间：

```bash
sed -e "s/k8s\.example\.com/$DOMAIN_SUFFIX/g" -e "s/^  namespace: frp-demo\([[:space:]]*#.*\)\{0,1\}$/  namespace: $APP_NS/" examples/mysite-tutorial.yaml | kubectl apply -f -
# 若自定义了 ingressClass.name，也要同步示例中的 ingressClassName。
kubectl -n "$APP_NS" rollout status deploy/mysite
curl -fsS --resolve "mysite.$DOMAIN_SUFFIX:443:$VPS_PUBLIC_IP" "https://mysite.$DOMAIN_SUFFIX/"
```

看到页面内容，说明从浏览器到 Pod 的整条链路都通了。到这里，部署完成。

### 5.2 以后怎么加站点

业务已经在运行，只差一个公网域名时，写一个 Ingress 就够了。存成 `my-app-ingress.yaml`：

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: my-app
  namespace: frp-demo
spec:
  ingressClassName: frp            # 必须与 Helm 的 ingressClass.name 一致；手装指南若用 frp-public，这里也填 frp-public
  rules:
    - host: my-app.k8s.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: my-app      # 同命名空间里的 ClusterIP Service
                port:
                  name: http      # Service 的端口名，不是容器的 targetPort
```

```bash
kubectl apply -f my-app-ingress.yaml
curl -fsS "https://my-app.$DOMAIN_SUFFIX/"
```

如果命名空间已在监听范围内，新增 Ingress 不需要重启；等待控制器收到变更后再测试。

### 5.3 前端和 API 共用一个域名

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: portal
  namespace: frp-demo
spec:
  ingressClassName: frp
  rules:
    - host: portal.k8s.example.com
      http:
        paths:
          - path: /api           # 更长前缀优先
            pathType: Prefix
            backend:
              service: {name: portal-api, port: {name: http}}
          - path: /              # 兜底
            pathType: Prefix
            backend:
              service: {name: portal-web, port: {name: http}}
```

| 请求 | 去向 | 原因 |
|---|---|---|
| `/api/users` | `portal-api` | `/api` 更长 |
| `/`、`index.html` | `portal-web` | 命中 `/` |
| `/apix` | `portal-web` | 按路径段匹配，不是字符串前缀 |

不会剥掉 `/api`，后端收到的是原始路径。

### 5.4 WebSocket

不需要特殊配置。后端支持 WebSocket 升级时配普通 Ingress，客户端连接 `wss://你的域名/ws`，走同一个 `443`。

### 5.5 真实案例：把已有的 Gitea 接进来

不需要重装 Gitea，也不需要把 NodePort 改成 ClusterIP。先看 Service：

```bash
kubectl -n gitea get svc gitea
kubectl -n gitea get endpointslice -l kubernetes.io/service-name=gitea
kubectl get ingressclass
```

假设 `PORT(S)` 显示 `3000:30300/TCP`，Ingress 填 **3000（Service 端口）**，不是 30300（节点端口），也不是 `targetPort`。若没有可用的 Endpoint，先修好应用再建 Ingress。以下是完整文件 `gitea-ingress.yaml`；保存时缩进用空格，不用 Tab：

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: gitea-frp
  namespace: gitea
spec:
  ingressClassName: frp
  rules:
    - host: gitea.k8s.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: gitea
                port:
                  number: 3000
```

把 `host` 换成证书覆盖的业务域名，`ingressClassName` 换成部署时实际设置的类名。白名单模式下，先按第 6.2 节加入 `gitea`；全局模式不用改 Helm。不要给这份 Ingress 加 `spec.tls`，证书由 FRP 入口统一管理。

```bash
kubectl apply --dry-run=server -f gitea-ingress.yaml
kubectl apply -f gitea-ingress.yaml
curl -I --resolve "gitea.$DOMAIN_SUFFIX:443:$VPS_PUBLIC_IP" "https://gitea.$DOMAIN_SUFFIX/"
```

看到 Gitea 页面或符合应用预期的登录跳转后，再确认已有 DNS 记录指向该 VPS。若跳回旧域名或 `http://`，检查 Gitea 的公开地址 `ROOT_URL`。这个示例只发布 Web/HTTPS，不发布 Gitea 的 SSH；不要为了验证入口而关闭应用登录或注册限制。

### 5.6 实操：给新命名空间发布一个站点

用现成的站点示例做第二次练习。假设你已设置 `DOMAIN_SUFFIX`、`VPS_PUBLIC_IP`，且 IngressClass 使用默认的 `frp`。

```bash
kubectl create namespace apps
```

白名单模式先把 `apps` 加入 `watchNamespaces`（保留原有项），再按第 6.2 节升级；全局模式直接执行下一段。以下命令只改示例的命名空间和域名，不修改原文件：

```bash
sed -e 's/^  namespace: frp-demo\([[:space:]]*#.*\)\{0,1\}$/  namespace: apps/' \
  -e "s/mysite\.k8s\.example\.com/lab.$DOMAIN_SUFFIX/" \
  examples/mysite-tutorial.yaml | kubectl apply -f -
kubectl -n apps rollout status deployment/mysite --timeout=2m
curl -fsS --resolve "lab.$DOMAIN_SUFFIX:443:$VPS_PUBLIC_IP" "https://lab.$DOMAIN_SUFFIX/"
```

预期看到示例网页。若返回 `404`，先排查 IngressClass、监听范围和 `host`；若 DNS 尚未配置，只要 `--resolve` 能通过，就先不用改其他配置。测试结束可执行 `kubectl -n apps delete ingress,service,deployment mysite`，并删除示例 ConfigMap `mysite-content`；不要删除已有业务共用的命名空间。

### 5.7 业务侧要注意的四件事

1. 白名单模式下，命名空间必须在 `watchNamespaces` 里；显式开启全命名空间模式后，新命名空间自动纳入监听。模式切换见 6.2。
2. 后端必须使用 HTTP，并且 Service 有可路由的 ClusterIP。拥有 ClusterIP 的 NodePort Service 也可以，例如上面的 Gitea。不支持 `ExternalName`、Headless Service 和 HTTPS 上游。
3. 不要写 `spec.tls` 和 `spec.defaultBackend`。本版本不支持，写了会让该 Ingress 的规则整体不可用。证书统一由控制器管理。
4. 监控请访问公网域名，不要只看 Pod 的 `Ready`，它不代表隧道是通的。

---

### 5.8 HTTP 入口：跳转、直接代理或关闭

v0.4.0 在 `frp.mode: https` 下增加一个独立的 HTTP 入口。`http` 与 `frp` 在 YAML 中同级；一个 release 下的所有站点使用同一个模式。STCP 仍由外部反向代理处理 HTTP。

| `http.mode` | 访问已匹配站点的 HTTP 地址 | HTTPS |
|---|---|---|
| `redirect`（默认） | 308 跳到同域名的 HTTPS 标准端口 443，保留路径和查询参数 | 正常代理 |
| `proxy` | 明文转给同一 Ingress 后端，应用自己仍可能跳转 | 正常代理 |
| `disabled` | 不向 frps 注册 HTTP，不接管端口 80 | 正常代理 |

**老用户升级**：先取得 v0.4.0 Chart，备份原 values，保留命名空间模式、签发器、Secret 和类名。旧版的 `image.digest` 会覆盖新标签，必须更新或清空。如果 VPS 无法提供 `vhostHTTPPort = 80`，或者通配 HTTP 域名已被其他代理占用，先用 `disabled`。本例按 release `frp-ingress` 演示，先用 `helm list -A` 查看实际名称。

```bash
umask 077
helm get values frp-ingress -n "$RELEASE_NS" -o yaml > before-v040.local.yaml
helm upgrade frp-ingress ./deploy/chart -n "$RELEASE_NS" \
  -f before-v040.local.yaml --set-string image.tag=v0.4.0 --set-string image.digest= \
  --set-string http.mode=redirect --wait --timeout 5m
kubectl -n "$RELEASE_NS" logs deploy/frp-ingress -c frpc --tail=30
```

以上命令适用于公开镜像且无离线 PVC 的实例；首次安装请使用第 3.5 节。持久使用时，把新版本和模式也写入日常使用的 values 文件。`redirect` 和 `proxy` 需同时看到 `ingress` 和 `ingress-http` 注册成功。下面以第 5.1 节的站点为例，**不要加 `-L`**：

```bash
curl -sS -D - -o /dev/null --resolve "mysite.$DOMAIN_SUFFIX:80:$VPS_PUBLIC_IP" "http://mysite.$DOMAIN_SUFFIX/?from=demo"
curl -fsS --resolve "mysite.$DOMAIN_SUFFIX:443:$VPS_PUBLIC_IP" "https://mysite.$DOMAIN_SUFFIX/?from=demo"
```

默认第一条应返回 `308`，`Location` 以 `https://mysite.` 开头，结尾是 `/?from=demo`；第二条显示页面。未匹配的域名或路径返回 404，不跳转。308 可能被浏览器缓存；切换模式请用 curl 复测。首次 HTTP 请求本身没有加密，登录、密码库和 API 应直接使用 HTTPS，WebSocket 用 `wss://`。`disabled` 不会关掉共享 VPS 的 80 端口。

### 5.9 多网关：一次安装发布两组域名

本节使用 **0.5.0 Chart**，不要使用旧的 0.4.0 Chart。先用 `helm show chart ./deploy/chart` 确认 `version: 0.5.0`。控制器本身继续使用 v0.4.0 的镜像：每个网关单独运行一个 Pod，内含 controller 和 frpc，不需要手动安装多份 Chart。它们共享 IngressClass、ServiceAccount 和监听范围，不共享 Pod 或证书挂载。

**例子**：已有 `apps` 命名空间和提供 HTTP 的 `portal` Service（Service 端口 80）。要让 `portal.example.com`、`portal.example.net` 指向同一个应用。

1. 复制 [examples/gateways.yaml](../examples/gateways.yaml) 为 `gateways.local.yaml`，替换两个后缀和服务器地址。不要再设置顶层 `domainSuffix` 或 `frp.serverAddr`。`name` 既用于生成 Deployment 名，也用于生成 FRP 代理名，避免重名。示例中的 `ingressClass.controller` 对应公开镜像，不能和另一种控制器标识混用。
2. **同一台 VPS**：两项填相同的 `serverAddr`、端口、控制证书名称和 CA，`existingSecret` 也可以共用。**两台 VPS**：每项按各自的 frps 配置，两个域名分别解析到对应的公网 IP。只为满足当地接入要求的域名配置公网服务。
3. 在 release 命名空间准备 Secret。以下假设使用两台 VPS，east 使用私有 CA，west 使用系统信任的证书。Token 文件从对应服务器安全取得。命名空间已存在就跳过创建。选择一个未被其他 Helm release 管理的类名，示例假定 `frp` 未被占用。

```bash
kubectl create namespace frp-system
kubectl -n frp-system create secret generic east-auth --from-file=token=./east.token
kubectl -n frp-system create secret generic west-auth --from-file=token=./west.token
kubectl -n frp-system create secret generic east-control-ca --from-file=ca.crt=./east-ca.crt
kubectl -n apps get svc portal
kubectl get clusterissuer
```

4. 示例的 `certificate.issuerRef: dns-east` 表示用 **ClusterIssuer** `dns-east` 签发 `*.example.com`。两个域名可用同一个具备相应 DNS-01 权限的签发器，也可分别指定。自备证书时只保留 `certificate.secretName`，在 `frp-system` 事先创建对应 TLS Secret，且不要打开顶层自动签发。每个网关使用不同的证书 Secret。`http.mode` 各自可取 `redirect`、`proxy`、`disabled`。本模式不支持 STCP 或离线 PVC；不能配置重复或父子重叠的后缀。

```bash
helm template edge ./deploy/chart -n frp-system -f gateways.local.yaml | kubectl apply --dry-run=server -f -
helm install edge ./deploy/chart -n frp-system -f gateways.local.yaml --wait --timeout 5m
kubectl -n frp-system get deploy,certificate
kubectl -n frp-system logs deploy/edge-east -c frpc --tail=20
kubectl -n frp-system logs deploy/edge-west -c frpc --tail=20
```

5. 在同一个 Ingress 写两个 host。替换下面的示例域名后执行：

```bash
kubectl apply -f - <<'YAML'
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: portal-web, namespace: apps}
spec:
  ingressClassName: frp
  rules:
    - host: portal.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service: {name: portal, port: {number: 80}}
    - host: portal.example.net
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service: {name: portal, port: {number: 80}}
YAML
```

6. 分别请求两个域名，核对证书和应用正文。没有 DNS 时用第 4 节的 `--resolve` 分别指定 IP。应用自身若强制唯一域名，可能重定向回主站。看到一个控制器忽略另一个后缀的规则是预期现象，先看对应网关的日志。新增网关时保留原列表再 `helm upgrade`，移除一项会移除它管理的工作负载和 Certificate。单入口切换至多入口先看[迁移提示](UPGRADE.md)。

## 6. 日常维护

### 6.1 证书续期

用 cert-manager 签发时，续期全自动：cert-manager 更新 Secret，kubelet 把新文件同步进 Pod，frpc 容器里的脚本发现文件变化后让 frpc 重新加载证书。全程不中断服务，Pod 不重启。

确认自动加载是否发生：

```bash
kubectl -n "$RELEASE_NS" get certificate
kubectl -n "$RELEASE_NS" logs deploy/frp-ingress -c frpc | grep 'reload: applied'
curl -vI "https://mysite.$DOMAIN_SUFFIX/" 2>&1 | grep 'expire date'
```

### 6.2 修改配置

改 `my-values.yaml` 后重新执行安装命令：

```bash
helm upgrade frp-ingress ./deploy/chart \
  --namespace "$RELEASE_NS" -f my-values.yaml --wait --timeout 5m
```

| 要做的事 | 改哪里 |
|---|---|
| 允许新的命名空间发布 | `watchNamespaces` 追加，保留已有的；也可以启用下方全命名空间模式 |

**选一种模式，不要混用：**

| 想怎么用 | `watchAllNamespaces` | `watchNamespaces` |
|---|---|---|
| 只允许指定命名空间发布（默认） | `false` | 至少填一个，例如 `[frp-demo, apps]` |
| 新建命名空间也能直接发布 | `true` | `[]`，不要保留旧白名单 |

模式切换用 v0.4.0 的 Chart 和镜像一起升级。切换会重建单副本入口，已有站点可能短暂中断，不需要重启 VPS 的 `frps`。全局模式开启后，新建命名空间不需要再升级或重启。两种模式都只处理匹配 `ingressClass.name` 和域名后缀的 Ingress；共享集群建议用白名单或用准入规则限制哪些命名空间能声明哪些域名。

**如果 `my-values.yaml` 丢了**，先用 `helm list -A` 确认原来的 release，导出已保存的 values，再改其中的字段：

```bash
(umask 077; helm get values frp-ingress -n "$RELEASE_NS" -o yaml > my-values.recovered.yaml)
# 编辑 my-values.recovered.yaml 后，从对应版本的源码目录执行：
helm upgrade frp-ingress ./deploy/chart \
  -n "$RELEASE_NS" -f my-values.recovered.yaml --wait --timeout 5m
```

如果在用旧版，升级前还要把恢复文件的 `image.repository`、`image.digest` 对照第 3.5 节更新；保持原有域名、证书和 frps 配置。
| 升级控制器镜像 | `image.digest` 换成新摘要 |
| 更换证书来源 | `certificate` 一节 |

---

## 7. 卸载

按从小到大的顺序，任何一步都可以停在那里。

### 7.1 只撤掉一个站点

```bash
kubectl delete -f my-app-ingress.yaml
```

该域名立刻返回 `404`，其他站点不受影响。

### 7.2 卸载控制器

```bash
helm uninstall frp-ingress -n "$RELEASE_NS"
```

Chart 创建的资源会一并删除，包括 Chart 创建的 `Certificate`。下面这些是你手工创建的，需要自己清理。其中第二条只查看证书 Secret 是否还在，不删除它：

```bash
kubectl -n "$RELEASE_NS" delete secret frp-ingress-auth
kubectl -n "$RELEASE_NS" get secret frp-ingress-web-tls --ignore-not-found
kubectl -n "$RELEASE_NS" delete secret ghcr-pull --ignore-not-found
```

仅当两个命名空间都是为本示例专建、且确认没有其他应用时，才执行 `kubectl delete namespace "$RELEASE_NS" "$APP_NS"`；要保留证书就不要删除它所在的命名空间。私有 CA Secret 也只在确认没有其他实例使用时清理。

第二条只列出证书 Secret，不删除它。不再需要证书时执行下面这条；cert-manager 签发的证书 Secret 不属于 Helm release，需要手动删除：

```bash
kubectl -n "$RELEASE_NS" delete secret frp-ingress-web-tls --ignore-not-found
```

> 删除 `Certificate` 后，cert-manager 偶尔会重新签发一次 Secret。卸载后再查一遍，如果 Secret 还在而你不需要它，用上面的命令删除。

确认集群里没有残留，下面两条命令都不应有输出：

```bash
kubectl get ingressclass frp --ignore-not-found
kubectl get clusterrole | grep frp-ingress
```

### 7.3 撤掉 VPS 上的 frps

只有在这台 frps 专门为本项目安装、并且不再有其他客户端使用它时才执行。

```bash
ssh "$VPS_HOST"
```

```bash
sudo systemctl disable --now frps
sudo rm -f /etc/systemd/system/frps.service /etc/frp/frps.toml
sudo rm -f /etc/frp/frp-token
sudo systemctl daemon-reload
```

如果 frps 上还有别的代理在运行，不要执行这一步。

### 7.4 撤掉 DNS

删除 `*.k8s` 这条 A 记录。

---

## 8. 故障排查

| 现象 | 先看哪里 |
|---|---|
| 域名不解析 | `dig +short blog.k8s.example.com`；通配记录只覆盖一级子域名 |
| 证书报错 | 访问的域名是否在证书范围内；`kubectl -n "$RELEASE_NS" get certificate` 是否 `READY` |
| `404` | Ingress 的 `host` 拼写；若用白名单，命名空间是否在 `watchNamespaces` 里；`ingressClassName` 是否与 Helm 配置一致；`Exact` 路径是否多了或少尾斜杠 |
| `503` | 控制器是否就绪；Service 名或端口名是否写错；是否有重复路由 |
| `502` 或连接被重置 | frps 上该域名的注册是否仍在；后端是否有 Ready 的 Endpoint；后端是否真的是 HTTP |
| Pod 一直 `ContainerCreating` | 证书 Secret 是否存在；镜像是否能拉取 |
| frpc 日志反复重连 | `frp.serverAddr` 和 `frp.serverPort` 是否能从集群访问；token 是否正确 |
| 日志出现 `reload: frpc kept the previous certificate` | Secret 里的证书和私钥不匹配，修正后脚本会自动重试 |

常用命令：

```bash
kubectl -n "$RELEASE_NS" get pods,certificate
kubectl -n "$RELEASE_NS" logs deploy/frp-ingress -c frpc --tail=50
kubectl -n "$RELEASE_NS" logs deploy/frp-ingress -c controller --tail=50
kubectl -n "$APP_NS" get endpointslice -l kubernetes.io/service-name=my-app
```

VPS 上看 frps 是否收到注册（它只打印代理名和类型，不打印 token）：

```bash
ssh "$VPS_HOST" journalctl -u frps -n 30 -o cat
```

---

## 9. 附录 A：STCP 模式

`frp.mode: stcp` 是 v0.2 之前的方案，现在只在两种情况下使用：

- frps 的 `443` 不能用于本项目，也不方便新增一个 HTTPS 入口端口。
- 后端需要访客的真实 IP 地址。

它的代价是 VPS 上要多运行两个进程：一个 STCP visitor 和一个终止 TLS 的反向代理（Caddy 或 nginx），证书也必须同步到 VPS。相关文件在 `deploy/edge/stcp/`，其中：

| 路径 | 内容 |
|---|---|
| `deploy/edge/stcp/README.md` | 部署步骤，以及从 STCP 迁移到 https 模式的方法 |
| `deploy/edge/stcp/visitor/` | visitor 的配置模板、systemd 单元和 Caddy、nginx 的参考配置 |

---

## 10. 附录 B：文件清单与速查

| 路径 | 内容 |
|---|---|
| `deploy/chart/` | Helm Chart：控制器、frpc 边车、证书、RBAC、IngressClass |
| `deploy/chart/values.yaml` | 所有可配置项及其说明 |
| `deploy/edge/frps/` | 全新 VPS 上的 frps 配置和 systemd 单元 |
| `deploy/edge/stcp/` | STCP 模式的 VPS 侧文件 |
| `examples/mysite-tutorial.yaml` | 新手练习：四件套完整注释 |
| `examples/public-demo.yaml` | 两个域名的最小示例 |
| `.github/workflows/images.yml` | 推送后自动测试并构建双架构镜像 |

```bash
# 装
helm upgrade --install frp-ingress ./deploy/chart -n "$RELEASE_NS" -f my-values.yaml --wait

# 加站
kubectl apply -f my-app-ingress.yaml

# 看
kubectl -n "$RELEASE_NS" get pods
curl -fsS "https://my-app.$DOMAIN_SUFFIX/"

# 撤站
kubectl delete -f my-app-ingress.yaml

# 拆
helm uninstall frp-ingress -n "$RELEASE_NS"
```
