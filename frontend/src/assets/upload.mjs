import { PreviewFailure, previewErrors, showPreviewFailure } from "./preview-errors.mjs";

const form = document.querySelector("#upload-form");
const fileInput = document.querySelector("#file");
const uploadMode = document.querySelector("#upload-mode");
const uploadPassword = document.querySelector("#upload-password");
const button = document.querySelector("#upload");
const urlForm = document.querySelector("#url-form");
const urlButton = document.querySelector("#preview-url");
const status = document.querySelector("#upload-status");
const frame = document.querySelector("#preview-frame");
const placeholder = document.querySelector("#placeholder");
const failurePanel = document.querySelector("#preview-failure");
const openPreview = document.querySelector("#open-preview");
const previewPanel = document.querySelector(".preview-panel");
const previewHint = document.querySelector("#preview-hint");
const dropZone = document.querySelector("#drop-zone");
const fileLabel = document.querySelector("#file-label");
const fileDetail = document.querySelector("#file-detail");
const previewsURL = "/api/v1/previews";
let flow = null;

const uploadErrors = {
  authorization_required: "请使用本机地址打开上传测试页。",
  upload_too_large: "文件超过服务的上传大小限制。",
  empty_file: "请选择非空文件。",
  unsupported_format: "暂不支持这个文件格式。",
  uploads_busy: "上传请求较多，请稍后重试。",
  queue_full: "预览队列已满，请稍后重试。",
  invalid_source_url: "文件链接或链接编码无效，请检查地址与 AES 配置。",
  invalid_source_request: "预览参数无效，请检查页码和其他选项。",
  invalid_source_filename: "请提供包含扩展名的有效文件名。",
  source_host_forbidden: "此文件服务器未获准访问，请在服务配置的 source_hosts 中添加文件服务器地址。",
  source_download_failed: "无法下载文件，请检查链接、源文件鉴权和网络连接。",
  source_download_timeout: "下载文件超时，请稍后重试。",
  file_password_invalid: "文件密码缺失、错误，或该加密方式暂不支持。",
};

function showStatus(message, failed = false) {
  status.textContent = message;
  status.toggleAttribute("data-error", failed);
  status.hidden = false;
}

function clearPreview() {
  frame.hidden = true;
  frame.removeAttribute("src");
  openPreview.hidden = true;
  openPreview.removeAttribute("href");
  placeholder.hidden = false;
  failurePanel.hidden = true;
  previewPanel.removeAttribute("data-ready");
  previewPanel.setAttribute("aria-busy", "false");
  previewHint.hidden = false;
}

async function request(url, options) {
  let response;
  try {
    response = await fetch(url, { ...options, credentials: "omit", redirect: "error" });
  } catch {
    options.signal.throwIfAborted();
    throw new PreviewFailure("无法连接预览服务", "请检查网络连接和服务是否已启动");
  }
  const result = await response.json().catch(() => ({}));
  if (!response.ok) {
    const message = result.message || uploadErrors[result.error] || previewErrors[result.error];
    throw new PreviewFailure(message || `预览请求失败（HTTP ${response.status}）`, result.hint);
  }
  return result;
}

function reset() {
  flow?.abort();
  flow = null;
  button.disabled = false;
  urlButton.disabled = false;
  status.hidden = true;
  clearPreview();
}

function updateSelectedFile() {
  reset();
  const file = fileInput.files[0];
  fileLabel.textContent = file ? file.name : "把文件拖到这里";
  fileDetail.textContent = file
    ? `${new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 1 }).format(file.size / (file.size < 1048576 ? 1024 : 1048576))} ${file.size < 1048576 ? "KB" : "MB"} · 点击可重新选择`
    : "或点击选择一份文件";
}

fileInput.addEventListener("change", updateSelectedFile);
urlForm.addEventListener("input", reset);

const sourceTabs = [...document.querySelectorAll('[role="tab"]')];
function selectSource(tab) {
  for (const item of sourceTabs) {
    const selected = item === tab;
    item.setAttribute("aria-selected", String(selected));
    item.tabIndex = selected ? 0 : -1;
    document.getElementById(item.getAttribute("aria-controls")).hidden = !selected;
  }
}
sourceTabs.forEach((tab, index) => {
  tab.addEventListener("click", () => selectSource(tab));
  tab.addEventListener("keydown", event => {
    const positions = { ArrowRight: (index + 1) % sourceTabs.length, ArrowLeft: (index + sourceTabs.length - 1) % sourceTabs.length, Home: 0, End: sourceTabs.length - 1 };
    if (!(event.key in positions)) return;
    event.preventDefault();
    const next = sourceTabs[positions[event.key]];
    selectSource(next);
    next.focus();
  });
});

