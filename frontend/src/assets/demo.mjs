const THEME_KEY = "mashu-demo-theme";

const state = {
  samples: [],
  activeCategory: "全部",
  activeSampleId: "",
  maxUploadMiB: 10,
  frameTheme: "light",
};

const themeBtn = document.querySelector("#demo-theme-toggle");
const sampleTabs = document.querySelector("#sample-tabs");
const sampleGrid = document.querySelector("#sample-grid");
const uploadLimitHint = document.querySelector("#upload-limit-hint");
const dropzone = document.querySelector("#dropzone");
const fileInput = document.querySelector("#file-input");
const feedbackEl = document.querySelector("#demo-feedback");

const optMode = document.querySelector("#opt-mode");
const optWmEnabled = document.querySelector("#opt-wm-enabled");
const optWmText = document.querySelector("#opt-wm-text");
const optWmColor = document.querySelector("#opt-wm-color");
const optAllowDownload = document.querySelector("#opt-allow-download");
const optAllowPrint = document.querySelector("#opt-allow-print");
const optAllowCopy = document.querySelector("#opt-allow-copy");
const btnApplyPolicy = document.querySelector("#btn-apply-policy");

const btnPmTheme = document.querySelector("#btn-pm-theme");
const btnPmPage2 = document.querySelector("#btn-pm-page2");
const btnPmState = document.querySelector("#btn-pm-state");
const btnOpenTab = document.querySelector("#btn-open-tab");
const pmBar = document.querySelector("#pm-bar");
const pmStatus = document.querySelector("#pm-status");
const stageEmpty = document.querySelector("#stage-empty");
const demoFrame = document.querySelector("#demo-frame");
const stageSection = document.querySelector("#stage-section");

const DEMO_ERRORS = {
  demo_rate_limited: "请求过于频繁，请稍后再试",
  upload_too_large: "文件体积超出在线演示大小限制",
  unsupported_format: "暂不支持此文件格式",
  empty_file: "不能上传空文件",
  queue_full: "当前演示排队人数较多，请稍后重试",
  uploads_busy: "服务器繁忙，请稍后再试",
  sample_not_found: "未找到该演示样本",
  invalid_embed_request: "水印或权限参数无效",
};

function applyPageTheme(theme) {
  const next = theme === "dark" ? "dark" : "light";
  document.documentElement.dataset.theme = next;
  state.frameTheme = next;
  if (themeBtn) {
    themeBtn.textContent = next === "dark" ? "☾" : "☀";
  }
  try { localStorage.setItem(THEME_KEY, next); } catch { /* ignore */ }
  sendFrameCommand("setTheme", { theme: next });
}

(function initTheme() {
  let saved = "light";
  try {
    const stored = localStorage.getItem(THEME_KEY);
    if (stored === "dark" || stored === "light") saved = stored;
    else if (window.matchMedia?.("(prefers-color-scheme: dark)").matches) saved = "dark";
  } catch { /* ignore */ }
  applyPageTheme(saved);
  themeBtn?.addEventListener("click", () => {
    const curr = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
    applyPageTheme(curr);
  });
})();

function showFeedback(message, kind = "info") {
  if (!feedbackEl) return;
  feedbackEl.textContent = message;
  feedbackEl.className = "feedback" + (kind === "error" ? " is-error" : kind === "ok" ? " is-ok" : "");
  feedbackEl.hidden = !message;
}

function normalizeWatermarkInput(raw) {
  return String(raw || "").replaceAll("\\n", "\n").trim();
}

function currentPolicyPayload() {
  const watermarkEnabled = Boolean(optWmEnabled?.checked);
  const watermark = watermarkEnabled ? normalizeWatermarkInput(optWmText?.value) : "";
  const payload = {
    officePreviewType: optMode?.value || "",
    watermark,
    allowDownload: Boolean(optAllowDownload?.checked),
    allowPrint: Boolean(optAllowPrint?.checked),
    allowCopy: Boolean(optAllowCopy?.checked),
  };
  if (watermark) {
    payload.watermarkStyle = {
      opacity: 0.16,
      angle: -24,
      fontSize: 15,
      color: optWmColor?.value || "#1e293b",
    };
  }
  return payload;
}

function sendFrameCommand(action, payload = {}) {
  if (!demoFrame || demoFrame.hidden || !demoFrame.contentWindow) return;
  demoFrame.contentWindow.postMessage({ target: "file-preview", action, payload }, location.origin);
}

