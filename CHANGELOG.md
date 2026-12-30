# Changelog

本项目遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/) 语义化版本规范。

## [v1.0.0] - 2026-12-30

### 开源首版发布

- **MIT License 全面开源**：移除商业授权校验，改为通过 `config.json` 或环境变量 `PREVIEW_APP_KEY` / `PREVIEW_APP_SECRET` 配置凭证（支持 `apps` 多租户隔离，未配置时启动自动生成临时凭证，零配置开箱即用）
- **60+ 文件格式统一在线预览**：
  - **Office / WPS / ODF**：`.doc/.dot/.docx/.docm/.dotx/.ppt/.pot/.pptx/.pptm/.potx/.wps/.wpt/.dps/.dpt/.odt/.odp/.ott/.otp/.fodt/.fodp/.rtf/.wmf/.emf`（LibreOffice 禁用宏转 PDF，支持逐页图片流模式）
  - **电子表格**：`.xlsx/.xlsm/.xltx/.xls/.xlt/.et/.ett/.ods/.ots/.fods/.csv/.tsv`（只读网格支持合并单元格、冻结窗格与表内搜索，支持一键切换原样 PDF / 图片流视图）
  - **版式文档**：`.pdf`（同源 PDF.js、自动线性化 Fast Web View 分片加载与条件缓存、阅读批注与逐页图片流）、`.ofd`（纯 Go 解析 GB/T 33190 矢量 SVG 渲染与签章印章）
  - **图片**：`.jpg/.jpeg/.png/.gif/.webp/.bmp/.tif/.tiff/.ico/.tga/.svg`（缩放平移旋转镜像、多页 TIFF 翻页、SVG 服务端安全净化）
  - **文本、配置与源码**：UTF-8 / UTF-16 / GB18030 自动转码，支持代码高亮、Markdown 渲染、JSON 格式化与页内搜索
  - **压缩包与邮件**：纯 Go 解析 `.zip/.jar/.tar/.gz/.tgz/.7z/.rar` 与 `.eml/.msg`，支持加密压缩包解密、HTML 白名单 AST 安全渲染、CID 内联图与子文件/附件同权限在线钻取预览
  - **思维导图、流程图、CAD 与电子书**：纯 Go 解析 `.xmind`、`.drawio`、`.bpmn`、`.dxf`（`.dwg` 自动探测 `dwg2dxf` / `ODAFileConverter`）、`.epub`
  - **音视频**：`.mp3/.wav/.m4a/.mp4/.webm` 原生流式播放与 HTTP Range（`206` / `HEAD`）
- **企业级防泄密与集成能力**：
  - HMAC 签名短时凭证（`pv1.` / `pv2.`），支持多行自定义样式水印（含 `{{time}}` 与防篡改保护）、下载/打印/复制权限控制与逐页图片流防下载
  - 支持加密 PDF、ECMA-376 OOXML 与加密压缩包交互式输密解锁（内存单次解密不落盘，内置防爆破限流）
  - 支持 `<iframe>` 跨站嵌入（CSP `frame-ancestors`）与 `postMessage` 双向通信协议
  - 内置交互式在线接口调试台（`/docs`）、独立离线调试文档（`docs/api-docs.html`）、OpenAPI 3.0 规范（`docs/openapi.yaml`）与公网演示台模式（`demo_mode`）
- **运维、性能与分发**：
  - 内嵌 SQLite（`CGO_ENABLED=0` 单二进制）、SHA-256 并发去重、崩溃自动恢复、TTL + LRU 磁盘配额回收、LibreOffice 预热槽位池与快慢通道调度
  - 提供 `/api/v1/stats`、`/metrics`（Prometheus）、`/healthz` 与单任务删除 / 批量缓存清理接口
  - 提供多阶段源码构建 `Dockerfile`、离线 Docker 镜像打包脚本、全平台便携 ZIP 打包脚本、GitHub Actions CI/Release 工作流与 Nginx / systemd / WinSW / macOS launchd 部署模板
