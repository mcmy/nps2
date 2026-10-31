# NPS 内网穿透 (全修)

[![GitHub Stars](https://img.shields.io/github/stars/mcmy/nps2.svg)](https://github.com/mcmy/nps2)
[![GitHub Forks](https://img.shields.io/github/forks/mcmy/nps2.svg)](https://github.com/mcmy/nps2)
[![Release](https://github.com/mcmy/nps2/workflows/Release/badge.svg)](https://github.com/mcmy/nps2/actions)
[![GitHub All Releases](https://img.shields.io/github/downloads/mcmy/nps2/total)](https://github.com/mcmy/nps2/releases)

> 在 [GitHub](https://github.com/mcmy/nps2) 点击右上角 ⭐ Star 以支持我在空闲时间继续开发

> 由于 GitHub 限制浏览器语言为中文（Accept-Language=zh-CN) 访问 *.githubusercontent.com ，图标可能无法正常显示。

- [English](https://github.com/mcmy/nps2/blob/main/README.md)

---

## 简介

NPS 是一款轻量高效的内网穿透代理服务器，支持多种协议（TCP、UDP、HTTP、HTTPS、SOCKS5 等）转发。它提供直观的 Web 管理界面，使得内网资源能安全、便捷地在外网访问，同时满足多种复杂场景的需求。

本仓库基于 [github.com/djylb/nps](https://github.com/djylb/nps) 二次开发，当前项目地址已迁移到 [github.com/mcmy/nps2](https://github.com/mcmy/nps2)。

由于[NPS](https://github.com/ehang-io/nps)停更已久，本仓库整合社区更新二次开发而来。

- **提问前请先查阅：**  [文档](https://d-jy.net/docs/nps/) 与 [Issues](https://github.com/mcmy/nps2/issues)
- **欢迎参与：**  提交 PR、反馈问题或建议，共同推动项目发展。
- **讨论交流：**  加入 [Telegram 交流群](https://t.me/npsdev) 与其他用户交流经验。
- **Android：**  [djylb/npsclient](https://github.com/djylb/npsclient)
- **OpenWrt：**  [djylb/nps-openwrt](https://github.com/djylb/nps-openwrt)
- **Mirror：**  [djylb/nps-mirror](https://github.com/djylb/nps-mirror)

![NPS Web UI](https://cdn.jsdelivr.net/gh/mcmy/nps2/image/web.png)

---

## 主要特性

- **多协议支持**  
  TCP/UDP 转发、HTTP/HTTPS 转发、HTTP/SOCKS5 代理、P2P 模式、Proxy Protocol支持、HTTP/3支持等，满足各种内网访问场景。

- **跨平台部署**  
  支持 Linux、Windows 等主流平台，可轻松安装为系统服务。

- **Web 管理界面**  
  实时监控流量、连接情况以及客户端状态，操作简单直观。

- **安全与扩展**  
  内置加密传输、流量限制、到期限制、证书管理续签等多重功能，保障数据安全。

- **多连接协议**  
  支持 TCP、KCP、TLS、QUIC、WS、WSS 协议连接服务器。

---

## 安装与使用

更多详细配置请参考 [文档](https://d-jy.net/docs/nps/)（部分内容可能未更新）。

### [Android](https://github.com/djylb/npsclient) | [OpenWrt](https://github.com/djylb/nps-openwrt)

### Docker 部署

***Docker Hub（默认）***： [NPS](https://hub.docker.com/r/gitmcmy/nps) [NPC](https://hub.docker.com/r/gitmcmy/npc)

***GHCR（备用）***： [NPS](https://github.com/mcmy/nps2/pkgs/container/nps) [NPC](https://github.com/mcmy/nps2/pkgs/container/npc)

> 有真实IP获取需求可配合 [mmproxy](https://github.com/djylb/mmproxy-docker) 使用。例如：SSH

#### NPS 服务端
```bash
docker pull gitmcmy/nps
docker run -d --restart=always --name nps --net=host -v $(pwd)/conf:/conf -v /etc/localtime:/etc/localtime:ro gitmcmy/nps
```

GHCR 备用：

```bash
docker pull ghcr.io/mcmy/nps
docker run -d --restart=always --name nps --net=host -v $(pwd)/conf:/conf -v /etc/localtime:/etc/localtime:ro ghcr.io/mcmy/nps
```

> **提示：** NPS 安装完成后，请先修改 `nps.conf`（如监听端口、Web 管理账号等）再启动服务。

#### NPC 客户端
```bash
docker pull gitmcmy/npc
docker run -d --restart=always --name npc --net=host gitmcmy/npc -server=xxx:123,yyy:456 -vkey=key1,key2 -type=tls,tcp -log=off
```

GHCR 备用：

```bash
docker pull ghcr.io/mcmy/npc
docker run -d --restart=always --name npc --net=host ghcr.io/mcmy/npc -server=xxx:123,yyy:456 -vkey=key1,key2 -type=tls,tcp -log=off
```

> **提示：** `-server`、`-vkey`、`-type` 等参数请从 NPS Web 管理端的客户端页面复制，避免手动填写错误。

### 服务端安装

#### Linux
```bash
# 安装（默认配置路径：/etc/nps/；二进制文件路径：/usr/bin/）
wget -qO- https://fastly.jsdelivr.net/gh/mcmy/nps2@main/install.sh | sudo sh -s nps
nps install
nps start|stop|restart|uninstall

# 更新
nps update && nps restart
```

> **提示：** 首次安装后请先编辑 `/etc/nps/nps.conf`，确认配置无误后再执行 `nps start`。

#### Windows
> Windows 7 用户请使用 old 结尾版本 [64](https://github.com/mcmy/nps2/releases/latest/download/windows_amd64_server_old.tar.gz) / [32](https://github.com/mcmy/nps2/releases/latest/download/windows_386_server_old.tar.gz)
```powershell
.\nps.exe install
.\nps.exe start|stop|restart|uninstall

# 更新
.\nps.exe stop
.\nps-update.exe update
.\nps.exe start
```

### 客户端安装

#### Linux
```bash
wget -qO- https://fastly.jsdelivr.net/gh/mcmy/nps2@main/install.sh | sudo sh -s npc
/usr/bin/npc install -server=xxx:123,yyy:456 -vkey=xxx,yyy -type=tls -log=off
npc start|stop|restart|uninstall

# 更新
npc update && npc restart
```

> **提示：** `npc install` 命令中的参数请以 NPS Web 管理端客户端页面生成的命令为准。

#### Windows
> Windows 7 用户请使用 old 结尾版本 [64](https://github.com/mcmy/nps2/releases/latest/download/windows_amd64_client_old.tar.gz) / [32](https://github.com/mcmy/nps2/releases/latest/download/windows_386_client_old.tar.gz)
```powershell
.\npc.exe install -server="xxx:123,yyy:456" -vkey="xxx,yyy" -type="tls,tcp" -log="off"
.\npc.exe start|stop|restart|uninstall

# 更新
.\npc.exe stop
.\npc-update.exe update
.\npc.exe start
```

> **提示：** 客户端支持同时连接多个服务器，示例：  
> `npc -server=xxx:123,yyy:456,zzz:789 -vkey=key1,key2,key3 -type=tcp,tls`  
> 这里 `xxx:123` 使用 tcp, `yyy:456` 和 `zzz:789` 使用tls

> 如需连接旧版本服务器请添加 `-proto_version=0`

---

### 安全密钥登录

登录控制台后，打开侧栏的「安全密钥」，输入便于识别的名称并点击「绑定安全密钥」，按浏览器提示完成 PIN、指纹或面容验证。管理员和普通客户端账号分别管理自己的密钥，可绑定多个密钥，并随时移除。

绑定后，在登录页点击「使用安全密钥登录」，无需输入账号、密码、图形验证码或动态验证码。密钥必须支持可发现凭据（resident key / passkey）及用户验证；不支持这些能力的旧式 U2F 密钥无法用于该登录方式。原有密码登录继续可用。

此功能需要 HTTPS（本地开发可使用 localhost）。绑定和登录应使用相同的站点来源（协议、域名和端口）。反向代理应保留 Host；如果代理改写 Host，请在 `nps.conf` 中设置 `passkey_origin=https://你的控制台域名`，不要包含路径，即使配置了 `web_base_url` 也不需要附加路径。

凭据公钥保存在运行配置目录的 `conf/passkeys.json`，文件权限为 `0600`，应与配置一起备份；私钥保留在安全密钥或系统凭据管理器中。验证挑战有效期为五分钟且只能使用一次，服务重启后需重新发起验证。客户端停用、删除或不允许用户登录时，其密钥不能登录；客户端验证密钥变更会使原绑定失效。管理员用户名变更后需重新绑定。移除密钥立即阻止它再次登录，已建立的会话仍按现有会话规则处理。
