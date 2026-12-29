# FRP Ingress 部署教程 · v0.5.0

目标：用一个公网 VPS，让浏览器通过 `https://mysite.k8s.example.com` 访问内网 Kubernetes / K3s 的示例网站。

**先做第 1 步，第 2 步只选一条路线，再做第 3、4 步。** 如果集群里已经装过这个控制器，请改看[升级与回滚](UPGRADE.md)。

| 你的情况 | 第 2 步做什么 |
|---|---|
| VPS 已经运行 frps | [路线 A：检查并按需修改](#existing)。不要重装，不要重新生成 Token。 |
| VPS 没装过 frps | [路线 B：全新安装](#fresh)。只装 frps，frpc 由集群启动。 |

## 1. 准备代码和域名（管理机）

管理机就是平时能用 `kubectl` 操作集群的电脑。准备 Bash、Git、Helm 3 或 4、SSH 和 curl。集群需 Kubernetes 1.24+，节点能拉取公开镜像；无需 GitHub 令牌或 PVC。以下命令在同一个管理机终端执行，标注“VPS”的部分另开窗口。

```bash
kubectl config current-context
kubectl get nodes
helm list -A
kubectl get ingressclass
git clone --depth 1 --branch v0.5.0 https://github.com/hhqyb/frp-ingress-controller-public.git
cd frp-ingress-controller-public
```

确认集群正确，且没有其他入口占用 `frp` 这个类名。下面三行换成自己的值：

```bash
VPS_HOST=root@203.0.113.10       # VPS 的 SSH 登录地址
VPS_IP=203.0.113.10              # 网站公网入口 IP
DOMAIN=k8s.example.com           # 不带 https://，也不带 *.
```

在 DNS 服务商添加 A 记录，值为 VPS 公网 IP。假设你管理 `example.com`，主机记录填 `mysite.k8s` 即可；若希望以后自动覆盖更多站点，可改为 `*.k8s`。不要覆盖现有业务。网站证书 `*.k8s.example.com` 只覆盖一级子域名，不覆盖后缀本身。

## 2. 准备 frps（VPS，A、B 二选一）

<a id="existing"></a>
### A. 已有 frps：先检查，只补缺少的项

**A1. 找到正在用的配置。** 以下以 systemd 管理的 FRP 0.72.0、TOML 格式、Token 认证为例。若用 Docker，请查看容器启动参数和挂载的配置文件，不要在宿主机另起一套 frps。

```bash
sudo systemctl status frps --no-pager
sudo systemctl show frps -p ExecStart
sudo ss -ltnp | grep -E ':(80|443|7000)\b'
```

从 `ExecStart` 找到程序路径和 `-c` 后面的配置路径，再改下面两行。不要直接打印整个配置，里面可能有 Token。

```bash
BIN=/usr/local/bin/frps
CONF=/etc/frp/frps.toml
sudo grep -E '^[[:space:]]*(bindAddr|bindPort|vhostHTTPPort|vhostHTTPSPort|auth.method|transport.tls.certFile)[[:space:]]*=' "$CONF"
```

| 检查项 | 已有配置怎么处理 |
|---|---|
| `bindPort` | 例如现有值 `17000`，就保留它，第 3 步 `serverPort` 也填 `17000`。集群必须能连到这个端口。 |
| `vhostHTTPSPort = 443` | 已有就不改。缺失且 443 空闲才添加。若 443 已由 Nginx、Caddy 或别的进程占用，先解决端口归属，不要停掉原站点。 |
| `vhostHTTPPort = 80` | 需要 HTTP 跳转或代理时才用。80 已占用或只需 HTTPS，可以不加，第 3 步填 `http.mode: disabled`。 |
| Token、控制证书 | 复用原凭据。不要改其他客户端使用的 Token、TLS 策略或现有代理。若仅支持 OIDC 或强制客户端证书，本教程的 Token 配置不能直接使用。 |

**端口和认证都符合要求？跳到第 3 步，不用重启。** 先确认没有其他 frpc 注册同一通配域名，且安全组放行 443、可选的 80，以及集群到控制端口的连接。

**A2. 确实缺少端口时才修改。** 示例：原来只有 `bindPort = 17000`，想启用 HTTPS 和自动跳转。先备份：

```bash
BACKUP="$CONF.bak.$(date +%Y%m%d-%H%M%S)"
sudo cp -p "$CONF" "$BACKUP"
echo "$BACKUP"
sudoedit "$CONF"
```

把缺少的行加到 TOML **顶层**，放在第一个 `[表名]` 之前。已存在的键不要重复添加，不要拿下面两行覆盖整个文件。

```toml
vhostHTTPSPort = 443
vhostHTTPPort = 80
```

重启共享 frps 会短暂断开现有客户端。选好维护时间，先检查配置，通过后才重启：

```bash
sudo "$BIN" verify -c "$CONF" && sudo systemctl restart frps
sudo systemctl is-active frps
sudo ss -ltnp | grep -E ':(80|443)\b'
```

若服务使用 systemd `LoadCredential`，直接运行 `verify` 可能访问不到运行时凭据，应在相同凭据环境下验证，不能跳过校验强行重启。若重启后原业务异常，在同一终端执行 `sudo cp -p "$BACKUP" "$CONF" && sudo systemctl restart frps` 恢复。确认原业务正常后，**跳过 B，直接做第 3 步**。

<a id="fresh"></a>
### B. 全新 VPS：安装 frps

适用：Linux amd64 / arm64、支持 `LoadCredential` 的 systemd。确认 7000、443、80 空闲；若已有 frps，请回到 A。安全组放行公网 TCP 443、80，TCP 7000 只需允许集群连接。

**B1. 在管理机**的仓库目录，把配置和服务文件传到 VPS 登录用户的家目录：

```bash
scp deploy/edge/frps/frps.toml deploy/edge/frps/frps.service "$VPS_HOST:"
```

**B2. 在 VPS** 用同一登录用户执行，自动选择 CPU 架构并校验下载包。只在新机器上运行：

```bash
(
  set -eu
  case "$(uname -m)" in
    x86_64) ARCH=amd64; SHA=daf719b32ca2778770bb92955e231a07414d754378b9af328aa2642862479804 ;;
    aarch64|arm64) ARCH=arm64; SHA=02180b857480302fd934e9ddbd50fe2f73229f99062f88756abc6de9df5e95cf ;;
    *) echo '请从 FRP 官方发布页选择对应架构'; exit 1 ;;
  esac
  cd "$(mktemp -d)"
  PKG=frp_0.72.0_linux_$ARCH
  curl -fL -o frp.tar.gz "https://github.com/fatedier/frp/releases/download/v0.72.0/$PKG.tar.gz"
  echo "$SHA  frp.tar.gz" | sha256sum -c -
  tar -xzf frp.tar.gz "$PKG/frps"
  sudo install -m 0755 "$PKG/frps" /usr/local/bin/frps
  sudo install -d -m 0755 /etc/frp
  sudo install -m 0644 "$HOME/frps.toml" /etc/frp/frps.toml
  sudo install -m 0644 "$HOME/frps.service" /etc/systemd/system/frps.service
  sudo sh -ec 'umask 077; set -C; openssl rand -hex 32 > /etc/frp/frp-token'
  sudo systemctl daemon-reload
  sudo systemctl enable --now frps
  sudo systemctl is-active frps
)
```

最后显示 `active` 再继续。失败时先看 `sudo journalctl -u frps -n 30 --no-pager`，不要重复生成 Token。新装模板用自动生成的控制证书，正式使用前建议按[控制通道证书教程](FRP-7000-TLS.md)配置可信证书，注意让 systemd 服务账户有权读取证书和私钥。

## 3. 安装集群入口（管理机，A、B 从这里汇合）

### 3.1 创建命名空间并导入 Token

`frp-system` 放入口，`frp-demo` 放示例网站。已存在的命名空间跳过创建。

```bash
kubectl create namespace frp-system
kubectl create namespace frp-demo
```

**Token 只选一种导入方式。** 走 B 或已有 Token 文件时，在管理机执行下面命令。A 路线把路径改为 VPS 上实际的 Token 文件路径。需有读取权限；不会把 Token 打印出来。

```bash
(
  set -eo pipefail
  TOKEN=$(ssh -T "$VPS_HOST" 'sudo -n cat /etc/frp/frp-token')
  test -n "$TOKEN"
  printf '%s' "$TOKEN" | kubectl -n frp-system create secret generic frp-ingress-auth --from-file=token=/dev/stdin
)
```

**已有 frps 把 Token 写在 `auth.token` 里，或 SSH 不能免交互执行 sudo？** 不用改服务端，改用下面的 Bash 命令，粘贴原 Token 的值（不含引号）并回车，输入不会回显：

```bash
read -rs -p '输入已有 frps Token: ' TOKEN; echo
if [ -n "$TOKEN" ]; then
  printf '%s' "$TOKEN" | kubectl -n frp-system create secret generic frp-ingress-auth --from-file=token=/dev/stdin
fi
unset TOKEN
```

两种方式都应看到 `secret/frp-ingress-auth created`。不要将 Token 写入 values 或上传到 Git。

### 3.2 准备网站证书，二选一

- **集群有 cert-manager**：执行 `kubectl get clusterissuer`，记下能验证你域名的 DNS-01 签发器名称，确认 `READY=True`。下一步用它自动申请通配证书。
- **自备网站证书**：运行下方命令，下一步把 `certManager.enabled` 改为 `false`。证书需要覆盖 `mysite.你的后缀`，例如 `*.k8s.example.com`。

```bash
kubectl -n frp-system create secret tls frp-ingress-web-tls \
  --cert=fullchain.pem --key=privkey.pem
```

### 3.3 保存 my-values.yaml

在仓库根目录新建 `my-values.yaml`，复制下面的配置。改好 **域名后缀、frps 地址、控制端口、签发器**。这里写的是实际值，YAML 不会自动读取终端变量。

```yaml
image:
  repository: ghcr.io/hhqyb/frp-ingress-controller-public
  tag: v0.5.0
  digest: sha256:91789801a2e5e94a3d3e016cfbd488bac54324966d58d42bad67a52ac686ffd0

domainSuffix: k8s.example.com    # 与第 1 步 DOMAIN 一致，不带 *.
ingressClass:
  name: frp
watchAllNamespaces: false
watchNamespaces: [frp-demo]
http:
  mode: redirect                 # 没开 80 时改为 disabled
frp:
  mode: https
  serverAddr: 203.0.113.10       # 集群能访问的 VPS 地址，不带协议或端口
  serverPort: 7000               # 已有 frps 就填它的 bindPort
  user: k8s-edge                 # 避免与现有客户端的代理名冲突
  existingSecret: frp-ingress-auth
  tls:
    verify: false                # 仅限未配可信控制证书的初次测试，已有证书见下文
certificate:
  secretName: frp-ingress-web-tls
  certManager:
    enabled: true
    issuerRef:
      kind: ClusterIssuer
      name: letsencrypt-dns01    # 换成第 3.2 步查到的名称
```

**已有 frps 的修改示例**：假设它监听 `17000`，用私有 CA 签发了 `frps.example.com` 控制证书，80 已被其他程序占用。先把 CA 公钥证书 `ca.crt` 放到管理机当前目录：

```bash
kubectl -n frp-system create secret generic frp-ingress-control-ca --from-file=ca.crt=./ca.crt
```

然后用下面的内容**替换**上面 `http:` 和 `frp:` 两段，其余不动。公信 CA 签发时，跳过导入 CA，并删除 `caSecretName` 一行，保留 `verify: true`。`serverName` 必须与控制证书上的名称一致，跟网站的 `domainSuffix` 无关。

```yaml
http:
  mode: disabled
frp:
  mode: https
  serverAddr: 203.0.113.10
  serverPort: 17000
  user: k8s-edge
  existingSecret: frp-ingress-auth
  tls:
    verify: true
    serverName: frps.example.com
    caSecretName: frp-ingress-control-ca
```

### 3.4 安装并确认连接

```bash
helm lint ./deploy/chart -f my-values.yaml
helm install frp-ingress ./deploy/chart -n frp-system -f my-values.yaml --wait --timeout 5m
kubectl -n frp-system get pods
kubectl -n frp-system logs deploy/frp-ingress -c frpc --tail=30
```

看到 `2/2 Running`、`login to server success` 和 `start proxy success` 再继续。若启用 HTTP，还要看到 `ingress-http` 注册成功。等待签发时短暂出现 `FailedMount` 可能是证书尚未生成，先查看 `kubectl -n frp-system describe certificate frp-ingress-web-tls`，不要反复卸载重装。

## 4. 发布第一个站点（管理机）

```bash
sed "s/k8s\.example\.com/$DOMAIN/g" examples/mysite-tutorial.yaml > mysite.local.yaml
kubectl apply -f mysite.local.yaml
kubectl -n frp-demo rollout status deploy/mysite --timeout=2m
curl -fsS --resolve "mysite.$DOMAIN:443:$VPS_IP" "https://mysite.$DOMAIN/"
```

看到 **“上线成功”** 就说明从 VPS 到业务 Pod 的 HTTPS 链路已通。再用浏览器打开 `https://mysite.你的后缀/`。如果只有 `--resolve` 能访问，先查 DNS。**第一次部署到这里就完成了。**

---

## 5. 以后怎么加站点

### 5.1 发布第一个站点

第 4 步的示例已经包含 Deployment、Service 和 Ingress。若业务已有 Service，只需添加 Ingress，不必再装控制器。下面各例沿用 `ingressClassName: frp`，自定义类名时同步修改。

### 5.2 真实案例：把已有的 Gitea 接进来

```bash
kubectl -n gitea get svc gitea
kubectl -n gitea get endpointslice -l kubernetes.io/service-name=gitea
```

如果看到 `3000:30300/TCP`，填左边的 **3000**，不是 NodePort 30300。先确认应用有就绪后端，按第 5.3 节把 `gitea` 加入监听范围，再执行：

```bash
kubectl -n gitea create ingress gitea-frp --class=frp \
  --rule="gitea.$DOMAIN/*=gitea:3000" --dry-run=client -o yaml > gitea.local.yaml
kubectl apply --dry-run=server -f gitea.local.yaml
kubectl apply -f gitea.local.yaml
curl -I --resolve "gitea.$DOMAIN:443:$VPS_IP" "https://gitea.$DOMAIN/"
```

确认页面或登录跳转符合预期，再添加对应的 DNS 记录。此规则只发布 Web，不发布 SSH。后端必须提供 HTTP，Service 与 Ingress 同命名空间。不要在业务 Ingress 加 `spec.tls` 或 `defaultBackend`。

### 5.3 在新命名空间发布第二个网站

先 `kubectl create namespace apps`。默认白名单模式下，把 `my-values.yaml` 中的 `watchNamespaces` 改成 `[frp-demo, apps]`，保留其他原有项。若想自动监听所有新命名空间，改成 `watchAllNamespaces: true` 和 `watchNamespaces: []`。共享集群请限制哪些用户能通过这个类发布域名。

只在改过 values 时执行升级，单副本入口会短暂中断：

```bash
helm upgrade frp-ingress ./deploy/chart -n frp-system -f my-values.yaml --wait --timeout 5m
```

已经开启全局监听就跳过升级，直接发布第二个网站：

```bash
sed -e 's/namespace: frp-demo/namespace: apps/g' -e "s/mysite\.k8s\.example\.com/lab.$DOMAIN/g" \
  examples/mysite-tutorial.yaml > lab.local.yaml
kubectl apply -f lab.local.yaml
kubectl -n apps rollout status deploy/mysite --timeout=2m
curl -fsS --resolve "lab.$DOMAIN:443:$VPS_IP" "https://lab.$DOMAIN/"
```

### 5.4 前端和 API 共用一个域名

假设 `apps` 中有 `portal-web` 和 `portal-api` 两个 HTTP Service，端口均为 80：

```bash
kubectl -n apps create ingress portal --class=frp \
  --rule="portal.$DOMAIN/api*=portal-api:80" --rule="portal.$DOMAIN/*=portal-web:80"
```

`/api/users` 到 API，`/apix` 和 `/` 到前端。不会剥掉 `/api`。支持 WebSocket 的后端也用普通 Ingress，客户端连接 `wss://`。

### 5.5 HTTP 模式

`redirect` 默认返回 308，`proxy` 允许明文 HTTP，`disabled` 不注册 HTTP。前两种都要在 frps 配置 `vhostHTTPPort = 80`。用 `curl -I "http://mysite.$DOMAIN/"` 验证默认跳转，不要加 `-L`。

<a id="59-多网关一次安装发布两组域名"></a>
### 5.6 多网关：一次安装发布两组域名

**这是另一种安装方式，不要在第 3 步的单入口旁直接重复安装。** 已装单入口先看[迁移提示](UPGRADE.md)。

1. 复制 [gateways.yaml](../examples/gateways.yaml) 为 `gateways.local.yaml`，修改 `east`、`west` 的域名、地址、端口和签发器。不再填顶层 `domainSuffix` 和 `frp.serverAddr`。
2. 每台 VPS 按第 2 步检查。共用一台时，两项填写相同的控制地址、端口和 TLS 设置，可以共用 Token Secret；不同 VPS 各用自己的 Token。每个网关使用独立网站证书 Secret。
3. 确认 `frp-system` 和 `apps` 已存在，`frp` 类名未占用。以下按示例使用两个 Token 文件、east 私有 CA、west 公信 CA，签发器必须能验证对应域名。示例固定兼容的 v0.4.0 镜像，Chart 必须是 v0.5.0。

```bash
kubectl -n frp-system create secret generic east-auth --from-file=token=./east.token
kubectl -n frp-system create secret generic west-auth --from-file=token=./west.token
kubectl -n frp-system create secret generic east-control-ca --from-file=ca.crt=./east-ca.crt
helm install edge ./deploy/chart -n frp-system -f gateways.local.yaml --wait --timeout 5m
kubectl -n frp-system get deploy,certificate
```

4. 假设 `apps` 里的 `portal` Service 端口是 80，把下方域名换成真实值，将两个域名分别解析到对应 VPS：

```bash
kubectl -n apps create ingress portal-web --class=frp \
  --rule='portal.example.com/*=portal:80' --rule='portal.example.net/*=portal:80'
```

分别访问两个网址。检查日志时用 `deploy/edge-east` 或 `deploy/edge-west`，不要用单入口的 Deployment 名。多网关不支持 STCP、离线 PVC 和相互重叠的后缀。

## 6. 出错时先看这里

| 现象 | 先查什么 |
|---|---|
| `ImagePullBackOff` | `kubectl -n frp-system describe pod`，看节点拉取镜像的报错 |
| `FailedMount` 持续出现 | 检查 `frp-ingress-auth`、`frp-ingress-web-tls` 和选用的 CA Secret 是否在 `frp-system` |
| `x509` / 登录失败 | 核对第 2 步控制端口、Token、CA 和证书名；[控制通道校验](FRP-7000-TLS.md) |
| `router config conflict` | 检查旧 frpc 是否还注册着相同域名；不要直接停共享 frps |
| `404` | 检查域名、路径、类名和命名空间是否在监听范围 |
| `503` / `502` | 检查 Service 名、端口、重复规则和 Endpoint；后端应为 HTTP |

## 7. 只撤示例或卸载入口

只撤第 4 步的示例：`kubectl delete -f mysite.local.yaml`。这不会删除其他站点。

确认所有站点都不再依赖该入口后，才执行 `helm uninstall frp-ingress -n frp-system --wait`（多网关示例的安装名是 `edge`）。手动创建的 Secret 和业务资源可能保留，逐一确认归属后再清理。**不要删除共享命名空间、公共签发器、共享 DNS 记录或原有 frps。**
