import { PreviewFailure, previewErrors, showPreviewFailure } from "./preview-errors.mjs";

const { id, grant, watermark: signedWatermark = "", policy: rawPolicy = "" } = document.body.dataset;
delete document.body.dataset.grant;
delete document.body.dataset.watermark;
delete document.body.dataset.policy;
const headers = { Authorization: `Bearer ${grant}` };
const statusURL = `/api/v1/previews/${id}`;
const filename = document.querySelector("#filename");
const status = document.querySelector("#status");
const content = document.querySelector("#content");
const display = document.querySelector("#document");
const params = new URLSearchParams(location.search);
const keyword = (params.get("highlightall") || "").slice(0, 256);

function parseViewerPolicy(encoded, fallbackWatermark) {
  const defaults = {
    watermark: fallbackWatermark.slice(0, 512),
    watermarkStyle: null,
    allowDownload: false,
    allowPrint: false,
    allowCopy: true,
  };
  if (!encoded) return defaults;
  try {
    const parsed = JSON.parse(encoded);
    if (!parsed || typeof parsed !== "object") return defaults;
    return {
      watermark: typeof parsed.watermark === "string" ? parsed.watermark.slice(0, 512) : defaults.watermark,
      watermarkStyle: parsed.watermarkStyle && typeof parsed.watermarkStyle === "object" ? parsed.watermarkStyle : null,
      allowDownload: Boolean(parsed.allowDownload),
      allowPrint: Boolean(parsed.allowPrint),
      allowCopy: parsed.allowCopy !== false,
    };
  } catch {
    return defaults;
  }
}

// Policy and watermark come exclusively from the server-verified grant (never from untrusted URL query params).
const viewerPolicy = parseViewerPolicy(rawPolicy, signedWatermark);
const watermark = viewerPolicy.watermark;
let activeTask = null;
let activeController = null;
let applyReaderTheme = null;
let triggerControlledDownload = null;

const THEME_STORAGE_KEY = "file-preview-reader-theme";
const THEMES = [
  { id: "light", label: "浅色" },
  { id: "sepia", label: "护眼" },
  { id: "dark", label: "深色" },
];

function isEmbeddedChildFrame() {
  try {
    return Boolean(window.frameElement && window.frameElement.classList.contains("archive-frame"));
  } catch {
    return false;
  }
}

// Reader theme switcher & fullscreen control
(function initViewerChrome() {
  const embeddedChild = isEmbeddedChildFrame();
  if (embeddedChild) {
    document.body.classList.add("is-embedded-child");
  }

  const themeBtn = document.querySelector("#reader-theme-btn");
  const fullscreenBtn = document.querySelector("#fullscreen-btn");

  const applyTheme = themeId => {
    const found = THEMES.find(t => t.id === themeId) || THEMES[0];
    document.documentElement.dataset.readerTheme = found.id;
    if (themeBtn) {
      themeBtn.textContent = found.label;
      themeBtn.setAttribute("aria-label", `当前阅读主题：${found.label}，点击切换`);
    }
  };
  applyReaderTheme = (themeId, persist = true) => {
    applyTheme(themeId);
    if (persist && !embeddedChild) {
      const current = document.documentElement.dataset.readerTheme || "light";
      try { localStorage.setItem(THEME_STORAGE_KEY, current); } catch { /* Ignore */ }
    }
  };

  let saved = "light";
  try {
    const parentTheme = embeddedChild ? window.parent?.document?.documentElement?.dataset?.readerTheme : "";
    const stored = parentTheme || localStorage.getItem(THEME_STORAGE_KEY);
    if (THEMES.some(t => t.id === stored)) saved = stored;
  } catch { /* Storage may be disabled in sandboxed iframes. */ }
  applyTheme(saved);

  if (embeddedChild) {
    window.addEventListener("storage", event => {
      if (event.key === THEME_STORAGE_KEY && event.newValue) {
        applyTheme(event.newValue);
      }
    });
    try {
      const parentRoot = window.parent?.document?.documentElement;
      if (parentRoot) {
        const observer = new MutationObserver(() => {
          const next = parentRoot.dataset.readerTheme;
          if (next) applyTheme(next);
        });
        observer.observe(parentRoot, { attributes: true, attributeFilter: ["data-reader-theme"] });
      }
    } catch { /* Ignore cross-origin parent */ }
  }

  if (themeBtn && !embeddedChild) {
    themeBtn.addEventListener("click", () => {
      const current = document.documentElement.dataset.readerTheme || "light";
      const idx = THEMES.findIndex(t => t.id === current);
      const next = THEMES[(idx + 1) % THEMES.length];
      applyTheme(next.id);
      try { localStorage.setItem(THEME_STORAGE_KEY, next.id); } catch { /* Ignore */ }
    });
  }

  if (fullscreenBtn && document.fullscreenEnabled && !embeddedChild) {
    fullscreenBtn.hidden = false;
    const syncFullscreen = () => {
      const active = Boolean(document.fullscreenElement);
      fullscreenBtn.setAttribute("aria-pressed", String(active));
      fullscreenBtn.textContent = active ? "退出全屏" : "全屏";
    };
    fullscreenBtn.addEventListener("click", () => {
      if (document.fullscreenElement) {
        void document.exitFullscreen().catch(() => {});
      } else {
        void document.documentElement.requestFullscreen().catch(() => {});
      }
    });
    document.addEventListener("fullscreenchange", syncFullscreen);
    syncFullscreen();
  }
})();

// Controlled download, print, copy protection & iframe postMessage bridge
function notifyHost(eventName, payload = {}) {
  if (isEmbeddedChildFrame()) return;
  try {
    if (!window.parent || window.parent === window) return;
    window.parent.postMessage({
      source: "file-preview",
      version: 1,
      id,
      event: eventName,
      payload,
    }, "*");
  } catch { /* Ignore cross-origin postMessage failures */ }
}

function isEditableInput(target) {
  if (!target || !(target instanceof Element)) return false;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || target.isContentEditable;
}

