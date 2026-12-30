# 旧版 Office 测试样本

`sample.doc`、`sample.xls`、`sample.ppt` 是由同目录的 OpenDocument Flat XML
源文件转换得到的真实 Office 97–2003 二进制文件，只包含测试用中英文内容。
XLS 有两张工作表，PPT 有两张幻灯片。

生成工具：LibreOfficeDev 26.8.0.0.alpha0（macOS ARM64）。可以用已安装的
LibreOffice 重新生成，每次运行使用独立的临时用户目录：

```sh
soffice -env:UserInstallation=file:///tmp/legacy-doc-profile --headless --convert-to 'doc:MS Word 97' --outdir . sample.fodt
soffice -env:UserInstallation=file:///tmp/legacy-xls-profile --headless --convert-to 'xls:MS Excel 97' --outdir . sample.fods
soffice -env:UserInstallation=file:///tmp/legacy-ppt-profile --headless --convert-to 'ppt:MS PowerPoint 97' --outdir . sample.fodp
```

测试默认使用这些样本验证内容校验、上传、链接接入和缓存。真实转换验收可执行：

```sh
PREVIEW_TEST_SOFFICE=/path/to/soffice go test ./backend/internal/httpapi -run TestLegacyOfficeLibreOffice -v
```

真实转换测试默认跳过，不要求测试环境安装 LibreOffice。