window.addEventListener("message", event => {
  if (event.origin !== location.origin) return;
  const msg = event.data;
  if (!msg || typeof msg !== "object" || msg.source !== "file-preview") return;
  if (pmBar) pmBar.hidden = false;
  const p = msg.payload || {};
  switch (msg.event) {
    case "ready":
      pmStatus.textContent = `ready · ${p.name || ""} (${p.kind || ""}${p.totalPages ? `, 共 ${p.totalPages} 页` : ""})`;
      if (document.documentElement.dataset.theme === "dark") {
        sendFrameCommand("setTheme", { theme: "dark" });
      }
      break;
    case "pageChange":
      pmStatus.textContent = `pageChange · 第 ${p.page} / ${p.totalPages} 页`;
      break;
    case "modeChange":
      pmStatus.textContent = `modeChange · ${p.fromMode || "默认"} → ${p.toMode || ""}`;
      break;
    case "state":
      pmStatus.textContent = `state · 主题=${p.theme || "light"}, 页码=${p.page}/${p.totalPages}, 下载=${p.permissions?.allowDownload ? "允许" : "禁止"}, 复制=${p.permissions?.allowCopy ? "允许" : "禁止"}`;
      break;
    case "error":
      pmStatus.textContent = `error · ${p.code || "failed"}${p.unlockable ? "（等待用户输入密码解锁）" : ""}`;
      break;
    default:
      pmStatus.textContent = `${msg.event} · ${JSON.stringify(p)}`;
  }
});

function openInStage(previewUrl, label) {
  if (!demoFrame || !stageEmpty) return;
  stageEmpty.hidden = true;
  demoFrame.hidden = false;
  demoFrame.src = previewUrl;
  if (btnOpenTab) {
    btnOpenTab.href = previewUrl;
    btnOpenTab.hidden = false;
  }
  if (pmBar) {
    pmBar.hidden = false;
    pmStatus.textContent = `已加载「${label}」，等待预览页初始化…`;
  }
  stageSection?.scrollIntoView({ behavior: "smooth", block: "nearest" });
}

function renderSampleTabs() {
  if (!sampleTabs) return;
  const categories = ["全部", ...new Set(state.samples.map(s => s.category).filter(Boolean))];
  sampleTabs.replaceChildren();
  for (const cat of categories) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "tab-btn";
    btn.setAttribute("role", "tab");
    btn.setAttribute("aria-selected", String(cat === state.activeCategory));
    btn.textContent = cat;
    btn.addEventListener("click", () => {
      state.activeCategory = cat;
      renderSampleTabs();
      renderSamples();
    });
    sampleTabs.append(btn);
  }
}

function renderSamples() {
  if (!sampleGrid) return;
  const list = state.activeCategory === "全部"
    ? state.samples
    : state.samples.filter(s => s.category === state.activeCategory);
  sampleGrid.replaceChildren();
  if (list.length === 0) {
    const p = document.createElement("p");
    p.className = "empty-note";
    p.textContent = "暂未配置官方示例文件，可直接拖入本地文件体验在线预览。";
    sampleGrid.append(p);
    return;
  }
  for (const item of list) {
    const card = document.createElement("button");
    card.type = "button";
    card.className = "sample-card" + (item.id === state.activeSampleId ? " is-active" : "");
    card.dataset.sampleId = item.id;

    const top = document.createElement("div");
    top.className = "sample-top";

    const fmt = document.createElement("span");
    fmt.className = "format-pill";
    fmt.textContent = item.format || "file";
    top.append(fmt);

    if (item.badge) {
      const badge = document.createElement("span");
      badge.className = "sample-badge";
      badge.textContent = item.badge;
      top.append(badge);
    }

    const title = document.createElement("div");
    title.className = "sample-title";
    title.textContent = item.title || item.name;

    card.append(top, title);

    if (item.description) {
      const desc = document.createElement("div");
      desc.className = "sample-desc";
      desc.textContent = item.description;
      card.append(desc);
    }
    if (item.password_hint) {
      const pw = document.createElement("span");
      pw.className = "sample-pw";
      pw.textContent = `体验密码: ${item.password_hint}`;
      card.append(pw);
    }

    card.addEventListener("click", () => { void loadSamplePreview(item); });
    sampleGrid.append(card);
  }
}

async function loadSamplePreview(sample) {
  state.activeSampleId = sample.id;
  renderSamples();
  showFeedback(`正在准备示例「${sample.title || sample.name}」…`);
  try {
    const res = await fetch(`/demo/api/samples/${encodeURIComponent(sample.id)}/preview`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(currentPolicyPayload()),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok || !data.preview_url) {
      const msg = res.status === 429
        ? `操作过于频繁，请 ${data.retry_after || 60} 秒后再试`
        : (DEMO_ERRORS[data.error] || `示例加载失败（HTTP ${res.status}）`);
      showFeedback(msg, "error");
      return;
    }
    const hint = sample.password_hint ? `（弹窗体验密码：${sample.password_hint}）` : "";
    showFeedback(`已打开示例「${sample.title || sample.name}」${hint}`, "ok");
    openInStage(data.preview_url, sample.title || sample.name);
  } catch {
    showFeedback("网络异常，请稍后重试", "error");
  }
}