(function initSecurityPolicies() {
  const root = document.documentElement;
  const enforceRootClasses = () => {
    if (!viewerPolicy.allowPrint && !root.classList.contains("no-print")) {
      root.classList.add("no-print");
    }
    if (!viewerPolicy.allowCopy && !root.classList.contains("no-copy")) {
      root.classList.add("no-copy");
    }
  };
  enforceRootClasses();
  if (!viewerPolicy.allowPrint || !viewerPolicy.allowCopy) {
    const policyObserver = new MutationObserver(() => enforceRootClasses());
    policyObserver.observe(root, { attributes: true, attributeFilter: ["class"] });
  }

  if (!viewerPolicy.allowPrint) {
    document.addEventListener("keydown", event => {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "p") {
        event.preventDefault();
        event.stopImmediatePropagation();
      }
    }, true);
  }

  if (!viewerPolicy.allowCopy) {
    const blockCopyEvent = event => {
      if (isEditableInput(event.target) && event.target.closest(".viewer-search-bar, .text-search-group, .workbook-search-group, .cad-search-group, .archive-search-box, .unlock-form, .pdf-anno-layer")) {
        return;
      }
      event.preventDefault();
      event.stopImmediatePropagation();
    };
    document.addEventListener("copy", blockCopyEvent, true);
    document.addEventListener("cut", blockCopyEvent, true);
    document.addEventListener("contextmenu", blockCopyEvent, true);
    document.addEventListener("selectstart", blockCopyEvent, true);
    document.addEventListener("keydown", event => {
      if (!(event.ctrlKey || event.metaKey)) return;
      const key = event.key.toLowerCase();
      if ((key === "c" || key === "x" || key === "a") && !isEditableInput(event.target)) {
        event.preventDefault();
        event.stopImmediatePropagation();
      }
    }, true);
  }

  const printBtn = document.querySelector("#print-btn");
  if (printBtn && viewerPolicy.allowPrint && !isEmbeddedChildFrame()) {
    printBtn.hidden = false;
    printBtn.addEventListener("click", () => window.print());
  }

  const downloadBtn = document.querySelector("#download-btn");
  let downloading = false;
  triggerControlledDownload = async () => {
    if (!viewerPolicy.allowDownload || !activeTask || activeTask.kind === "image-stream" || downloading) {
      return false;
    }
    downloading = true;
    const originalLabel = downloadBtn?.textContent || "下载";
    if (downloadBtn) {
      downloadBtn.disabled = true;
      downloadBtn.textContent = "下载中…";
    }
    try {
      const sep = activeTask.artifact_url.includes("?") ? "&" : "?";
      const response = await request(`${activeTask.artifact_url}${sep}download=1`);
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = activeTask.name || "download";
      document.body.append(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
      return true;
    } catch (err) {
      notifyHost("error", { code: "download_failed", message: err?.message || "文件下载失败" });
      return false;
    } finally {
      downloading = false;
      if (downloadBtn) {
        downloadBtn.disabled = false;
        downloadBtn.textContent = originalLabel;
      }
    }
  };
  if (downloadBtn) {
    downloadBtn.addEventListener("click", () => { void triggerControlledDownload(); });
  }

  // Host iframe postMessage command listener
  window.addEventListener("message", event => {
    if (isEmbeddedChildFrame() || !window.parent || window.parent === window) return;
    if (event.source !== window.parent) return;
    const msg = event.data;
    if (!msg || typeof msg !== "object" || msg.target !== "file-preview") return;
    const action = typeof msg.action === "string" ? msg.action : "";
    const payload = msg.payload && typeof msg.payload === "object" ? msg.payload : {};
    switch (action) {
      case "setTheme":
        if (typeof payload.theme === "string" && applyReaderTheme) {
          applyReaderTheme(payload.theme, true);
        }
        break;
      case "jumpToPage":
        if (activeController && typeof activeController.jumpToPage === "function") {
          activeController.jumpToPage(payload.page);
        }
        break;
      case "search":
        if (activeController && typeof activeController.search === "function") {
          activeController.search(payload.keyword ?? "");
        }
        break;
      case "print":
        if (viewerPolicy.allowPrint) {
          window.print();
        } else {
          notifyHost("error", { code: "print_not_allowed", message: "当前预览链接未授权打印" });
        }
        break;
      case "download":
        if (viewerPolicy.allowDownload && activeTask && activeTask.kind !== "image-stream") {
          void triggerControlledDownload();
        } else {
          notifyHost("error", { code: "download_not_allowed", message: "当前预览链接未授权下载" });
        }
        break;
      case "getState":
        notifyHost("state", {
          id,
          name: activeTask?.name || "",
          format: activeTask?.format || "",
          kind: activeTask?.kind || "",
          mode: activeTask?.mode || "",
          page: activeController?.getPage ? activeController.getPage() : 1,
          totalPages: activeController?.totalPages || 1,
          theme: document.documentElement.dataset.readerTheme || "light",
          permissions: {
            allowDownload: viewerPolicy.allowDownload && activeTask?.kind !== "image-stream",
            allowPrint: viewerPolicy.allowPrint,
            allowCopy: viewerPolicy.allowCopy,
          },
        });
        break;
    }
  });
})();

// Tamper-resistant watermark overlay (supports multi-line, {{time}} placeholder & signed style)
let watermarkObserver = null;
let watermarkBodyObserver = null;
let watermarkActive = false;

