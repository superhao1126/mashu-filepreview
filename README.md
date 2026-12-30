# mashu-filepreview（麻薯文件预览）

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8.svg)](go.mod)
[![Online Demo](https://img.shields.io/badge/Demo-preview.rungos.cn-16a34a.svg)](https://preview.rungos.cn/)

轻量、安全、可离线部署的多格式文档在线预览服务。基于 Go（`CGO_ENABLED=0` 单二进制 + 内嵌 SQLite）与原生前端构建，业务后端只需传入文件流或 HTTP/HTTPS/FTP 链接即可换取短时签名预览链接，支持新窗口打开或 `<iframe>` 跨站嵌入。

- **在线体验站**：[https://preview.rungos.cn/](https://preview.rungos.cn/)
- **作者主页**：[https://www.rungos.cn/](https://www.rungos.cn/)
- **开源协议**：[MIT License](LICENSE)

---

## 核心特性

- **60+ 格式一站式预览**：覆盖 Office / WPS / ODF、电子表格、PDF / OFD、常见与专业图片、文本与源码、压缩包、邮件、思维导图、流程图、CAD 图纸（DXF / DWG）、电子书与音视频
- **纯 Go 安全解析**：OFD、ZIP/7z/RAR/TAR、EML/MSG、XMind、Draw.io/BPMN、DXF、EPUB、TIFF/ICO/TGA/SVG 等均由纯 Go 解析并内置防 Zip Slip、防炸弹、防 XXE、HTML 白名单 AST 净化，前端零 `innerHTML`
- **企业级防泄密**：HMAC 签名短时凭证（`pv1.` / `pv2.`），支持多行自定义样式动态水印（含 `{{time}}` 与 `MutationObserver` 防篡改）、下载/打印/复制细粒度权限控制、PDF/Office 逐页图片流模式（防原文件泄露）、加密文件交互式输密解锁（不落盘、防爆破）
- **高性能与稳定运维**：CPU 自适应并发调度 + LibreOffice 预热槽位池与快慢通道隔离、大 PDF 自动线性化（Fast Web View）分片加载、SHA-256 并发去重、崩溃自动恢复、基于最近访问时间的 TTL + LRU 磁盘配额回收与 Prometheus 指标
- **开箱即用**：零外部数据库依赖，支持 Docker 一键运行、源码直接运行与全平台离线便携包，内置交互式在线接口调试台（`/docs`）

---

## 支持的文件格式

| 类别 | 支持扩展名 | 预览方式 |
| --- | --- | --- |
| **Office / WPS / ODF 文档与演示** | `.doc` `.dot` `.docx` `.docm` `.dotx` `.ppt` `.pot` `.pptx` `.pptm` `.potx` `.wps` `.wpt` `.dps` `.dpt` `.odt` `.odp` `.ott` `.otp` `.fodt` `.fodp` `.rtf` `.wmf` `.emf` | LibreOffice 禁用宏转 PDF（PDF.js 阅读），可选 `officePreviewType=image` 逐页图片流 |
| **电子表格** | `.xlsx` `.xlsm` `.xltx` `.xls` `.xlt` `.et` `.ett` `.ods` `.ots` `.fods` `.csv` `.tsv` | 只读单元格网格（合并单元格、冻结窗格、表内搜索、复制），支持一键切换原样 PDF / 图片流视图 |
| **版式文档** | `.pdf` `.ofd` | PDF 由同源 PDF.js 渲染（支持目录、缩略图、全文搜索、旋转、自动线性化分片加载与图片流）；OFD 纯 Go 解析为矢量 SVG 分页渲染（含签章印章） |
| **图片** | `.jpg` `.jpeg` `.png` `.gif` `.webp` `.bmp` `.tif` `.tiff` `.ico` `.tga` `.svg` | 滚轮缩放、拖拽平移、旋转镜像；多页 TIFF 逐页翻页；SVG 服务端安全净化后以 `<img>` Blob URL 渲染 |
| **文本、配置与源码** | `.txt` `.log` `.md` `.json` `.xml` `.yaml` `.yml` `.ini` `.conf` `.properties` `.toml` `.sql` `.go` `.java` `.js` `.ts` `.tsx` `.jsx` `.vue` `.py` `.php` `.sh` `.c` `.cpp` `.cs` `.rs` `.rb` `.kt` `.swift` 等 | 自动识别 UTF-8 / UTF-16 / GB18030(GBK)，支持语法高亮、Markdown 渲染、JSON 格式化、页内搜索与复制 |
| **压缩包** | `.zip` `.jar` `.tar` `.gz` `.tgz` `.7z` `.rar` | 纯 Go 解析目录树（支持 GBK/UTF-8 中文名与加密压缩包解密），支持包内受支持子文件同权限钻取预览 |
| **邮件** | `.eml` `.msg` | 纯 Go 解析 RFC 5322 与 Outlook OLE2 MSG，HTML 白名单 AST 安全渲染、CID 内联图、拦截远程追踪图、附件在线预览 |
| **思维导图与流程图** | `.xmind` `.drawio` `.bpmn` | 纯 Go 解析 XMind ZEN/8、Draw.io 与 BPMN 2.0，交互式矢量 SVG 缩放拖拽、节点折叠与大纲切换 |
| **CAD 图纸** | `.dxf` `.dwg` | `.dxf` 纯 Go 矢量解析 + 60fps Canvas 渲染（图层管理、黑白底反色、文字搜索）；`.dwg` 自动探测 `dwg2dxf`（LibreDWG）或 `ODAFileConverter` 转换复用同一引擎 |
| **电子书** | `.epub` | 纯 Go 解析 EPUB 2 / EPUB 3（封面、目录、白名单安全章节渲染、跨章跳转、字号调整，拦截 DRM） |
| **音视频** | `.mp3` `.wav` `.m4a` `.mp4` `.webm` | 校验容器与帧头后原生流式播放，完整支持 HTTP Range（`206` / `HEAD`）、倍速、循环与画中画 |

---

## 快速开始

### 方式一：Docker 运行（生产推荐）

预构建镜像已内置 Go 二进制、PDF.js、headless LibreOffice、Poppler（`pdftoppm`）、LibreDWG（`dwg2dxf`）、QPDF 与中文字体，开箱即用：

```sh
docker run -d --name file-preview \
  -p 127.0.0.1:7788:7788 \
  -e PREVIEW_LISTEN=0.0.0.0:7788 \
  -e PREVIEW_APP_KEY=fp_my_app \
  -e PREVIEW_APP_SECRET=change_me_to_a_long_random_secret \
  -v preview-data:/app/data \
  ghcr.io/superhao1126/mashu-filepreview:latest
```

也可以直接从源码使用根目录 [Dockerfile](Dockerfile) 或 [deploy/docker-compose.yml](deploy/docker-compose.yml) 构建：

```sh
docker build -t mashu-filepreview .
```

### 方式二：源码本地启动

环境要求：**Go 1.26.0+**、**Node.js 24**、**pnpm 12.23.0**（Office 转换需本机安装 LibreOffice 或放置在 `.libreoffice/<os>-<arch>/`）。

```sh
# 1. 安装同源 PDF.js 前端依赖
pnpm --dir frontend install --frozen-lockfile --no-optional --ignore-scripts

# 2. 启动服务（零配置直接运行；未设置 AppKey/AppSecret 时会自动生成临时凭证并打印到终端）
go run ./backend/cmd/file-preview
# 或使用交互式启动菜单：
./scripts/dev.sh
```

启动后即可打开：
- **本地上传与链接测试台**：`http://127.0.0.1:7788/`（仅本机回环直连开放）
- **在线接口调试台**：`http://127.0.0.1:7788/docs`（支持直接发请求并生成 Java / Spring / Go / Python / Node.js / PHP / C# / cURL 代码）
- **精简接入说明**：`http://127.0.0.1:7788/integrated`
- **健康检查**：`http://127.0.0.1:7788/healthz`（正常返回 `204`）

### 方式三：下载预编译便携包

从 [GitHub Releases](https://github.com/superhao1126/mashu-filepreview/releases) 下载对应平台压缩包或 Linux 离线 Docker 镜像：

| 平台 | 启动方式 | 说明 |
| --- | --- | --- |
| Windows (`amd64`/`arm64`) | 双击 `start.cmd`（服务器建议用 WinSW / NSSM 注册服务） | `windows-amd64.zip` 内置便携版 LibreOffice、Poppler 与 `dwg2dxf`，解压即用 |
| macOS (`arm64`/`amd64`) | 双击 `start.command` 或 `./start.command` | 浏览器下载解压后需先执行 `xattr -dr com.apple.quarantine <目录>`；自动探测系统 LibreOffice 并原生支持 PDFKit |
| Linux 裸机 (`amd64`/`arm64`) | `./start.sh`（生产推荐 `deploy/systemd/file-preview.service`） | 内置低 glibc 基线便携 Poppler 与 `dwg2dxf`；离线全量包可随附 LibreOffice 与中文字体 |
| Linux Docker（推荐） | `gunzip -c ...-docker.tar.gz \| docker load` | 跨发行版零依赖冲突，完整内置全部运行时组件 |

---

## 业务系统对接

业务后端通过请求头 `X-App-Key` 与 `X-App-Secret`（也兼容标准 `Authorization: Basic base64(appKey:appSecret)`）调用接口换取带短时凭证（默认 15 分钟）的 `preview_url`，交给前端新窗口打开或嵌入 `<iframe>`，**`AppSecret` 永不暴露给浏览器**。

### 1. 传入文件链接换短时预览链接（推荐）

```sh
curl -fsS \
  -H "X-App-Key: $APP_KEY" \
  -H "X-App-Secret: $APP_SECRET" \
  -H 'Content-Type: application/json' \
  -d '{
    "url": "https://files.example.com/download?id=123",
    "filename": "合同.docx",
    "page": 2,
    "watermark": "张三 内部资料\n{{time}}",
    "allowDownload": false,
    "allowPrint": false
  }' \
  http://127.0.0.1:7788/api/v1/previews/url
```

新建或强制刷新返回 `202`，命中缓存复用返回 `200`。预览页会自动等待后台转换完成，前端无需轮询。

### 2. 上传文件流并签发嵌入链接

```sh
BASE=http://127.0.0.1:7788

# 上传文件
curl -fsS -H "X-App-Key: $APP_KEY" -H "X-App-Secret: $APP_SECRET" \
  -F 'file=@./示例.docx' "$BASE/api/v1/previews"

# 签发带水印与权限位的短时嵌入链接
curl -fsS -X POST -H "X-App-Key: $APP_KEY" -H "X-App-Secret: $APP_SECRET" \
  -H 'Content-Type: application/json' \
  -d '{"watermark":"张三 内部资料","allowDownload":false,"allowPrint":false,"allowCopy":true}' \
  "$BASE/api/v1/previews/<任务ID>/embed"
```

### 3. `<iframe>` 嵌入与 `postMessage` 双向通信

```html
<iframe title="文件预览"
  src="http://127.0.0.1:7788/preview/<任务ID>?grant=<短时凭证>"
  referrerpolicy="no-referrer"
  width="100%" height="720"></iframe>
```

- 跨 origin 嵌入时，在 `frame_origins` / `PREVIEW_FRAME_ORIGINS` 中配置宿主页完整 origin（通过 CSP `frame-ancestors` 严格限制）
- 预览页主动向 `window.parent` 发送 `{ source: "file-preview", version: 1, id, event, payload }` 事件（`ready`、`pageChange`、`modeChange`、`error`、`state`）
- 宿主页可向 iframe 发送 `{ target: "file-preview", action, payload }` 指令（`setTheme`、`jumpToPage`、`search`、`print`、`download`、`getState`，其中打印与下载严格受服务端签名权限约束）

### 主要接口一览

完整 OpenAPI 规范见 [docs/openapi.yaml](docs/openapi.yaml)，也可离线打开 [docs/api-docs.html](docs/api-docs.html) 查阅。

| 接口 | 鉴权方式 | 说明 |
| --- | --- | --- |
| `POST /api/v1/previews/url` | `X-App-Key` + `X-App-Secret`（或 Basic） | 拉取 HTTP/HTTPS/FTP 源文件并返回短时 `preview_url` |
| `POST /api/v1/previews` | `X-App-Key` + `X-App-Secret`（或 Basic） | Multipart 上传文件创建预览任务 |
| `POST /api/v1/previews/{id}/embed` | `X-App-Key` + `X-App-Secret`（或 Basic） | 签发可嵌入短时链接（含多行/样式水印与防泄密权限位） |
| `GET /api/v1/previews/{id}` | 应用凭证或短时 `Bearer grant` | 查询任务状态、失败码（含 `unlockable: true`）与产物信息 |
| `DELETE /api/v1/previews/{id}` | 应用凭证 | 原子删除当前租户的单个任务及磁盘缓存，原短时链接立即失效 |
| `POST /api/v1/previews/{id}/unlock` | 应用凭证或短时 `Bearer grant` | 交互式解锁加密 PDF / OOXML / 压缩包（内存单次解密不落盘） |
| `POST /api/v1/previews/{id}/mode` | 应用凭证或短时 `Bearer grant` | 电子表格在网格视图与原样 PDF 视图间切换 |
| `POST /api/v1/previews/{id}/entries/preview` | 应用凭证或父任务 `Bearer grant` | 安全提取压缩包子文件或邮件附件并创建子预览 |
| `POST /api/v1/cache/purge` | 应用凭证 | 批量清理当前租户已就绪/失败缓存 |
| `GET /api/v1/stats` / `GET /metrics` | 应用凭证 | JSON 运行统计与 Prometheus 0.0.4 文本指标 |
| `GET /preview/{id}` | `?grant=...` 或应用凭证 | 受保护的预览页 |
| `GET /docs` / `GET /integrated` / `GET /healthz` | 无 | 在线调试台、接入说明与健康检查 |

---

## 配置说明

配置优先级：**系统/命令行环境变量 > 同目录 `.env` > `config.json`（可通过 `-config <路径>` 指定） > 默认值**。可参考 [.env.example](.env.example) 与 [scripts/release/config.json](scripts/release/config.json)。

| `config.json` 字段 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `host` / `port` | `PREVIEW_LISTEN` | `127.0.0.1:7788` | 监听地址与端口 |
| `data_dir` | `PREVIEW_DATA_DIR` | `./data` | SQLite 数据库、缓存产物与默认日志目录 |
| `app_key` / `app_secret` | `PREVIEW_APP_KEY` / `PREVIEW_APP_SECRET` | 未配置时自动生成临时凭证 | 主应用 API 凭证（生产环境务必固定） |
| `apps` | — | `[]` | 可选多租户凭证数组：`[{"app_key":"...","app_secret":"..."}]`，各租户缓存与任务完全隔离 |
| `source_hosts` | `PREVIEW_SOURCE_HOSTS` | `[]` | 为空时仅允许公网下载源；配置后仅允许列表内的精确域名或 IP（可含内网地址，含重定向目标校验） |
| `frame_origins` | `PREVIEW_FRAME_ORIGINS` | `[]` | 允许跨站 `<iframe>` 嵌入的业务页面完整 origin 列表 |
| `url_aes_key` | `PREVIEW_URL_AES_KEY` | 未启用 | AES 加密文件链接共享密钥（16 / 24 / 32 UTF-8 字节，兼容 CryptoJS AES-ECB） |
| `workers` | `PREVIEW_WORKERS` | 自动（`2~4`） | 总并发处理 worker 数（`1~16`） |
| `office_concurrency` | `PREVIEW_OFFICE_CONCURRENCY` | 自动（`2~4`） | LibreOffice 并行槽位上限（`1~16`），避免大 Office 任务阻塞轻量预览 |
| `office_keep_alive_seconds` | `PREVIEW_OFFICE_KEEP_ALIVE_SECONDS` | `0` | LibreOffice 槽位空闲保活秒数（`0~3600`），`0` 为 0 闲置内存预热复用 |
| — | `PREVIEW_MAX_UPLOAD_MIB` | `50` | 单文件上传上限（`1~100` MiB） |
| — | `PREVIEW_EMBED_SECONDS` | `900` | 短时预览凭证默认有效期（秒） |
| — | `PREVIEW_CONVERSION_SECONDS` | `90` | 单次转换超时时间（秒） |
| `cache_ttl_days` | `PREVIEW_CACHE_TTL_DAYS` | `30` | 缓存过期天数（按最近访问时间淘汰，`0` 关闭） |
| `cache_max_mb` | `PREVIEW_CACHE_MAX_MB` | `10240` | 已就绪缓存最大磁盘配额（MiB，超限按 LRU 淘汰，`0` 关闭） |
| `cache_cleanup_minutes` | `PREVIEW_CACHE_CLEANUP_MINUTES` | `30` | 后台缓存清理周期（分钟，`1~1440`） |
| `log_level` / `log_format` | `PREVIEW_LOG_LEVEL` / `PREVIEW_LOG_FORMAT` | `info` / `text` | 日志级别（`debug`/`info`/`warn`/`error`）与格式（`text`/`json`） |
| `log_dir` | `PREVIEW_LOG_DIR` | `<data_dir>/logs` | 滚动日志目录，设为 `off` 或 `none` 仅输出到终端 |
| `demo_mode` | `PREVIEW_DEMO_MODE` | `false` | 开启公网在线体验台模式（不暴露凭证，支持官方样本一键体验与单 IP 限流上传） |
| `demo_samples_dir` | `PREVIEW_DEMO_SAMPLES_DIR` | `./demo-samples` | 演示模式样本目录，可用 `python3 scripts/generate_demo_samples.py --out demo-samples` 生成 |

---

## 项目结构与部署模板

```text
backend/
  cmd/file-preview/              服务入口、日志与健康检查
  internal/
    config/                      环境变量、.env 与 config.json 加载
    httpapi/                     HTTP 接口、HMAC 短时凭证、防泄密策略与演示台
    preview/                     任务调度、缓存回收与各格式纯 Go 解析器
      office/ imaging/ text/ archive/ email/ ofd/ diagram/ cad/ epub/ media/ safehtml/
    source/                      HTTP(S)、FTP 下载与 SSRF 源站限制
    converter/                   LibreOffice 槽位池、PDF 图片流与 CAD 外部转换探测
    storage/sqlite/              内嵌 SQLite 持久化与事务迁移
frontend/                        预览页 HTML/CSS/JS 与 PDF.js 依赖锁文件
docs/                            OpenAPI 规范与独立离线调试台 api-docs.html
deploy/                          Docker、Nginx、systemd、WinSW、macOS launchd 部署模板
scripts/                         本地交互式开发脚本、便携运行时准备与发版打包脚本
```

`deploy/` 目录提供开箱即用的生产部署模板：
- [deploy/docker-compose.yml](deploy/docker-compose.yml) / [deploy/build-offline-image.sh](deploy/build-offline-image.sh)：Docker 部署与离线镜像导出
- [deploy/nginx/file-preview.conf](deploy/nginx/file-preview.conf)：Nginx 反向代理模板（含 100 MiB 上传、HTTP Range 透传与敏感参数日志脱敏）
- [deploy/systemd/file-preview.service](deploy/systemd/file-preview.service)：Linux `systemd` 服务单元
- [deploy/windows/file-preview-winsw.xml](deploy/windows/file-preview-winsw.xml)：Windows Service（WinSW）配置
- [deploy/macos/io.mashu.file-preview.plist](deploy/macos/io.mashu.file-preview.plist)：macOS `launchd` 后台常驻配置

### 自行构建离线发布包

```sh
# 准备便携 Poppler (pdftoppm) 与 LibreDWG (dwg2dxf)（可选）
python3 scripts/fetch_poppler.py --target linux-amd64 --out .poppler
python3 scripts/fetch_cad.py --target linux-amd64 --out .cad

# 构建轻量包（不含 LibreOffice）或指定平台全量包
python3 scripts/package_release.py --target linux-amd64 --without-libreoffice
python3 scripts/package_release.py --target darwin-arm64

# 导出离线 Linux Docker 镜像包
./deploy/build-offline-image.sh linux-amd64
```

---

## 贡献与安全

- 参与开发与提交 PR 请查阅 [CONTRIBUTING.md](CONTRIBUTING.md)
- 发现安全漏洞请遵循 [SECURITY.md](SECURITY.md) 通过私密渠道上报

## 开源协议与致谢

- 本项目基于 [MIT License](LICENSE) 开源
- 随发布包或 Docker 镜像可选内置的第三方独立命令行组件（LibreOffice、Poppler、GNU LibreDWG、PDF.js、QPDF 与开源中文字体）各自遵循其原始开源协议，详见 [scripts/release/THIRD_PARTY_NOTICES.txt](scripts/release/THIRD_PARTY_NOTICES.txt)
- 本项目在架构与接入体验上参考了 [kkFileView](https://github.com/kekingcn/kkFileView)
