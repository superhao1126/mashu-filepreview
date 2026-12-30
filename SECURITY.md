# Security Policy

## 支持的版本

仅对最新的主分支与最近一个正式发布版本（Latest Release）提供安全修复。

## 报告安全漏洞

`mashu-filepreview` 负责解析和转换多种外部文件格式（Office、PDF、OFD、压缩包、邮件、SVG、HTML、CAD 等），属于高安全敏感项目。如果你发现了安全漏洞（例如 SSRF、XXE、Zip Slip、XSS、任意文件读取、DoS 炸弹绕过或鉴权绕过等），**请勿直接提交公开 Issue**。

请通过以下私密渠道上报：

1. **首选**：使用本仓库的 [GitHub Security Advisories](https://github.com/superhao1126/mashu-filepreview/security/advisories/new) 提交私密漏洞报告；
2. 请在报告中尽量附带：
   - 影响版本或 commit SHA
   - 漏洞类型与潜在影响范围
   - 最小复现步骤与脱敏样本文件（如有）
   - 建议的修复思路（可选）

我们会在收到报告后的 **72 小时内**确认受理，并在修复发布后及时与报告人同步致谢信息。

## 生产部署安全建议

- 始终在 `config.json` 或环境变量中配置强随机的 `PREVIEW_APP_KEY` / `PREVIEW_APP_SECRET`，且仅由业务后端持有 `AppSecret`，绝不暴露给浏览器；
- 默认保持仅监听回环地址（`127.0.0.1:7788`），通过 Nginx/Caddy 等反向代理终结 HTTPS，并对 `X-App-Secret` 与预览链接查询参数 `grant` 做日志脱敏；
- 拉取远程文件时，仅在必要时配置 `source_hosts` 精确白名单；
- 嵌入 `<iframe>` 时显式设置 `frame_origins` 限制合法宿主页来源。