function formatWatermarkTime(date = new Date()) {
  const pad = n => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function expandWatermarkLines(text) {
  const expanded = text.replaceAll("{{time}}", formatWatermarkTime());
  return expanded.split("\n").slice(0, 4);
}

function buildWatermarkLayer(text, style) {
  const layer = document.createElement("div");
  layer.id = "watermark";
  layer.setAttribute("aria-hidden", "true");
  if (style) {
    if (typeof style.angle === "number" && Number.isFinite(style.angle) && style.angle >= -90 && style.angle <= 90) {
      layer.style.setProperty("--wm-angle", `${style.angle}deg`);
    }
    if (typeof style.fontSize === "number" && Number.isFinite(style.fontSize) && style.fontSize >= 10 && style.fontSize <= 48) {
      layer.style.setProperty("--wm-size", `${style.fontSize}px`);
    }
    if (typeof style.opacity === "number" && Number.isFinite(style.opacity) && style.opacity >= 0.05 && style.opacity <= 0.6) {
      layer.style.setProperty("--wm-opacity", String(style.opacity));
      layer.dataset.customOpacity = "1";
    }
    if (typeof style.color === "string" && /^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$/.test(style.color)) {
      layer.style.setProperty("--wm-color", style.color);
      layer.dataset.customColor = "1";
    }
  }
  const lines = expandWatermarkLines(text);
  for (let index = 0; index < 12; index++) {
    const cell = document.createElement("div");
    cell.className = "watermark-cell";
    for (const line of lines) {
      const span = document.createElement("span");
      span.className = "watermark-line";
      span.textContent = line;
      cell.append(span);
    }
    layer.append(cell);
  }
  return layer;
}

function mountWatermark(text, style = null) {
  if (!text) return;
  watermarkActive = true;
  let rebuilding = false;

  const ensureLayer = () => {
    if (!watermarkActive || rebuilding) return;
    rebuilding = true;
    try {
      watermarkObserver?.disconnect();
      watermarkBodyObserver?.disconnect();
      document.querySelectorAll("#watermark").forEach(node => node.remove());
      const layer = buildWatermarkLayer(text, style);
      document.body.append(layer);
      watermarkObserver = new MutationObserver(() => ensureLayer());
      watermarkObserver.observe(layer, {
        attributes: true,
        childList: true,
        subtree: true,
        characterData: true,
      });
      watermarkBodyObserver = new MutationObserver(() => {
        if (!document.body.contains(layer)) ensureLayer();
      });
      watermarkBodyObserver.observe(document.body, { childList: true });
    } finally {
      rebuilding = false;
    }
  };

  ensureLayer();
}

function destroyWatermark() {
  watermarkActive = false;
  watermarkObserver?.disconnect();
  watermarkBodyObserver?.disconnect();
  watermarkObserver = null;
  watermarkBodyObserver = null;
  document.querySelector("#watermark")?.remove();
}

function hasSameOriginParentWatermark() {
  try {
    if (window.parent && window.parent !== window && window.parent.location.origin === location.origin) {
      return Boolean(window.parent.document.querySelector("#watermark"));
    }
  } catch { /* Cross-origin business iframe parent: always render our own watermark. */ }
  return false;
}

if (watermark && !hasSameOriginParentWatermark()) {
  mountWatermark(watermark, viewerPolicy.watermarkStyle);
}

function highlightText(root, query = keyword, options = {}) {
  const created = [];
  if (!query) return created;
  const caseInsensitive = Boolean(options.caseInsensitive);
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const nodes = [];
  let text = "";
  while (walker.nextNode()) {
    const node = walker.currentNode;
    nodes.push({ node, start: text.length });
    text += node.textContent;
  }
  const haystack = caseInsensitive ? text.toLowerCase() : text;
  const needle = caseInsensitive ? query.toLowerCase() : query;
  if (!needle) return created;

  const matches = [];
  for (let offset = 0; offset < haystack.length;) {
    const start = haystack.indexOf(needle, offset);
    if (start < 0) break;
    matches.push([start, start + needle.length]);
    offset = start + needle.length;
  }
  if (matches.length === 0) return created;

  let firstMatch = 0;
  for (const { node, start } of nodes) {
    const end = start + node.textContent.length;
    while (firstMatch < matches.length && matches[firstMatch][1] <= start) firstMatch++;
    const fragment = document.createDocumentFragment();
    let offset = 0;
    for (let index = firstMatch; index < matches.length && matches[index][0] < end; index++) {
      const from = Math.max(start, matches[index][0]) - start;
      const to = Math.min(end, matches[index][1]) - start;
      fragment.append(node.textContent.slice(offset, from));
      const mark = document.createElement("mark");
      mark.textContent = node.textContent.slice(from, to);
      fragment.append(mark);
      created.push(mark);
      offset = to;
    }
    if (offset > 0) {
      fragment.append(node.textContent.slice(offset));
      node.replaceWith(fragment);
    }
  }
  return created;
}

function clearHighlights(root) {
  const marks = root.querySelectorAll("mark");
  for (const mark of marks) {
    mark.replaceWith(document.createTextNode(mark.textContent || ""));
  }
  if (marks.length > 0) root.normalize();
}

function insertHeaderControl(nav) {
  const header = document.querySelector("header");
  const actions = document.querySelector("#viewer-actions");
  if (actions && actions.parentElement === header) {
    header.insertBefore(nav, actions);
  } else {
    header.append(nav);
  }
}

async function copyText(text) {
  if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    await navigator.clipboard.writeText(text);
    return;
  }
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.className = "sr-copy-area";
  document.body.append(area);
  area.select();
  const ok = document.execCommand("copy");
  area.remove();
  if (!ok) throw new Error("copy failed");
}

async function request(url) {
  let response;
  try {
    response = await fetch(url, { headers, credentials: "omit" });
  } catch {
    throw new PreviewFailure("无法连接预览服务", "请检查网络连接后重新打开预览");
  }
  if (response.status === 401 || response.status === 404) {
    throw new PreviewFailure("预览链接已过期或当前无权访问", "请从业务系统重新打开文件");
  }
  if (!response.ok) {
    const result = await response.json().catch(() => ({}));
    throw new PreviewFailure(previewErrors[result.error] || `预览请求失败（HTTP ${response.status}）`);
  }
  return response;
}