async function uploadDemoFile(file) {
  if (!file) return;
  const maxBytes = state.maxUploadMiB * 1024 * 1024;
  if (file.size > maxBytes) {
    showFeedback(`文件「${file.name}」超过演示大小限制（最大 ${state.maxUploadMiB} MiB）`, "error");
    return;
  }
  state.activeSampleId = "";
  renderSamples();
  showFeedback(`正在上传并解析「${file.name}」…`);

  const policy = currentPolicyPayload();
  const fd = new FormData();
  fd.append("file", file, file.name);
  if (policy.officePreviewType) fd.append("officePreviewType", policy.officePreviewType);
  if (policy.watermark) {
    fd.append("watermark", policy.watermark);
    if (policy.watermarkStyle) {
      fd.append("watermarkColor", policy.watermarkStyle.color);
      fd.append("watermarkOpacity", String(policy.watermarkStyle.opacity));
      fd.append("watermarkAngle", String(policy.watermarkStyle.angle));
      fd.append("watermarkFontSize", String(policy.watermarkStyle.fontSize));
    }
  }
  fd.append("allowDownload", String(policy.allowDownload));
  fd.append("allowPrint", String(policy.allowPrint));
  fd.append("allowCopy", String(policy.allowCopy));

  try {
    const res = await fetch("/demo/api/upload", { method: "POST", body: fd });
    const data = await res.json().catch(() => ({}));
    if (!res.ok || !data.preview_url) {
      const msg = res.status === 429
        ? `上传频率已达演示上限，请 ${data.retry_after || 60} 秒后再试`
        : (DEMO_ERRORS[data.error] || `上传失败（HTTP ${res.status}）`);
      showFeedback(msg, "error");
      return;
    }
    const quota = Number.isInteger(data.remaining_day)
      ? ` · 今日剩余上传次数 ${data.remaining_day}`
      : "";
    showFeedback(`已生成临时预览「${file.name}」${quota}`, "ok");
    openInStage(data.preview_url, file.name);
  } catch {
    showFeedback("网络异常，上传失败，请稍后重试", "error");
  } finally {
    if (fileInput) fileInput.value = "";
  }
}

dropzone?.addEventListener("click", () => fileInput?.click());
dropzone?.addEventListener("keydown", event => {
  if (event.key === "Enter" || event.key === " ") {
    event.preventDefault();
    fileInput?.click();
  }
});
fileInput?.addEventListener("change", () => {
  const file = fileInput.files?.[0];
  if (file) void uploadDemoFile(file);
});
dropzone?.addEventListener("dragover", event => {
  event.preventDefault();
  dropzone.classList.add("is-dragging");
});
dropzone?.addEventListener("dragleave", () => dropzone.classList.remove("is-dragging"));
dropzone?.addEventListener("drop", event => {
  event.preventDefault();
  dropzone.classList.remove("is-dragging");
  const file = event.dataTransfer?.files?.[0];
  if (file) void uploadDemoFile(file);
});

btnApplyPolicy?.addEventListener("click", () => {
  const current = state.samples.find(s => s.id === state.activeSampleId);
  if (current) {
    void loadSamplePreview(current);
  } else {
    showFeedback("已更新策略，点击任意示例或重新拖入文件即可按新策略生效");
  }
});

btnPmTheme?.addEventListener("click", () => {
  state.frameTheme = state.frameTheme === "dark" ? "light" : "dark";
  sendFrameCommand("setTheme", { theme: state.frameTheme });
});
btnPmPage2?.addEventListener("click", () => sendFrameCommand("jumpToPage", { page: 2 }));
btnPmState?.addEventListener("click", () => sendFrameCommand("getState"));

async function boot() {
  try {
    const res = await fetch("/demo/api/samples");
    const data = await res.json();
    state.samples = Array.isArray(data.samples) ? data.samples : [];
    if (Number.isInteger(data.max_upload_mib) && data.max_upload_mib > 0) {
      state.maxUploadMiB = data.max_upload_mib;
    }
    if (uploadLimitHint && data.limits) {
      uploadLimitHint.textContent = `单文件 ≤ ${state.maxUploadMiB} MiB · 每分钟限 ${data.limits.upload_per_minute} 次 / 每日 ${data.limits.upload_per_day} 次 · 仅本人短链可见，自动叠加演示水印并定期清理`;
    }
    renderSampleTabs();
    renderSamples();
  } catch {
    if (sampleGrid) {
      sampleGrid.textContent = "加载演示样本失败，请刷新页面重试。";
    }
  }
}

void boot();
