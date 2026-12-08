# FRP 7000 控制通道：用普通 frpc 校验服务端身份

适用于 FRP 0.72.0 和 TOML 配置。不需要 Kubernetes、Helm 或容器。示例地址 `203.0.113.10` 是文档保留地址，实际操作时换成自己的 VPS IP。

```text
本机 frpc → VPS:7000 → frps 出示控制证书
           ← 验证证书链 + SAN → 通过后才进入 FRP Token 登录
浏览器  → 业务 HTTPS:443       （另一条链路，不用这张控制证书）
```

- `serverAddr` 决定连接到哪里；`transport.tls.serverName` 决定证书必须证明自己叫什么。可以连接 IP，同时校验 `frps.example.com`，这个名字不必用于 DNS 解析。
- `trustedCaFile` 指向客户端信任的 CA 公钥证书。客户端不用拿服务端私钥或 CA 私钥。
- Token 是 `frps` 验证 `frpc`；本教程的证书是 `frpc` 验证 `frps`。不是双向 TLS。

## 1. 生成控制通道证书

在可信管理机创建专用工作目录；以下示例需 OpenSSL 1.1.1+（或 3.x）。同一套 CA 不要和公网网站私钥混用。

```sh
umask 077
mkdir frp-control-pki
cd frp-control-pki
openssl req -x509 -newkey rsa:3072 -sha256 -days 1825 \
  -subj '/CN=FRP Control Root CA' \
  -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign' \
  -keyout ca.key -out ca.crt

openssl req -new -newkey rsa:2048 -nodes -sha256 \
  -subj '/CN=frps.example.com' -keyout server.key -out server.csr

cat > server.ext <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:frps.example.com
EOF

openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key \
  -CAcreateserial -days 365 -sha256 -extfile server.ext -out server.crt
openssl verify -CAfile ca.crt -verify_hostname frps.example.com server.crt
```

预期 `server.crt: OK`。通过 SSH 等已认证的通道把 `server.crt` 和 `server.key` 安装到 VPS `/etc/frp/control/`；`server.key` 仅让 `frps` 的运行账号读取。只把 `ca.crt` 分发到运行 `frpc` 的机器，并确认是你签发的那一张。`ca.key` 留在管理机，设置口令并妥善备份，不上传到 VPS 或客户端。

## 2. 服务端：在现有 frps.toml 补两行

备份服务当前使用的配置，把这两行合并到现有配置的顶层（放在所有 `[table]` / `[[array]]` 之前），不要覆盖原有 Token、端口和代理配置。

```toml
transport.tls.certFile = "/etc/frp/control/server.crt"
transport.tls.keyFile = "/etc/frp/control/server.key"
```

确认 `bindPort = 7000`，配置与私钥可被服务读取。执行 `frps verify -c /etc/frp/frps.toml`（路径换成 systemd 实际使用的路径），再在维护窗口 `sudo systemctl restart frps`。查看 `systemctl is-active frps` 和 `sudo journalctl -u frps -n 30 --no-pager`。已有连接会短暂断开；这次先不改 `transport.tls.force`，也不换 Token。`force = true` 的作用是拒绝未使用 TLS 的客户端，不等于客户端已经校验服务端。

## 3. 客户端：普通 frpc.toml 完整示例

以下配置可先只验证登录，不包含 `[[proxies]]`，不会因此新增暴露端口。把 CA 证书、现有 Token 文件和 `frpc.toml` 放在同一目录，从该目录运行。现有客户端只要合并三项 `transport.tls.*` 即可，保留原有认证、代理配置。Token 文件权限建议 `0600`，不要提交到 Git。

```toml
serverAddr = "203.0.113.10"
serverPort = 7000
loginFailExit = true

auth.method = "token"
auth.tokenSource.type = "file"
auth.tokenSource.file.path = "./frp-token"

transport.tls.enable = true
transport.tls.trustedCaFile = "./ca.crt"
transport.tls.serverName = "frps.example.com"
```

```sh
frpc verify -c ./frpc.toml
frpc -c ./frpc.toml
```

`verify` 检查配置，不验证远端。第二条看到 `login to server success` 才说明连接、TLS 校验和 Token 登录通过。测试完成按 Ctrl+C。Systemd 长期运行时，建议把证书和 Token 路径改为绝对路径，避免工作目录不同。

## 4. 反向验证和排错

复制一份测试客户端配置，将副本中的 `transport.tls.serverName` 改为 `wrong.invalid`，运行副本；应在 TLS 阶段退出并报告证书名称不匹配。再用正确配置确认能成功。不要为通过测试而放宽正式客户端校验。

| 错误 | 优先检查 |
|---|---|
| `x509: certificate signed by unknown authority` | 客户端是否用对 CA、`frps` 是否加载了新证书 |
| `certificate is valid for …, not …` | `serverName` 是否与证书 SAN 一致 |
| `expired or is not yet valid` | 证书日期和两端系统时间 |
| 连接超时或被拒绝 | `serverAddr`、控制端口、防火墙及 `frps` 进程 |
| TLS 正常但登录失败 | 双方 Token 和认证配置是否一致 |

已有线上业务时，升级后还要检查原客户端是否重连、代理是否注册、业务是否真正可访问。服务异常时恢复事前备份的 `frps.toml` 并重启；已经启用严格校验的客户端若遇到回退后的旧证书，也需按变更计划协调回退，不能只回退一端。

## 5. 续期

用 `openssl x509 -in server.crt -noout -enddate` 查看到期时间。在到期前用同一个 CA 签发新服务端证书，验证证书链和 SAN，部署后在维护窗口重启 `frps` 并重做登录测试。同一个 CA 未更换时，客户端不需要更新 `ca.crt`。这张控制证书独立于网站 `443` 证书，网站的自动续期不会替换它。

参考：[FRP 官方：自定义 TLS 协议加密](https://gofrp.org/en/docs/features/common/network/network-tls/)。