function showError(error) {
  status.hidden = true;
  display.hidden = true;
  document.querySelector("#controls").hidden = true;
  document.querySelector("#text-controls")?.remove();
  document.querySelector("#image-controls")?.remove();
  document.querySelector("#workbook-controls")?.remove();
  document.querySelector("#archive-controls")?.remove();
  document.querySelector("#email-controls")?.remove();
  document.querySelector("#mindmap-controls")?.remove();
  document.querySelector("#diagram-controls")?.remove();
  document.querySelector("#epub-controls")?.remove();
  document.querySelector("#media-controls")?.remove();
  document.querySelector("#cad-controls")?.remove();
  document.querySelector("#mode-switch")?.remove();
  document.querySelector("#ofd-meta-badge")?.remove();
  const unlockPanel = document.querySelector("#unlock-panel");
  if (unlockPanel) unlockPanel.hidden = true;
  destroyWatermark();
  content.classList.add("failure-mode");
  showPreviewFailure(document.querySelector("#preview-failure"), error);
  notifyHost("error", {
    code: error?.code || "preview_failed",
    message: error instanceof PreviewFailure ? error.message : "无法读取文件预览",
  });
}

const MODE_LABELS = {
  grid: "网格视图",
  pdf: "原样 PDF",
  image: "图片模式",
};

function mountModeSwitch(task) {
  document.querySelector("#mode-switch")?.remove();
  const modes = Array.isArray(task.available_modes) ? task.available_modes : [];
  if (modes.length < 2) return;

  const group = document.createElement("div");
  group.id = "mode-switch";
  group.className = "mode-switch";
  group.setAttribute("role", "group");
  group.setAttribute("aria-label", "切换预览视图");

  let switching = false;
  const buttons = modes.map(modeId => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "mode-switch-btn";
    btn.textContent = MODE_LABELS[modeId] || modeId;
    const isCurrent = task.mode === modeId;
    btn.setAttribute("aria-pressed", String(isCurrent));
    if (isCurrent) btn.disabled = true;
    btn.addEventListener("click", async () => {
      if (switching || isCurrent) return;
      switching = true;
      const originalText = btn.textContent;
      btn.textContent = "切换中…";
      buttons.forEach(item => { item.disabled = true; });
      try {
        const res = await fetch(`/api/v1/previews/${encodeURIComponent(task.id)}/mode`, {
          method: "POST",
          headers: { ...headers, "Content-Type": "application/json" },
          credentials: "omit",
          body: JSON.stringify({ mode: modeId }),
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok || !data.preview_url) {
          throw new PreviewFailure(previewErrors[data.error] || `视图切换失败（HTTP ${res.status}）`);
        }
        const nextURL = new URL(data.preview_url, location.origin);
        for (const carry of ["page", "highlightall"]) {
          const val = params.get(carry);
          if (val && !nextURL.searchParams.has(carry)) {
            nextURL.searchParams.set(carry, val);
          }
        }
        notifyHost("modeChange", { fromMode: task.mode || "", toMode: modeId, targetId: data.id || "" });
        location.replace(nextURL.href);
      } catch (err) {
        switching = false;
        btn.textContent = originalText;
        buttons.forEach((item, idx) => { item.disabled = modes[idx] === task.mode; });
        showError(err);
      }
    });
    return btn;
  });
  group.append(...buttons);
  insertHeaderControl(group);
}

const UNLOCK_TITLES = {
  pdf_encrypted: "此 PDF 文档已加密",
  office_encrypted: "此 Office 文档已加密",
  archive_encrypted: "此压缩包已加密",
};

function showUnlockPanel(task) {
  const panel = document.querySelector("#unlock-panel");
  if (!panel) {
    const fail = new PreviewFailure(previewErrors[task.error_code] || "文件已加密，无法预览");
    fail.code = task.error_code || "file_password_invalid";
    throw fail;
  }
  status.hidden = true;
  display.hidden = true;
  document.querySelector("#controls").hidden = true;
  document.querySelector("#preview-failure").hidden = true;
  content.classList.add("failure-mode");

  const titleEl = document.querySelector("#unlock-title");
  const descEl = document.querySelector("#unlock-desc");
  const form = document.querySelector("#unlock-form");
  const input = document.querySelector("#unlock-password");
  const toggleBtn = document.querySelector("#unlock-toggle");
  const errorEl = document.querySelector("#unlock-error");
  const submitBtn = document.querySelector("#unlock-submit");

  if (titleEl) titleEl.textContent = UNLOCK_TITLES[task.error_code] || "此文档已加密";
  if (descEl) {
    const label = task.name ? `「${task.name}」` : "该文件";
    descEl.textContent = `${label}受密码保护，请输入密码以解锁预览`;
  }
  if (errorEl) {
    errorEl.textContent = "";
    errorEl.hidden = true;
  }
  panel.hidden = false;
  notifyHost("error", {
    code: task.error_code,
    message: previewErrors[task.error_code] || "文件已加密，需要输入密码解锁",
    unlockable: true,
  });

  if (toggleBtn && input) {
    toggleBtn.addEventListener("click", () => {
      const showing = input.type === "text";
      input.type = showing ? "password" : "text";
      toggleBtn.textContent = showing ? "显示" : "隐藏";
      toggleBtn.setAttribute("aria-label", showing ? "显示密码" : "隐藏密码");
      input.focus();
    });
  }

  let submitting = false;
  const showInlineError = msg => {
    if (!errorEl) return;
    errorEl.textContent = msg;
    errorEl.hidden = false;
  };

  if (form && input && submitBtn) {
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (submitting) return;
      const password = input.value;
      if (!password) {
        showInlineError("请输入文件密码");
        input.focus();
        return;
      }
      submitting = true;
      submitBtn.disabled = true;
      submitBtn.textContent = "解锁中…";
      if (errorEl) errorEl.hidden = true;
      try {
        const res = await fetch(`/api/v1/previews/${encodeURIComponent(id)}/unlock`, {
          method: "POST",
          headers: { ...headers, "Content-Type": "application/json" },
          credentials: "omit",
          body: JSON.stringify({ password }),
        });
        const data = await res.json().catch(() => ({}));
        if (res.ok && data.preview_url) {
          const nextURL = new URL(data.preview_url, location.origin);
          for (const carry of ["page", "highlightall"]) {
            const val = params.get(carry);
            if (val && !nextURL.searchParams.has(carry)) {
              nextURL.searchParams.set(carry, val);
            }
          }
          location.replace(nextURL.href);
          return;
        }
        if (res.status === 429 || data.error === "unlock_rate_limited") {
          const secs = Number(data.retry_after) || 300;
          const waitText = secs >= 60 ? `${Math.ceil(secs / 60)} 分钟` : `${secs} 秒`;
          showInlineError(`密码错误次数过多，请 ${waitText} 后再试`);
          return;
        }
        if (res.status === 410 || data.error === "locked_source_expired") {
          showInlineError(previewErrors.locked_source_expired);
          input.disabled = true;
          submitBtn.disabled = true;
          return;
        }
        if (data.error === "file_password_invalid") {
          const rem = Number(data.remaining_attempts);
          const suffix = Number.isInteger(rem) && rem > 0 ? `（还可重试 ${rem} 次）` : "";
          showInlineError(`密码不正确，请重新输入${suffix}`);
          input.select();
          input.focus();
          return;
        }
        showInlineError(previewErrors[data.error] || `解锁失败（HTTP ${res.status}）`);
      } catch {
        showInlineError("网络异常，请检查连接后重试");
      } finally {
        submitting = false;
        if (!input.disabled) {
          submitBtn.disabled = false;
          submitBtn.textContent = "解锁并预览";
        }
      }
    });
    input.focus();
  }
}

