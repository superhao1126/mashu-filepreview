package httpapi

import (
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

type previewPage struct {
	ID, Grant, Watermark, PolicyJSON string
	Failure                          *previewProblem
}

type previewProblem struct {
	Error        string `json:"error"`
	SourceStatus int    `json:"source_status,omitempty"`
	Message      string `json:"message,omitempty"`
	Hint         string `json:"hint,omitempty"`
}

var previewFailureMessages = map[string]previewProblem{
	"authorization_required":  {Message: "预览链接缺少有效授权", Hint: "请从业务系统重新打开文件，或联系链接提供方"},
	"preview_not_found":       {Message: "预览链接已过期或当前无权访问", Hint: "请从业务系统重新打开文件"},
	"invalid_source_request":  {Message: "预览参数无效", Hint: "请检查页码、工作表序号和其他预览选项"},
	"invalid_source_url":      {Message: "文件链接或链接编码无效", Hint: "请检查文件地址和链接编码方式"},
	"invalid_source_filename": {Message: "无法确定文件格式", Hint: "请提供带扩展名的文件名"},
	"source_host_forbidden":   {Message: "预览服务未获准访问此文件服务器", Hint: "请联系管理员检查允许访问的文件来源"},
	"source_download_failed":  {Message: "预览服务无法下载源文件", Hint: "请检查链接有效期、文件访问权限和网络连接"},
	"source_download_timeout": {Message: "下载源文件超时", Hint: "请稍后再试，或联系文件提供方"},
	"unsupported_format":      {Message: "暂不支持此文件格式", Hint: "请核对文件扩展名和服务支持的格式"},
	"upload_too_large":        {Message: "文件超过预览服务的大小限制", Hint: "请压缩或拆分文件后重试"},
	"empty_file":              {Message: "源文件为空", Hint: "请确认文件有内容后重新预览"},
	"file_password_invalid":     {Message: "文件密码缺失或不正确，或加密方式暂不支持", Hint: "请确认文件密码后重新预览"},
	"pdf_encrypted":             {Message: "PDF 文档已加密，需要输入密码解锁", Hint: "请在预览页输入文档密码，或通过 filePassword 参数传入"},
	"office_encrypted":          {Message: "Office 文档已加密，需要输入密码解锁", Hint: "请在预览页输入文档密码，或通过 filePassword 参数传入"},
	"archive_encrypted":         {Message: "压缩包已加密，需要提供解压密码", Hint: "请在预览页输入解压密码，或传入 filePassword 参数后重新预览"},
	"unlock_rate_limited":       {Message: "密码错误次数过多，请稍后再试", Hint: "出于安全保护已暂时限制该文件的解锁尝试"},
	"locked_source_expired":     {Message: "加密源文件临时缓存已过期", Hint: "请从业务系统重新上传或打开文件后输入密码"},
	"preview_not_locked":        {Message: "当前预览任务不需要输密解锁", Hint: "请刷新预览页后重试"},
	"invalid_purge_request":     {Message: "缓存清理请求参数无效", Hint: "请检查 olderThanSeconds 和 includeFailed 参数"},
	"archive_unsafe_path":       {Message: "压缩包包含不安全的路径（如路径穿越或绝对路径）", Hint: "出于安全防护已拦截该压缩包"},
	"archive_too_large":         {Message: "压缩包条目数量或解压体积超出安全上限", Hint: "请精简或拆分压缩包后重试"},
	"archive_too_deep":          {Message: "压缩包目录层级或嵌套深度超出限制", Hint: "请减少嵌套层级后重新预览"},
	"archive_entry_not_found":   {Message: "压缩包中未找到指定文件", Hint: "请刷新目录树后重试"},
	"archive_entry_unsupported": {Message: "压缩包内的该文件暂不支持在线预览", Hint: "请选择目录树中标记为可预览的文件"},
	"invalid_archive_request":   {Message: "压缩包预览请求参数无效", Hint: "请重新选择包内文件后重试"},
	"invalid_preview_mode":      {Message: "预览模式参数无效", Hint: "可选值为 grid、pdf 或 image"},
	"mode_switch_not_allowed":   {Message: "当前文件或模式不支持切换视图", Hint: "请使用当前预览视图查看"},
	"download_not_allowed":      {Message: "当前预览链接未授权下载文件", Hint: "如需下载请联系业务系统管理员开启下载权限"},
	"cad_converter_unavailable": {Message: "服务器未安装 DWG 转换组件（dwg2dxf / ODAFileConverter）", Hint: "可安装 libredwg-tools (dwg2dxf)，或将图纸另存为 DXF 格式后直接预览"},
	"uploads_busy":              {Message: "文件请求较多", Hint: "请稍后再试"},
	"queue_full":              {Message: "预览队列已满", Hint: "请稍后再试"},
	"internal_error":          {Message: "预览服务暂时无法处理此文件", Hint: "请稍后再试，或联系管理员"},
}

func (p previewProblem) described() previewProblem {
	if p.SourceStatus < 100 || p.SourceStatus > 599 {
		message := previewFailureMessages[p.Error]
		p.Message, p.Hint = message.Message, message.Hint
		if p.Message == "" {
			p.Message = "无法读取文件预览"
		}
		return p
	}
	status := p.SourceStatus
	switch {
	case status == http.StatusNotFound || status == http.StatusGone:
		p.Message = fmt.Sprintf("未找到源文件（HTTP %d）", status)
		p.Hint = "请检查文件是否已移动、删除或链接已失效"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		p.Message = fmt.Sprintf("源文件服务器拒绝访问（HTTP %d）", status)
		p.Hint = "请确认文件访问权限，或重新获取可下载的链接"
	case status >= 500:
		p.Message = fmt.Sprintf("源文件服务器返回错误（HTTP %d）", status)
		p.Hint = "请稍后再试，或联系文件提供方"
	default:
		p.Message = fmt.Sprintf("下载源文件失败（HTTP %d）", status)
		p.Hint = "请检查下载链接是否可用"
	}
	return p
}

func acceptsPreviewHTML(accept string) bool {
	var html, json float64
	for value := range strings.SplitSeq(accept, ",") {
		media, params, err := mime.ParseMediaType(value)
		if err != nil {
			continue
		}
		quality := 1.0
		if weight, ok := params["q"]; ok {
			quality, err = strconv.ParseFloat(weight, 64)
			if err != nil || quality < 0 || quality > 1 {
				continue
			}
		}
		switch media {
		case "text/html":
			html = max(html, quality)
		case "application/json":
			json = max(json, quality)
		}
	}
	return html > 0 && html >= json
}

func (s *handler) writePreviewFailure(w http.ResponseWriter, r *http.Request, status int, code string) {
	s.writePreviewProblem(w, r, status, previewProblem{Error: code})
}

func (s *handler) writePreviewProblem(w http.ResponseWriter, r *http.Request, status int, problem previewProblem) {
	pageRequest := r.Method == http.MethodGet && (r.Pattern == "GET /onlinePreview" || r.Pattern == "GET /preview/{id}")
	if pageRequest {
		w.Header().Add("Vary", "Accept")
	}
	if !pageRequest || !acceptsPreviewHTML(r.Header.Get("Accept")) {
		if problem.SourceStatus != 0 {
			problem = problem.described()
		}
		writeJSON(w, status, problem)
		return
	}
	problem = problem.described()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors "+s.frameAncestors)
	w.WriteHeader(status)
	if err := s.page.Execute(w, previewPage{Failure: &problem}); err != nil {
		slog.Error("render preview failure", "error", err)
	}
}

func (s *handler) previewInternalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("preview request failed", "error", err)
	s.writePreviewFailure(w, r, http.StatusInternalServerError, "internal_error")
}
