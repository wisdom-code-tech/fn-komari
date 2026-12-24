# fn-komari（飞牛 fnOS 原生 FPK 应用包）

基于 [komari-monitor/komari](https://github.com/komari-monitor/komari) 打造的飞牛 fnOS 原生 `.fpk` 应用包，非 Docker 套壳，资源占用低、启动快。

## 核心特性

- **飞牛统一网关 + 内置 Go 反向代理**（零外部依赖，纯 Go 标准库）
  - 网关监听 `${TRIM_APPDEST}/app.sock`，入口前缀 `/app/fn-komari/`
  - 桌面图标以 **iframe** 方式直接内嵌打开 Komari 原生 Web 管理端，兼容局域网 HTTP、HTTPS 域名与 FN Connect
  - 自动处理 WebSocket（实时监控与 WebSSH 终端）、子路径静态资源、API 请求、重定向、`Set-Cookie` 作用域及 `X-Frame-Options` / CSP `frame-ancestors`
  - 裸前缀 `/app/fn-komari` 自动 `302` 跳转到 `/app/fn-komari/`
  - 后端启动中显示自动刷新的等待页，而非报错
  - 仅管理员可见（`allUsers: false`），代理层同时校验 `X-Trim-Isadmin` 响应头
- **可自定义监听地址与端口**
  - 默认 `0.0.0.0:25774`（允许外部 `komari-agent` 直接连接上报；也可设为 `127.0.0.1` 仅限本机网关访问）
  - 安装向导与安装后的「应用设置」均可修改，保存后自动重启生效
- **初始化向导配置账号**
  - 首次安装时通过向导配置管理员用户名（默认 `admin`）与密码（至少 6 位）
  - 数据库创建完成后自动销毁临时初始化密码文件，不在磁盘留存明文密码
  - 「应用设置」支持可选重置管理员密码（留空不修改）
- **安全升级与数据保护**
  - 数据目录固定保存在 `${TRIM_PKGVAR}/data/`，配置保存在 `${TRIM_PKGVAR}/config/komari.env`
  - 升级前自动备份数据库与配置到 `${TRIM_PKGVAR}/backups/`（保留最近 5 份）
  - 升级绝不覆盖已有数据库与配置
- **卸载可选保留或清空数据**
  - 卸载向导默认 **保留数据**（重装时可自动恢复节点、监控历史及账号）
  - 可主动选择 **删除全部数据**，彻底清理 `${TRIM_PKGVAR}` 与 `${TRIM_PKGETC}`
- **GitHub Actions 自动追踪上游更新**
  - 每 6 小时自动检测 `komari-monitor/komari` 最新 Release
  - 发现新版本后自动编译 Go 代理、打包 `x86`（amd64）与 `arm`（arm64）双架构 FPK、生成 `SHA256SUMS.txt`，并发布到本仓库 `latest` Release

## 目录结构

```text
fn-komari/
├── .github/workflows/fpk.yml   # 自动检测上游更新并发布 latest Release
├── proxy/                      # Go 统一网关反向代理（纯标准库）
│   ├── go.mod
│   └── main.go
├── fpk/                        # 飞牛 FPK 骨架
│   ├── manifest                # 统一网关配置（无 service_port，os_min_version=1.1.3100）
│   ├── ICON.PNG / ICON_256.PNG # 包图标（256×256）
│   ├── app/ui/                 # 桌面入口 config 与 64/128/192/256/512 多尺寸图标
│   ├── cmd/                    # 9 个完整生命周期脚本（bash）
│   ├── config/                 # privilege（run-as: package / fn_komari）与 resource
│   └── wizard/                 # install / config / uninstall 向导
└── scripts/
    ├── build-fpk.sh            # 本地/CI 通用打包脚本（含移动端顶层 ui/ repack）
    └── generate-icons.py       # 生成圆角矩形图标（支持传入源 PNG）
```

## 安装说明

1. 前往本仓库 [Releases (latest)](../../releases/latest) 下载对应架构的 `.fpk`：
   - Intel / AMD NAS：`fn-komari_<version>_x86.fpk`
   - ARM64 NAS：`fn-komari_<version>_arm.fpk`
2. 打开飞牛 fnOS **应用中心** → 右上角 **手动安装** → 上传 `.fpk`。
3. 按向导配置监听地址、端口与管理员账号密码（仅首次安装生效）。
4. 安装完成后在桌面点击 **Komari** 图标即可通过统一网关 iframe 打开管理端。

### 被控端（komari-agent）上报地址

- 若监听地址保持 `0.0.0.0`（默认），外部节点可直接连接 `http://<NAS-IP>:<端口>`。
- 若设置为 `127.0.0.1`，则仅可通过飞牛统一网关 `/app/fn-komari/` 或你自己的反向代理访问。

## 本地开发与打包

### 1. 检查并编译 Go 代理

```bash
cd proxy && go vet ./... && go build ./...
```

### 2. 下载 fnpack 与 Komari 二进制

从飞牛官方下载对应平台的 `fnpack`（例如 v1.2.3），并从 [komari-monitor/komari Releases](https://github.com/komari-monitor/komari/releases/latest) 下载 `komari-linux-amd64` 或 `komari-linux-arm64`。

### 3. 打包 FPK

```bash
# x86
FNPACK_BIN=/path/to/fnpack ./scripts/build-fpk.sh x86 1.7.0 /path/to/komari-linux-amd64 dist

# arm64
FNPACK_BIN=/path/to/fnpack ./scripts/build-fpk.sh arm 1.7.0 /path/to/komari-linux-arm64 dist
```

打包脚本会自动交叉编译 `komari-proxy`、写入 `manifest` 的 `version` 与 `platform`、执行 `fnpack build`，并将 `app/ui/` 复制到 `.fpk` 顶层 `ui/`（确保飞牛移动端 App 图标正常显示）。

### 4. 自定义开发者信息

打包/上架前请按需编辑 `fpk/manifest` 中留空的字段：

```ini
maintainer=
maintainer_url=
distributor=
distributor_url=
```

### 5. 替换应用图标

如需使用上游 `favicon.png` 或自定义 Logo 重新生成全套图标（需安装 Pillow）：

```bash
python3 scripts/generate-icons.py /path/to/logo.png
```

## 常用排障

- **应用日志路径**：`/var/apps/fn-komari/var/logs/`
  - Komari 主程序日志：`komari.log`
  - Go 网关代理日志：`komari-proxy.log`
- **数据与配置路径**：
  - 数据库目录：`/var/apps/fn-komari/var/data/`（`komari.db`、`metrics.db`）
  - 监听配置：`/var/apps/fn-komari/var/config/komari.env`
  - 升级前自动备份：`/var/apps/fn-komari/var/backups/`
- **首次安装后查看/手动重置密码**：可在应用中心 → Komari → **应用设置** 中填写「重置管理员密码（可选）」并保存。

## License

MIT License（上游项目 Komari 请以其仓库许可证为准）。