async function start() {
  while (true) {
    const task = await (await request(statusURL)).json();
    filename.textContent = task.name;
    document.title = task.name;

    if (task.status === "failed") {
      if (task.unlockable && UNLOCK_TITLES[task.error_code]) {
        showUnlockPanel(task);
        return;
      }
      const fail = new PreviewFailure(previewErrors[task.error_code] || "预览处理失败");
      fail.code = task.error_code || "preview_failed";
      throw fail;
    }
    if (task.status === "ready") {
      activeTask = task;
      const downloadableKinds = new Set(["pdf", "image", "text", "audio", "video"]);
      const downloadBtn = document.querySelector("#download-btn");
      if (downloadBtn && viewerPolicy.allowDownload && downloadableKinds.has(task.kind) && !isEmbeddedChildFrame()) {
        downloadBtn.hidden = false;
      }
      const onPageChange = (page, totalPages) => notifyHost("pageChange", { page, totalPages });
      mountModeSwitch(task);
      if (task.kind === "pdf") {
        const { openPDFViewer } = await import("./pdf-viewer.mjs");
        activeController = await openPDFViewer(task.artifact_url, {
          content,
          display,
          status,
          headers,
          params,
          initialKeyword: keyword,
          highlightText,
          onPageChange,
          allowCopy: viewerPolicy.allowCopy,
          fileName: task.name,
        });
      } else if (task.kind === "image-stream") {
        const { openImageStream } = await import("./image-stream.mjs");
        const manifest = await (await request(task.artifact_url)).json();
        activeController = openImageStream(task, manifest, { content, display, headers, params, onPageChange });
      } else if (task.kind === "spreadsheet") {
        const { openWorkbook } = await import("./workbook.mjs");
        const workbook = await (await request(task.artifact_url)).json();
        activeController = openWorkbook(display, workbook, {
          page: params.get("page"),
          keyword,
          highlightText,
          insertHeaderControl,
          copyText,
          allowCopy: viewerPolicy.allowCopy,
          onPageChange,
        });
        content.classList.add("workbook-mode");
        content.tabIndex = -1;
      } else if (task.kind === "archive") {
        const { openArchive } = await import("./archive.mjs");
        const tree = await (await request(task.artifact_url)).json();
        openArchive(display, tree, { task, headers, keyword, watermark, insertHeaderControl });
        content.classList.add("archive-mode");
        content.tabIndex = -1;
      } else if (task.kind === "ofd") {
        const { openOFD } = await import("./ofd.mjs");
        const doc = await (await request(task.artifact_url)).json();
        openOFD(display, doc, { content, pageParam: params.get("page"), keyword });
      } else if (task.kind === "email") {
        const { openEmail } = await import("./email.mjs");
        const doc = await (await request(task.artifact_url)).json();
        openEmail(display, doc, { task, headers, keyword, watermark, highlightText });
        content.classList.add("email-mode");
      } else if (task.kind === "mindmap") {
        const { openMindmap } = await import("./mindmap.mjs");
        const doc = await (await request(task.artifact_url)).json();
        openMindmap(display, doc, { keyword, highlightText });
        content.classList.add("mindmap-mode");
        content.tabIndex = -1;
      } else if (task.kind === "diagram") {
        const { openDiagram } = await import("./diagram.mjs");
        const doc = await (await request(task.artifact_url)).json();
        openDiagram(display, doc, { keyword });
        content.classList.add("mindmap-mode");
        content.tabIndex = -1;
      } else if (task.kind === "cad") {
        const { openCAD } = await import("./cad.mjs");
        const drawing = await (await request(task.artifact_url)).json();
        status.hidden = true;
        content.classList.add("cad-mode");
        content.tabIndex = -1;
        openCAD(display, drawing, { keyword, insertHeaderControl });
      } else if (task.kind === "epub") {
        const { openEPUB } = await import("./epub.mjs");
        const book = await (await request(task.artifact_url)).json();
        openEPUB(display, book, { pageParam: params.get("page"), highlightText });
        content.classList.add("archive-mode");
        content.tabIndex = -1;
      } else if (task.kind === "audio" || task.kind === "video") {
        const { openMedia } = await import("./media.mjs");
        openMedia(display, task, { grant, headers });
        content.classList.add("media-mode");
      } else {
        await openNative(task);
      }
      status.hidden = true;
      notifyHost("ready", {
        id: task.id,
        name: task.name,
        format: task.format,
        kind: task.kind,
        mode: task.mode || "",
        totalPages: activeController?.totalPages || 1,
        permissions: {
          allowDownload: Boolean(downloadBtn && !downloadBtn.hidden),
          allowPrint: viewerPolicy.allowPrint,
          allowCopy: viewerPolicy.allowCopy,
        },
      });
      return;
    }
    status.textContent = task.status === "waiting" ? "正在排队…" : "正在处理文件…";
    await new Promise(resolve => setTimeout(resolve, 1000));
  }
}

