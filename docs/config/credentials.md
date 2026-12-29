# 一台或多台 VPS：导入 Token 和控制 CA

**Token 按服务器分，控制 CA 按签发机构分，网站证书按域名分。** 只有一台 VPS 就只做 `vps01`；已配好第一台、现在加第二台，只做 `vps02`。同一台 VPS 新增域名，不用再导入 Token。

| 用途 | VPS 01 | VPS 02 | 在网关中填哪里 |
|---|---|---|---|
| frps 控制地址 | `frps.example.com` | `frps.example.net` | `spec.server.address` |
| 登录 frps 的 Token | `vps01-token` | `vps02-token` | `spec.server.tokenSecret` |
| 校验 frps 的 CA 公钥证书 | `vps01-ca` | `vps02-ca` | `spec.server.tls.caSecretName` |
| 网站域名后缀 | `example.com` | `example.net` | `spec.domains` |
| 自备网站证书（可选） | `example-com-tls` | `example-net-tls` | `spec.certificate.secretName` |

表中 Secret 列填的是 **Kubernetes 资源名称**，不是 Token 明文或文件路径。名称是约定，不要求改名。原来用 `east`、`west` 的网关，保留原 `metadata.name` 和已有 Secret 引用，避免新旧入口抢同一域名。

## 1. 准备目录（管理机）

先[安装管理器](../DEPLOYMENT.md)，再在能操作集群的电脑上打开 Bash。以下命令从仓库根目录执行，实际配置放在仓库外。先确认集群和命名空间正确。

```bash
kubectl config current-context
kubectl -n frp-system get secrets
mkdir -p "$HOME/frp-config/vps01" "$HOME/frp-config/vps02"
```

## 2. 输入 Token（推荐）

每台填这台 frps 正在使用的 Token，不含引号。输入不回显。以下命令只创建，不覆盖已有 Secret。已存在且正确就跳过；需要从文件读取可改用文末的 SSH 方式，**两种方式不要重复做**。

### VPS 01：单台服务器只执行这一段

```bash
(
  set -eo pipefail
  read -rs -p '输入 VPS 01 的 Token: ' TOKEN; echo
  test -n "$TOKEN" || { echo '未输入，已取消'; exit 1; }
  printf '%s' "$TOKEN" | kubectl -n frp-system create secret generic vps01-token --from-file=token=/dev/stdin
)
```

### VPS 02：第二台单独执行

```bash
(
  set -eo pipefail
  read -rs -p '输入 VPS 02 的 Token: ' TOKEN; echo
  test -n "$TOKEN" || { echo '未输入，已取消'; exit 1; }
  printf '%s' "$TOKEN" | kubectl -n frp-system create secret generic vps02-token --from-file=token=/dev/stdin
)
```

每份 Secret 内部的键都叫 `token`，不同的是 Secret 名。不要把 Token 写进网关 YAML、命令参数或 Git。

## 3. 导入控制 CA（按实际情况选一种）

默认校验 frps 身份（`verify` 不填等于 `true`）。已有可信控制证书时，按下面选择对应方式；若使用 FRP 默认临时证书且暂不校验证书，见本节末尾的 `verify: false`。

**两台使用不同私有 CA**：把各自的 `ca.crt` 公钥证书放入对应目录。不要复制 CA 私钥或 frps 私钥。只有一台时只执行第一条。

```bash
kubectl -n frp-system create secret generic vps01-ca --from-file=ca.crt="$HOME/frp-config/vps01/ca.crt"
kubectl -n frp-system create secret generic vps02-ca --from-file=ca.crt="$HOME/frp-config/vps02/ca.crt"
```

**两台共用同一私有 CA**：只创建 `vps01-ca`，两份网关的 `caSecretName` 都写 `vps01-ca`。Token 仍按服务器填写。

**使用系统信任的公信 CA**：对应服务器无需导入 CA，删掉该网关的 `caSecretName`。如果地址就是证书上的名称，可省略整段 `tls`。

若连接地址是 IP，证书却签给 DNS 名，按下面写。`serverName` 要匹配控制证书的 SAN，不是网站通配域名。

```yaml
server:
  address: 203.0.113.10
  port: 7000
  tokenSecret: vps01-token
  tls:
    caSecretName: vps01-ca
    serverName: frps.example.com
```

### 不校验证书（`verify: false`，兼容旧 frps）

如果暂时无法部署可信控制证书，可以在网关的 `server.tls` 中关闭服务端身份校验。**TLS 传输加密和 Token 认证仍然开启**，只是不再确认连接的证书是否可信。这是兼容选项，不是必需的。

```yaml
server:
  address: frps.example.com
  port: 7000
  tokenSecret: vps01-token
  tls:
    verify: false
```

- 不要同时填写 `caSecretName`，否则配置校验失败并提示错误。
- `serverName` 可省略，默认使用 `server.address`。
- 每台需要关闭校验的服务器分别填写；其他网关不受影响。
- 适用于已有 frps 使用临时自签证书或私有 CA 的旧环境，正式环境仍建议配置可信控制证书与 [FRP 7000 教程](../FRP-7000-TLS.md)。

升级自 v0.6.0 时需先更新 CRD：`kubectl apply --server-side -f deploy/chart/crds/`。

## 4. 检查名称和键，不显示凭据内容

```bash
kubectl -n frp-system get secrets -o go-template='{{range .items}}{{.metadata.name}}{{"\t"}}{{range $key, $value := .data}}{{$key}}{{" "}}{{end}}{{"\n"}}{{end}}'
```

两台独立私有 CA 的示例输出（顺序不限）：

```text
vps01-token   token
vps01-ca      ca.crt
vps02-token   token
vps02-ca      ca.crt
```

下一步：[配置网站证书](certificate.md)，再选[单台单域名](single-server.md)、[单台多域名](single-multi.md)或[多台多域名](multi-server.md)。

## 可选：直接从 VPS 的 Token 文件导入

这是第 2 步的替代方法。需要 SSH 登录、免交互 sudo 和正确的 Token 路径。把登录地址换成实际值，单台只运行第一条 `import_token` 调用。若凭据写在 `frps.toml` 中，请用第 2 步，不要读取整个配置文件作为 Token。

```bash
import_token() (
  set -eo pipefail
  TOKEN=$(ssh -T "$1" 'sudo -n cat /etc/frp/frp-token')
  test -n "$TOKEN"
  printf '%s' "$TOKEN" | kubectl -n frp-system create secret generic "$2" --from-file=token=/dev/stdin
)
import_token admin@203.0.113.10 vps01-token
import_token admin@203.0.113.20 vps02-token
```
