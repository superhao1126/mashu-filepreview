麻薯文件预览服务（离线部署包）

一、快速启动
1. 解压整个目录（Windows 建议使用纯英文短路径，如 D:\file-preview）。
2. （生产推荐）编辑 config.json，设置固定的 app_key 与 app_secret（也可通过环境变量 PREVIEW_APP_KEY / PREVIEW_APP_SECRET 配置）；
   留空时服务启动会自动生成一组临时凭证并输出到终端日志，方便本地开箱体验。
3. 启动服务：
   - Windows：双击 start.cmd（生产服务器建议配合 WinSW / NSSM 注册为 Windows 服务）。
   - macOS：若浏览器下载解压后被系统隔离拦截，先在终端执行：
       xattr -dr com.apple.quarantine .
     然后双击 start.command 或运行 ./start.command。
   - Linux：在终端运行 ./start.sh（未保留执行权限时可运行 sh start.sh）；
     生产环境建议配置 systemd 服务或直接使用 Docker 镜像。
4. 浏览器访问 http://127.0.0.1:7788/（仅本机回环直连开放上传测试页），
   或访问 http://127.0.0.1:7788/docs 打开在线调试台；
   解压根目录同时附带独立离线文件 api-docs.html，无需启动服务也可直接发给业务后端开发查阅与联调。

二、接口鉴权与配置说明
- 第三方业务后端调用 /api/v1/* 与 /metrics 接口时，在请求头携带 X-App-Key 与 X-App-Secret
  （或 Authorization: Basic base64(appKey:appSecret)），AppSecret 请仅保存在业务后端，不要暴露到浏览器。
- 如需为多个业务系统分配独立隔离的租户凭证，可在 config.json 中额外配置 apps 数组：
  "apps": [{"app_key": "app_a", "app_secret": "secret_a"}]。
- config.json 可配置 host、port、data_dir、app_key、app_secret、apps、source_hosts、frame_origins、
  url_aes_key、log_level（debug/info/warn/error）、log_format（text/json）、log_dir、
  cache_ttl_days（默认 30 天，0 关闭）、cache_max_mb（默认 10240 MiB，0 关闭）、
  cache_cleanup_minutes（默认 30 分钟）。
- data 目录保存 SQLite 数据库与预览产物；服务会自动按 TTL 与磁盘配额（LRU）清理旧缓存；
  日志默认滚动写入 data/logs/preview.log，设置 log_dir 为 "off" 可仅输出到终端。
- 文件链接默认仅允许公网来源；预览内网文件时，在 source_hosts 数组中填写准确的域名或 IP。

三、随包运行时与字体
- 离线全量包已内置当前平台的 libreoffice/ 运行时，启动时自动优先使用随包版本，
  无需现场联网下载（请勿删除解压目录下的 libreoffice/ 文件夹）。
- Linux 环境下，若同目录存在 fonts/ 文件夹（开源中文字体），服务会自动注入给 LibreOffice，
  无需 root 权限写入系统字体目录；如极简 Linux 缺少基础图形/字体共享库导致启动报错，
  请按日志提示补齐系统库或改用 Docker 镜像部署。
- Windows Server 如提示缺少 vcruntime140.dll，请安装对应架构的 VC++ Redistributable (2015-2022)。

四、开源协议
本项目基于 MIT License 开源（详见 LICENSE），随包第三方组件声明详见 THIRD_PARTY_NOTICES.txt。