for (const type of ["dragenter", "dragover"]) {
  dropZone.addEventListener(type, event => {
    if (!event.dataTransfer?.types.includes("Files")) return;
    event.preventDefault();
    dropZone.setAttribute("data-dragging", "");
  });
}
dropZone.addEventListener("dragleave", event => {
  if (!dropZone.contains(event.relatedTarget)) dropZone.removeAttribute("data-dragging");
});
dropZone.addEventListener("drop", event => {
  event.preventDefault();
  dropZone.removeAttribute("data-dragging");
  const files = event.dataTransfer?.files;
  if (!files?.length) return;
  if (files.length !== 1) {
    showStatus("请一次选择一份文件预览。", true);
    return;
  }
  fileInput.files = files;
  updateSelectedFile();
});
for (const type of ["dragover", "drop"]) {
  document.addEventListener(type, event => {
    if (event.dataTransfer?.types.includes("Files")) event.preventDefault();
  });
}

async function createPreview(endpoint, body, extraHeaders, message) {
  flow?.abort();
  const controller = new AbortController();
  flow = controller;
  const { signal } = controller;
  const headers = { "X-Preview-Local": "1", ...extraHeaders };
  const options = { headers, signal };
  clearPreview();
  previewPanel.setAttribute("aria-busy", "true");
  previewHint.hidden = true;
  button.disabled = true;
  urlButton.disabled = true;
  showStatus(message);

  try {
    let task = await request(endpoint, { ...options, method: "POST", body });
    const suppliedURL = task.preview_url?.includes("?grant=") || task.expires_at ? task.preview_url : null;
    const taskURL = `${previewsURL}/${encodeURIComponent(task.id)}`;
    while (task.status === "waiting" || task.status === "converting") {
      showStatus(task.status === "waiting" ? "正在排队…" : "正在处理文件…");
      await new Promise(resolve => setTimeout(resolve, 1000));
      task = await request(taskURL, options);
    }
    if (task.status !== "ready") {
      throw new PreviewFailure(previewErrors[task.error_code] || "预览处理失败");
    }

    const embed = suppliedURL ? { url: suppliedURL } : await request(`${taskURL}/embed`, { ...options, method: "POST" });
    signal.throwIfAborted();
    const url = new URL(embed.url, location.origin);
    if (url.origin !== location.origin || url.pathname !== `/preview/${encodeURIComponent(task.id)}`) {
      throw new PreviewFailure("预览服务返回了无效的预览地址", "请重新生成预览");
    }
    frame.src = url.href;
    openPreview.href = url.href;
    placeholder.hidden = true;
    frame.hidden = false;
    openPreview.hidden = false;
    previewPanel.setAttribute("data-ready", "");
    showStatus("预览已就绪。");
  } catch (error) {
    if (!signal.aborted) {
      status.hidden = true;
      placeholder.hidden = true;
      showPreviewFailure(failurePanel, error);
    }
  } finally {
    if (flow === controller) {
      flow = null;
      button.disabled = false;
      urlButton.disabled = false;
      previewPanel.setAttribute("aria-busy", "false");
      previewHint.hidden = !frame.hidden || !failurePanel.hidden;
    }
  }
}

form.addEventListener("submit", event => {
  event.preventDefault();
  const file = fileInput.files[0];
  if (!file) {
    showStatus("请选择文件。", true);
    return;
  }
  const body = new FormData();
  body.append("file", file);
  const password = uploadPassword?.value || "";
  if (password) body.append("filePassword", password);
  const mode = uploadMode?.value || "";
  const endpoint = mode ? `${previewsURL}?officePreviewType=${encodeURIComponent(mode)}` : previewsURL;
  void createPreview(endpoint, body, {}, "正在上传文件…");
});

urlForm.addEventListener("submit", event => {
  event.preventDefault();
  const values = new FormData(urlForm);
  const input = Object.fromEntries(values);
  input.url = input.url.trim();
  input.page = Number(input.page);
  for (const key of ["forceUpdatedCache", "usePasswordCache"]) input[key] = values.has(key);
  void createPreview(`${previewsURL}/url`, JSON.stringify(input), { "Content-Type": "application/json" }, "正在下载文件…");
});
