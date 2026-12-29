# 开户文件上传助手

Windows 桌面后台工具：监听本地文件夹，把符合规则的文件上传到指定 Cordis 项目。
使用 Go + MyGo 原生 UI，无 WebView；启动后常驻系统托盘，不在前台显示主窗口。

## 功能

- **监听规则**：配置多个监听文件夹，按文件扩展名、文件名关键字（任一/全部）匹配；必须从已登记项目中选择目标项目，文件直接上传到项目根目录。
- **上传流水线**：文件大小与修改时间稳定后复制到暂存区并计算 SHA-256；固定「标准」完整性校验（PDF、ZIP、DOCX/XLSX/PPTX），按内容寻址文件名 `文件名-<SHA256前12位>.<扩展名>` 上传到目标目录；上传成功后保留源文件。
- **授权登录**：使用 Cordis 浏览器授权（PKCE + 本机回环），令牌保存在系统凭据管理器（Windows Credential Manager），不写入配置文件。账号区优先显示服务端用户目录的展示名（用户名），旧服务端未返回时回退显示 subject。
- **上传历史**：永久保留，不提供清空/自动清理入口；支持状态筛选、搜索、详情与重试。
- **自动处理任务**：同一项目 3 秒窗口内的成功上传合并后，自动创建一个立即到期的一次性任务，绑定同一项目，提示词固定为「处理文件夹 <项目> 中的开户文件，处理完成后通过咚咚通知用户工号 <工号>。」。任务模型优先使用项目登记的默认模型与思考强度，未配置时使用 `/llm/models` 返回的首个模型。验收前需在「服务器与账号」填写 6 位咚咚工号，且服务端启用发送咚咚通知所需工具。
- **通知与托盘**：上传成功按批量汇总（或每个文件/关闭）提示，失败与结果未知时提醒；任务创建结果与失败也会通知；点击通知打开上传历史；支持暂停/恢复监听、开机自启、单实例。
- **自动更新**：GitHub Releases 托管，默认走 `https://gh-proxy.org/` 镜像并失败回退 GitHub 官方源，可在设置切换。Ed25519 签名校验，整包替换失败自动回滚。

首版仅支持 Windows 10/11 x64（`windows/amd64`）。核心包不依赖 UI，后续可扩展其他平台。

## 目录与数据

- 默认服务地址：`http://pycordis.localserver.test/open-account`（可在「服务器与账号」修改；支持 http/https）。
- 配置文件：应用数据目录下的 `config.json`（规则、服务器地址、咚咚工号、通知与更新偏好）。
- 上传历史账本：`state/events.jsonl`（只追加、永不清理）。
- 日志：`logs/app-YYYYMMDD.jsonl`。
- 暂存：`staging/`（终态自动清理；结果未知时保留副本供重试）。
- 图标源文件：`art/icon.svg`、`art/tray.svg` 与 Windows 多尺寸 `art/app.ico`；运行时图标在 `resources/`。
- 源文件不会被移动或删除；上传目标为服务端已登记项目中的新路径。
- 应用通过服务端 `/fs/projects`、`/llm/models` 与 `POST /tasks` 创建处理任务；不会自动重试创建任务，网络中断时需到任务面板核对是否已创建。

## 开发与测试

需要 Go（版本见 `go.mod`，含 `go tool mygo`）。

```sh
scripts/test.sh          # go test ./...
go tool mygo dev         # 本地运行开发版
```

`internal/` 下的核心包均可在无桌面环境下测试：

- `config`：配置、规则校验与内容寻址路径
- `ledger`：追加式账本、活跃队列与永久历史
- `validate`：暂存快照与 PDF/ZIP/OOXML 完整性校验
- `upload`：`/fs/upload`、`/fs/upload/limits` HTTP 客户端
- `task`：`/fs/projects`、`/llm/models` 与一次性任务创建 HTTP 客户端
- `auth`：浏览器 PKCE 授权、令牌兑换与身份校验
- `watch`：目录扫描、过滤与稳定判定
- `pipeline`：暂存 → 校验 → 预检 → 上传 → 账本/重试
- `updatefeed`：镜像优先、GitHub 官方回退的 `mygo.UpdateSource`
- `app`：托盘、通知、设置界面、上传历史、任务批量合并与生命周期（`ui.NewTester` 行为测试）

## 构建与发布

```sh
# 本地构建 Windows x64 安装包与更新资产（不发布）
MYGO_UPDATER_PRIVATE_KEY="$(cat /path/to/mygo-update.key)" \
  go tool mygo build -platform windows/amd64

# 或使用脚本（自动测试，并从 ~/.config/mygo/update-keys/mygo-update.key 读取私钥）
scripts/build-windows.sh
```

发布由 GitHub Actions 完成（`.github/workflows/release.yml`）：

1. 递增 `mygo.json` 的 `version` 并更新 `CHANGELOG.md` 对应段落，提交。
2. 推送标签：`git tag v<版本> && git push origin v<版本>`。
3. CI 在 Windows runner 上运行测试并执行 `go tool mygo build -platform windows/amd64 -upload`，资产上传到该标签的草稿 Release（包含 `update-windows-amd64.json`、安装包、归档、差量与校验和）。
4. 检查草稿后手动发布：`gh release edit v<版本> --repo cncws/open-account-uploader --draft=false --latest`。

保留历史 Release 资产：差量更新依赖之前几个版本。更新清单最后上传，不要删除或覆盖已发布资产。

### 更新签名私钥

- `mygo.json` 的 `updates.publicKey` 是内置到客户端的公钥。
- 对应私钥**不在本公开仓库中**：保存在仓库 Actions secret `MYGO_UPDATER_PRIVATE_KEY` 以及维护者密码管理器。丢失私钥会让已安装客户端无法继续升级；泄露私钥等同于可向已安装客户端推送任意代码。
- 本地发布时通过环境变量 `MYGO_UPDATER_PRIVATE_KEY` 或 `~/.config/mygo/update-keys/mygo-update.key` 传入。
- 本仓库为公开仓库，内置更新签名只校验更新包完整性/来源，不替代 Windows Authenticode 代码签名；首次运行安装包可能出现 SmartScreen 提示（更多信息 → 仍要运行）。

### 通知与更新源说明

- 默认更新地址：`https://gh-proxy.org/https://github.com/cncws/open-account-uploader/releases/latest/download/update-windows-amd64.json`，失败时回退 `https://github.com/cncws/open-account-uploader/releases/latest/download/update-windows-amd64.json`。
- 镜像可用性不受本仓库保证；可在「关于与更新」中切换为仅 GitHub 官方源。
