# 全新 VPS：安装 frps

适用：Linux amd64 / arm64、支持 `LoadCredential` 的 systemd。确认 7000、443、80 空闲；若已有 frps，请看[已有 frps](existing.md)。安全组放行公网 TCP 443、80，TCP 7000 只需允许集群连接。

**B1. 在管理机**的仓库目录，把配置和服务文件传到 VPS 登录用户的家目录：

```bash
VPS_HOST=admin@203.0.113.10  # 改成你的 SSH 登录地址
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

最后显示 `active` 再继续。失败时先看 `sudo journalctl -u frps -n 30 --no-pager`，不要重复生成 Token。新装模板用自动生成的控制证书，新网关强制校验身份，必须按[控制通道证书教程](../FRP-7000-TLS.md)配置可信证书，注意让 systemd 服务账户有权读取证书和私钥。

下一步：[导入凭据](../config/credentials.md)。
