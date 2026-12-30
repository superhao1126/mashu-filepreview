export const previewErrors = {
  invalid_input: "文件内容与格式不符，或文档已损坏",
  invalid_artifact: "预览产物无效，或文件属于暂不支持的变体",
  conversion_failed: "文档转换失败",
  converter_unavailable: "转换或图片渲染组件不可用，请检查 LibreOffice 或 poppler-utils (pdftoppm) 是否就绪",
  conversion_profile_changed: "转换配置已更新，请重新上传",
  conversion_timeout: "文档转换超时",
  source_unavailable: "源文件不可用，请重新上传",
  artifact_unavailable: "预览产物不可用，请重新上传",
  spreadsheet_too_large: "工作簿超出表格预览上限，请拆分后预览",
  file_password_invalid: "文件密码缺失或不正确，或加密方式暂不支持",
  pdf_encrypted: "PDF 文档已加密，请输入密码解锁预览",
  office_encrypted: "Office 文档已加密，请输入密码解锁预览",
  archive_encrypted: "压缩包已加密，请输入解压密码解锁预览",
  unlock_rate_limited: "密码错误次数过多，请稍后再试",
  locked_source_expired: "加密源文件临时缓存已过期，请从业务系统重新打开或上传",
  preview_not_locked: "当前预览任务不需要输密解锁",
  archive_unsafe_path: "压缩包包含不安全的路径（如路径穿越或绝对路径），已拦截",
  archive_too_large: "压缩包条目数或解压体积超出安全上限，请拆分后预览",
  archive_too_deep: "压缩包目录层级或嵌套深度超出限制",
  archive_entry_not_found: "压缩包中未找到指定文件",
  archive_entry_unsupported: "压缩包内的该文件暂不支持在线预览",
  invalid_archive_request: "压缩包预览请求参数无效",
  invalid_preview_mode: "预览模式参数无效",
  mode_switch_not_allowed: "当前文件或模式不支持切换视图",
  download_not_allowed: "当前预览链接未授权下载文件",
  cad_converter_unavailable: "服务器未安装 DWG 转换组件（dwg2dxf / ODAFileConverter），可安装 libredwg-tools 或另存为 DXF 预览",
};

export class PreviewFailure extends Error {
  constructor(message, hint = "") {
    super(message);
    this.hint = hint;
  }
}

export function showPreviewFailure(panel, error) {
  const failure = error instanceof PreviewFailure
    ? error
    : new PreviewFailure("无法读取文件预览", "请稍后再试，或联系管理员");
  panel.querySelector("[data-failure-reason]").textContent = failure.message;
  const hint = panel.querySelector("[data-failure-hint]");
  hint.textContent = failure.hint;
  hint.hidden = !failure.hint;
  panel.hidden = false;
}