function base64ToBlob(b64, mimeType) {
  const binary = atob(b64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return new Blob([bytes], { type: mimeType || "image/png" });
}

async function openImage(task, response) {
  const contentType = (response.headers.get("content-type") || "").toLowerCase();
  let pages;
  if (contentType.startsWith("application/json")) {
    document.querySelector("#download-btn")?.setAttribute("hidden", "");
    const payload = await response.json();
    if (!Array.isArray(payload?.pages) || payload.pages.length === 0) {
      throw new PreviewFailure("无法解析多页图像内容");
    }
    pages = payload.pages.map(page => () => base64ToBlob(page.data, page.mime));
  } else {
    const blob = await response.blob();
    pages = [() => blob];
  }

  document.querySelector("#image-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "image-controls";
  nav.className = "image-controls";
  nav.setAttribute("aria-label", "图片预览控制");

  const makeBtn = (label, title, onClick) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.textContent = label;
    if (title) {
      btn.title = title;
      btn.setAttribute("aria-label", title);
    }
    btn.addEventListener("click", onClick);
    return btn;
  };

  let pageIndex = 0;
  if (pages.length > 1) {
    const requested = Number(params.get("page") || 1);
    if (Number.isSafeInteger(requested)) {
      pageIndex = Math.min(pages.length - 1, Math.max(0, requested - 1));
    }
  }
  let zoom = 1;
  let fitMode = true;
  let rotation = 0;
  let flipX = 1;
  let flipY = 1;
  let activeURL = null;

  const stage = document.createElement("div");
  stage.className = "image-stage";
  const frame = document.createElement("div");
  frame.className = "image-frame";
  const img = document.createElement("img");
  img.alt = task.name;
  img.draggable = false;
  frame.append(img);
  stage.append(frame);
  display.classList.add("image-mode");
  display.replaceChildren(stage);

  const prevBtn = makeBtn("‹", "上一页", () => void loadPage(pageIndex - 1));
  const pageLabel = document.createElement("output");
  pageLabel.setAttribute("aria-live", "polite");
  const nextBtn = makeBtn("›", "下一页", () => void loadPage(pageIndex + 1));

  const zoomOutBtn = makeBtn("−", "缩小", () => setZoom(Math.max(0.1, zoom / 1.25)));
  const zoomLabel = document.createElement("output");
  zoomLabel.className = "zoom-label";
  const zoomInBtn = makeBtn("+", "放大", () => setZoom(Math.min(8, zoom * 1.25)));
  const fitBtn = makeBtn("适合", "适合窗口", () => {
    fitMode = true;
    applyTransform();
  });
  const actualBtn = makeBtn("1:1", "原始尺寸", () => setZoom(1));
  const rotateLeftBtn = makeBtn("左旋", "逆时针旋转 90°", () => {
    rotation = (rotation + 270) % 360;
    applyTransform();
  });
  const rotateRightBtn = makeBtn("右旋", "顺时针旋转 90°", () => {
    rotation = (rotation + 90) % 360;
    applyTransform();
  });
  const flipHBtn = makeBtn("水平镜像", "水平翻转", () => {
    flipX = -flipX;
    flipHBtn.setAttribute("aria-pressed", String(flipX < 0));
    applyTransform();
  });
  const flipVBtn = makeBtn("垂直镜像", "垂直翻转", () => {
    flipY = -flipY;
    flipVBtn.setAttribute("aria-pressed", String(flipY < 0));
    applyTransform();
  });
  const resetBtn = makeBtn("重置", "重置视图", () => {
    fitMode = true;
    zoom = 1;
    rotation = 0;
    flipX = 1;
    flipY = 1;
    flipHBtn.setAttribute("aria-pressed", "false");
    flipVBtn.setAttribute("aria-pressed", "false");
    applyTransform();
  });

  if (pages.length > 1) {
    nav.append(prevBtn, pageLabel, nextBtn);
  }
  nav.append(zoomOutBtn, zoomLabel, zoomInBtn, fitBtn, actualBtn, rotateLeftBtn, rotateRightBtn, flipHBtn, flipVBtn, resetBtn);
  insertHeaderControl(nav);

  function naturalSize() {
    const w = img.naturalWidth || 300;
    const h = img.naturalHeight || 300;
    return { w, h };
  }

  function computeFitZoom() {
    const { w, h } = naturalSize();
    const swapped = rotation % 180 !== 0;
    const baseW = swapped ? h : w;
    const baseH = swapped ? w : h;
    const availW = Math.max(120, content.clientWidth - 32);
    const availH = Math.max(120, content.clientHeight - 32);
    return Math.min(1, availW / baseW, availH / baseH);
  }

  function updatePannableState() {
    const pannable = content.scrollWidth > content.clientWidth + 2 || content.scrollHeight > content.clientHeight + 2;
    frame.classList.toggle("is-pannable", pannable);
  }

  function applyTransform() {
    if (fitMode) zoom = computeFitZoom();
    const { w, h } = naturalSize();
    const swapped = rotation % 180 !== 0;
    const drawW = Math.max(1, Math.round(w * zoom));
    const drawH = Math.max(1, Math.round(h * zoom));
    frame.style.width = `${swapped ? drawH : drawW}px`;
    frame.style.height = `${swapped ? drawW : drawH}px`;
    img.style.width = `${drawW}px`;
    img.style.height = `${drawH}px`;
    img.style.transform = `translate(-50%, -50%) rotate(${rotation}deg) scale(${flipX}, ${flipY})`;
    zoomLabel.textContent = `${Math.round(zoom * 100)}%`;
    zoomOutBtn.disabled = zoom <= 0.11;
    zoomInBtn.disabled = zoom >= 7.99;
    fitBtn.setAttribute("aria-pressed", String(fitMode));
    actualBtn.setAttribute("aria-pressed", String(!fitMode && Math.abs(zoom - 1) < 0.01));
    requestAnimationFrame(updatePannableState);
  }

  function setZoom(nextZoom) {
    fitMode = false;
    zoom = Math.min(8, Math.max(0.1, nextZoom));
    applyTransform();
  }

  // Smooth wheel zoom
  content.addEventListener("wheel", event => {
    event.preventDefault();
    const factor = event.deltaY < 0 ? 1.15 : 1 / 1.15;
    setZoom(zoom * factor);
  }, { passive: false });

  // Double-click toggles Fit <-> 1:1
  frame.addEventListener("dblclick", () => {
    if (fitMode) setZoom(1);
    else {
      fitMode = true;
      applyTransform();
    }
  });

  // Drag-to-pan when zoomed larger than viewport
  let panState = null;
  frame.addEventListener("pointerdown", event => {
    if (event.button !== 0 || !frame.classList.contains("is-pannable")) return;
    panState = {
      id: event.pointerId,
      startX: event.clientX,
      startY: event.clientY,
      scrollLeft: content.scrollLeft,
      scrollTop: content.scrollTop,
    };
    frame.classList.add("is-panning");
    frame.setPointerCapture(event.pointerId);
  });
  frame.addEventListener("pointermove", event => {
    if (!panState || event.pointerId !== panState.id) return;
    content.scrollLeft = panState.scrollLeft - (event.clientX - panState.startX);
    content.scrollTop = panState.scrollTop - (event.clientY - panState.startY);
  });
  const endPan = event => {
    if (!panState || event.pointerId !== panState.id) return;
    frame.classList.remove("is-panning");
    if (frame.hasPointerCapture(event.pointerId)) frame.releasePointerCapture(event.pointerId);
    panState = null;
  };
  frame.addEventListener("pointerup", endPan);
  frame.addEventListener("pointercancel", endPan);

  function revokeActiveURL() {
    if (activeURL) {
      URL.revokeObjectURL(activeURL);
      activeURL = null;
    }
  }

  async function loadPage(nextIndex) {
    if (nextIndex < 0 || nextIndex >= pages.length) return;
    pageIndex = nextIndex;
    const blob = pages[pageIndex]();
    const url = URL.createObjectURL(blob);
    img.src = url;
    try {
      await img.decode();
    } catch (error) {
      URL.revokeObjectURL(url);
      throw error;
    }
    revokeActiveURL();
    activeURL = url;
    if (pages.length > 1) {
      pageLabel.textContent = `${pageIndex + 1} / ${pages.length}`;
      prevBtn.disabled = pageIndex === 0;
      nextBtn.disabled = pageIndex === pages.length - 1;
    }
    applyTransform();
  }

  window.addEventListener("pagehide", revokeActiveURL, { once: true });
  new ResizeObserver(() => {
    if (fitMode) applyTransform();
    else updatePannableState();
  }).observe(content);
  document.addEventListener("keydown", event => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (event.key === "+" || event.key === "=") setZoom(zoom * 1.25);
    else if (event.key === "-") setZoom(zoom / 1.25);
    else if (event.key === "0") resetBtn.click();
    else if (event.key === "r" || event.key === "R") rotateRightBtn.click();
    else if (pages.length > 1 && event.key === "ArrowLeft") void loadPage(pageIndex - 1);
    else if (pages.length > 1 && event.key === "ArrowRight") void loadPage(pageIndex + 1);
  });

  await loadPage(pageIndex);
}

