# Contributing Guide

欢迎向 `mashu-filepreview`（麻薯文件预览）提交 Issue 和 Pull Request！

## 本地开发环境

### 依赖要求

- **Go**：1.26.0+
- **Node.js**：24+ 与 **pnpm**：12.23.0（用于安装同源 PDF.js 资源与前端语法检查）
- **LibreOffice**（可选，用于 Office 文档转换测试）：系统已安装即可自动探测，或放置于 `.libreoffice/<os>-<arch>/`

### 初始化与运行

```sh
# 1. 安装前端依赖（PDF.js）
pnpm --dir frontend install --frozen-lockfile --no-optional --ignore-scripts

# 2. 启动本地服务（默认监听 127.0.0.1:7788，无需任何额外配置）
go run ./backend/cmd/file-preview
# 或使用交互式开发脚本：
./scripts/dev.sh
```

服务启动后访问：
- `http://127.0.0.1:7788/`：本地上传与链接预览测试台
- `http://127.0.0.1:7788/docs`：在线接口调试台

## 代码检查与测试

提交 PR 前请确保以下命令全部通过：

```sh
go vet ./...
go test -race ./...
pnpm --dir frontend run check
```

## 开发约定

- **纯 Go 优先**：后端解析器保持 `CGO_ENABLED=0` 可交叉编译；
- **安全边界**：新增任何文件格式解析器时，必须附带容器校验、大小/膨胀比上限与防御畸形样本的单元测试；前端渲染富文本或外部结构数据时禁止直接使用 `innerHTML`，统一走白名单 AST 与原生 DOM/SVG API；
- **Commit 风格**：推荐使用 Conventional Commits 前缀（`feat:`、`fix:`、`perf:`、`refactor:`、`docs:`、`test:`、`chore:`）。

## 提交 PR

1. Fork 仓库并基于主分支创建特性分支；
2. 保持单次 PR 聚焦一个清晰目标，并补充对应单元测试与文档更新；
3. 确保 CI 检查全部绿灯。
