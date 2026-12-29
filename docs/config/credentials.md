# 每台 VPS 导入一次凭据

管理机使用 Bash。第一台设 `VPS_HOST=admin@203.0.113.10`（换成实际登录地址），第二台改地址，并把下文 `frp-ingress-auth` 和 `frp-ca` 分别换成 `west-auth` 和 `west-ca`。已有同名正确 Secret 就跳过。

**Token 只选一种导入方式。** 新装或已有 Token 文件时，在管理机执行下面命令。已有服务器把路径改为 VPS 上实际的 Token 文件路径。需有读取权限；不会把 Token 打印出来。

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

## 控制证书

网关始终校验 frps 身份。若使用私有 CA，按[控制证书教程](../FRP-7000-TLS.md)为服务端签发证书，把 CA 公钥证书复制到管理机，执行：

```bash
kubectl -n frp-system create secret generic frp-ca --from-file=ca.crt=./ca.crt
```

`server.address` 默认也是校验名。拨号用 IP 时在 `server.tls` 下另加 `serverName`，填证书 SAN 中的 DNS 名。使用系统信任的证书且名称匹配时，删掉示例中的 `tls` 行即可。不要上传 CA 私钥。