async function openNative(task) {
  const response = await request(task.artifact_url);
  if (task.kind === "image") {
    await openImage(task, response);
    return;
  }
  const raw = await response.text();
  let wrapLines = false;
  let searchMarks = [];
  let activeMarkIndex = -1;
  let currentTextRoot = null;
  let activeCopyText = raw;

  document.querySelector("#text-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "text-controls";
  nav.className = "text-controls";
  nav.setAttribute("aria-label", "文本与代码控制");

  // Search box inside text toolbar
  const searchGroup = document.createElement("div");
  searchGroup.className = "inline-search-group";
  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.className = "inline-search-input";
  searchInput.placeholder = "查找文本…";
  searchInput.setAttribute("aria-label", "在文本中查找");
  const searchCount = document.createElement("span");
  searchCount.className = "viewer-search-count";
  const prevHitBtn = document.createElement("button");
  prevHitBtn.type = "button";
  prevHitBtn.className = "viewer-search-btn";
  prevHitBtn.textContent = "↑";
  prevHitBtn.title = "上一个匹配 (Shift+Enter)";
  prevHitBtn.disabled = true;
  const nextHitBtn = document.createElement("button");
  nextHitBtn.type = "button";
  nextHitBtn.className = "viewer-search-btn";
  nextHitBtn.textContent = "↓";
  nextHitBtn.title = "下一个匹配 (Enter)";
  nextHitBtn.disabled = true;
  searchGroup.append(searchInput, searchCount, prevHitBtn, nextHitBtn);

  function focusMark(idx) {
    if (searchMarks.length === 0) return;
    if (activeMarkIndex >= 0 && searchMarks[activeMarkIndex]) {
      searchMarks[activeMarkIndex].classList.remove("search-active");
    }
    activeMarkIndex = ((idx % searchMarks.length) + searchMarks.length) % searchMarks.length;
    const target = searchMarks[activeMarkIndex];
    target.classList.add("search-active");
    target.scrollIntoView({ block: "center", inline: "nearest" });
    searchCount.textContent = `${activeMarkIndex + 1} / ${searchMarks.length}`;
  }

  function applyTextSearch(scrollToFirst = false) {
    if (!currentTextRoot) return;
    clearHighlights(currentTextRoot);
    searchMarks = [];
    activeMarkIndex = -1;
    const query = searchInput.value.trim();
    if (!query) {
      if (keyword) highlightText(currentTextRoot, keyword);
      searchCount.textContent = "";
      prevHitBtn.disabled = true;
      nextHitBtn.disabled = true;
      return;
    }
    searchMarks = highlightText(currentTextRoot, query, { caseInsensitive: true });
    if (searchMarks.length === 0) {
      searchCount.textContent = "无匹配";
      prevHitBtn.disabled = true;
      nextHitBtn.disabled = true;
      return;
    }
    prevHitBtn.disabled = false;
    nextHitBtn.disabled = false;
    if (scrollToFirst) {
      focusMark(0);
    } else {
      activeMarkIndex = 0;
      searchMarks[0].classList.add("search-active");
      searchCount.textContent = `1 / ${searchMarks.length}`;
    }
  }

  searchInput.addEventListener("input", () => applyTextSearch(true));
  searchInput.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchMarks.length > 0) focusMark(activeMarkIndex + (event.shiftKey ? -1 : 1));
    } else if (event.key === "Escape") {
      event.preventDefault();
      searchInput.value = "";
      applyTextSearch(false);
      searchInput.blur();
    }
  });
  prevHitBtn.addEventListener("click", () => focusMark(activeMarkIndex - 1));
  nextHitBtn.addEventListener("click", () => focusMark(activeMarkIndex + 1));

  document.addEventListener("keydown", event => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "f") {
      event.preventDefault();
      searchInput.focus();
      searchInput.select();
    }
  });

  // Wrap lines toggle (for code/plain views)
  const wrapBtn = document.createElement("button");
  wrapBtn.type = "button";
  wrapBtn.className = "view-toggle";
  wrapBtn.textContent = "自动换行";
  wrapBtn.setAttribute("aria-pressed", "false");
  wrapBtn.addEventListener("click", () => {
    wrapLines = !wrapLines;
    wrapBtn.setAttribute("aria-pressed", String(wrapLines));
    const viewer = display.querySelector(".code-viewer");
    if (viewer) viewer.classList.toggle("is-wrapped", wrapLines);
  });

  // Copy full text button (hidden when allowCopy is false)
  const copyBtn = document.createElement("button");
  copyBtn.type = "button";
  copyBtn.textContent = "复制全文";
  if (!viewerPolicy.allowCopy) copyBtn.hidden = true;
  let copyTimer = 0;
  copyBtn.addEventListener("click", async () => {
    if (!viewerPolicy.allowCopy) return;
    try {
      await copyText(activeCopyText);
      copyBtn.textContent = "已复制";
    } catch {
      copyBtn.textContent = "复制失败";
    }
    clearTimeout(copyTimer);
    copyTimer = setTimeout(() => { copyBtn.textContent = "复制全文"; }, 1800);
  });

  activeController = {
    totalPages: 1,
    getPage: () => 1,
    search: query => {
      searchInput.value = String(query ?? "");
      applyTextSearch(true);
    },
  };

  function showPlainText(text) {
    activeCopyText = text;
    const pre = document.createElement("pre");
    pre.textContent = text;
    currentTextRoot = pre;
    wrapBtn.hidden = true;
    display.replaceChildren(pre);
    applyTextSearch(false);
  }

  function mountModeButtons(modes, onChange) {
    const buttons = modes.map(({ id: modeId, label }, index) => {
      const button = document.createElement("button");
      button.type = "button";
      button.className = "view-toggle";
      button.textContent = label;
      button.setAttribute("aria-pressed", String(index === 0));
      button.addEventListener("click", () => {
        buttons.forEach((item, itemIndex) => item.setAttribute("aria-pressed", String(itemIndex === index)));
        onChange(modeId);
      });
      return button;
    });
    nav.replaceChildren(...buttons, wrapBtn, copyBtn, searchGroup);
    insertHeaderControl(nav);
  }

  if (task.format === "md") {
    const { renderMarkdown } = await import("./markdown.mjs");
    const showRendered = () => {
      activeCopyText = raw;
      const article = renderMarkdown(raw);
      currentTextRoot = article;
      wrapBtn.hidden = true;
      display.replaceChildren(article);
      applyTextSearch(false);
    };
    mountModeButtons(
      [{ id: "rendered", label: "渲染视图" }, { id: "source", label: "源码" }],
      mode => (mode === "rendered" ? showRendered() : showPlainText(raw)),
    );
    showRendered();
    return;
  }

  const { isCodeFormat, canHighlightCode, renderCodeView } = await import("./code.mjs");
  const showCode = (text, format) => {
    activeCopyText = text;
    if (!canHighlightCode(text)) {
      showPlainText(text);
      return;
    }
    const { root, body } = renderCodeView(text, format);
    if (wrapLines) root.classList.add("is-wrapped");
    currentTextRoot = body;
    wrapBtn.hidden = false;
    display.replaceChildren(root);
    applyTextSearch(false);
  };

  if (task.format === "json" && raw.length <= 2 * 1024 * 1024) {
    try {
      const formatted = JSON.stringify(JSON.parse(raw), null, 2);
      if (formatted && formatted !== raw) {
        mountModeButtons(
          [{ id: "formatted", label: "格式化" }, { id: "raw", label: "原文" }],
          mode => (mode === "formatted" ? showCode(formatted, "json") : showPlainText(raw)),
        );
        showCode(formatted, "json");
        return;
      }
    } catch {
      // Fall back to plain/code view for JSONC, JSONL, or partial JSON files.
    }
  }
  if (isCodeFormat(task.format) && canHighlightCode(raw)) {
    mountModeButtons(
      [{ id: "highlighted", label: "高亮视图" }, { id: "plain", label: "纯文本" }],
      mode => (mode === "highlighted" ? showCode(raw, task.format) : showPlainText(raw)),
    );
    showCode(raw, task.format);
    return;
  }

  nav.replaceChildren(copyBtn, searchGroup);
  insertHeaderControl(nav);
  showPlainText(raw);
}

start().catch(showError);
