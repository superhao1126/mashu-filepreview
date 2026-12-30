import { previewErrors } from "./preview-errors.mjs";
import { createBlobURLStore, renderRichNodes } from "./rich-dom.mjs";

function formatSize(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "-";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10240 ? 1 : 0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function formatDate(iso, raw) {
  if (iso) {
    const d = new Date(iso);
    if (!Number.isNaN(d.getTime())) {
      return d.toLocaleString("zh-CN", { hour12: false });
    }
  }
  return raw || "";
}

export function openEmail(container, doc, options) {
  const { task, headers, keyword, watermark, highlightText } = options;
  const blobStore = createBlobURLStore();
  const hasHTML = Array.isArray(doc?.html_body) && doc.html_body.length > 0;
  const hasText = Boolean(doc?.text_body && doc.text_body.trim() !== "");
  const attachments = Array.isArray(doc?.attachments) ? doc.attachments : [];

  let activeMode = hasHTML ? "html" : "text";
  let activeAttID = "";
  let attController = null;
  const attCache = new Map();

  // Mount view mode toggle when both HTML and plain text bodies exist.
  document.querySelector("#email-controls")?.remove();
  if (hasHTML && hasText) {
    const nav = document.createElement("nav");
    nav.id = "email-controls";
    nav.className = "text-controls";
    nav.setAttribute("aria-label", "邮件视图切换");
    const modes = [
      { id: "html", label: "富文本" },
      { id: "text", label: "纯文本" },
    ];
    const buttons = modes.map(({ id, label }) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "view-toggle";
      btn.textContent = label;
      btn.setAttribute("aria-pressed", String(id === activeMode));
      btn.addEventListener("click", () => {
        activeMode = id;
        buttons.forEach((b, idx) => b.setAttribute("aria-pressed", String(modes[idx].id === activeMode)));
        renderBody();
      });
      nav.append(btn);
      return btn;
    });
    document.querySelector("header").append(nav);
  }

  const shell = document.createElement("div");
  shell.className = "email-shell";

  const mainCol = document.createElement("article");
  mainCol.className = "email-card";

  // Header metadata
  const headerBox = document.createElement("div");
  headerBox.className = "email-header";

  const titleRow = document.createElement("div");
  titleRow.className = "email-title-row";
  const fmtBadge = document.createElement("span");
  fmtBadge.className = "email-format-badge";
  fmtBadge.textContent = String(doc?.format || task.format || "EML").toUpperCase();
  const subject = document.createElement("h2");
  subject.className = "email-subject";
  subject.textContent = doc?.subject || "(无主题)";
  titleRow.append(fmtBadge, subject);
  headerBox.append(titleRow);

  const metaList = document.createElement("dl");
  metaList.className = "email-meta";
  const addMeta = (label, value) => {
    if (!value) return;
    const dt = document.createElement("dt");
    dt.textContent = label;
    const dd = document.createElement("dd");
    dd.textContent = value;
    metaList.append(dt, dd);
  };
  addMeta("发件人", doc?.from);
  addMeta("收件人", Array.isArray(doc?.to) ? doc.to.join("；") : "");
  addMeta("抄送", Array.isArray(doc?.cc) ? doc.cc.join("；") : "");
  addMeta("密送", Array.isArray(doc?.bcc) ? doc.bcc.join("；") : "");
  addMeta("回复至", doc?.reply_to);
  addMeta("时间", formatDate(doc?.date, doc?.date_raw));
  headerBox.append(metaList);

  if (doc?.blocked_external_images > 0) {
    const notice = document.createElement("p");
    notice.className = "email-privacy-note";
    notice.textContent = `出于安全与隐私防护，已自动拦截 ${doc.blocked_external_images} 张外部远程图片。`;
    headerBox.append(notice);
  }

  mainCol.append(headerBox);

  // Attachment chips bar
  const attButtons = new Map();
  if (attachments.length > 0) {
    const attSection = document.createElement("section");
    attSection.className = "email-attachments";
    attSection.setAttribute("aria-label", "邮件附件");

    const attTitle = document.createElement("div");
    attTitle.className = "email-attachments-title";
    attTitle.textContent = `附件（${attachments.length}）`;
    const attList = document.createElement("div");
    attList.className = "email-attachment-list";

    for (const att of attachments) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "email-att-chip" + (att.previewable ? " is-previewable" : " is-unsupported");
      btn.title = att.previewable
        ? `点击在线预览 ${att.name}`
        : `${att.name}（暂不支持在线预览）`;

      const nameEl = document.createElement("span");
      nameEl.className = "email-att-name";
      nameEl.textContent = att.name;

      const sizeEl = document.createElement("span");
      sizeEl.className = "email-att-meta";
      sizeEl.textContent = att.previewable ? formatSize(att.size) : `${formatSize(att.size)} · 不可预览`;

      btn.append(nameEl, sizeEl);
      btn.addEventListener("click", () => {
        if (!att.previewable) {
          showAttachmentNotice(att, "该附件格式暂不支持在线预览或为空文件。");
          return;
        }
        void openAttachment(att);
      });
      attButtons.set(att.id, btn);
      attList.append(btn);
    }

    attSection.append(attTitle, attList);
    mainCol.append(attSection);
  }

  // Message body
  const bodyBox = document.createElement("div");
  bodyBox.className = "email-body";
  mainCol.append(bodyBox);

  // Attachment preview drawer/panel (shown when user clicks an attachment)
  const attPane = document.createElement("section");
  attPane.className = "email-att-pane";
  attPane.hidden = true;

  const attPaneHeader = document.createElement("div");
  attPaneHeader.className = "archive-pane-header";
  const attPaneTitle = document.createElement("div");
  attPaneTitle.className = "archive-pane-title";
  const attPaneName = document.createElement("div");
  attPaneName.className = "archive-pane-path";
  const attPaneMeta = document.createElement("div");
  attPaneMeta.className = "archive-pane-meta";
  attPaneTitle.append(attPaneName, attPaneMeta);

  const attActions = document.createElement("div");
  attActions.className = "email-att-actions";
  const attOpenNew = document.createElement("a");
  attOpenNew.className = "archive-open-link";
  attOpenNew.target = "_blank";
  attOpenNew.rel = "noopener noreferrer";
  attOpenNew.textContent = "在新窗口打开";
  attOpenNew.hidden = true;
  const attClose = document.createElement("button");
  attClose.type = "button";
  attClose.className = "archive-mini-btn";
  attClose.textContent = "关闭附件";
  attClose.addEventListener("click", () => {
    attController?.abort();
    activeAttID = "";
    attPane.hidden = true;
    shell.classList.remove("has-attachment-preview");
    updateAttSelection();
  });
  attActions.append(attOpenNew, attClose);
  attPaneHeader.append(attPaneTitle, attActions);

  const attPaneBody = document.createElement("div");
  attPaneBody.className = "archive-pane-body";
  attPane.append(attPaneHeader, attPaneBody);

  shell.append(mainCol, attPane);
  container.replaceChildren(shell);

  function updateAttSelection() {
    for (const [id, btn] of attButtons) {
      btn.classList.toggle("is-selected", id === activeAttID);
    }
  }

  function showAttachmentNotice(att, message, isError = false) {
    activeAttID = att.id;
    updateAttSelection();
    attPaneName.textContent = att.name;
    attPaneMeta.textContent = formatSize(att.size);
    attOpenNew.hidden = true;
    attPane.hidden = false;
    shell.classList.add("has-attachment-preview");

    const box = document.createElement("div");
    box.className = isError ? "archive-placeholder is-error" : "archive-placeholder";
    const h = document.createElement("h2");
    h.textContent = att.name;
    const p = document.createElement("p");
    p.textContent = message;
    box.append(h, p);
    attPaneBody.replaceChildren(box);
  }

  function mountAttachmentFrame(att, previewURL) {
    const frameURL = new URL(previewURL, location.origin);
    if (keyword) frameURL.searchParams.set("highlightall", keyword);
    const iframe = document.createElement("iframe");
    iframe.className = "archive-frame";
    iframe.title = att.name;
    iframe.referrerPolicy = "no-referrer";
    iframe.src = frameURL.href;
    attPaneBody.replaceChildren(iframe);

    const newTabURL = new URL(previewURL, location.origin);
    if (keyword) newTabURL.searchParams.set("highlightall", keyword);
    attOpenNew.href = newTabURL.href;
    attOpenNew.hidden = false;
  }

  async function openAttachment(att) {
    activeAttID = att.id;
    updateAttSelection();
    attPaneName.textContent = att.name;
    attPaneMeta.textContent = `${String(att.format || "").toUpperCase()} · ${formatSize(att.size)}`;
    attOpenNew.hidden = true;
    attPane.hidden = false;
    shell.classList.add("has-attachment-preview");

    attController?.abort();
    const cached = attCache.get(att.id);
    if (cached && (!cached.expiresAt || cached.expiresAt > Date.now() + 15_000)) {
      mountAttachmentFrame(att, cached.previewURL);
      return;
    }

    const controller = new AbortController();
    attController = controller;
    showAttachmentNotice(att, "正在安全提取并准备附件预览…");

    try {
      const response = await fetch(`/api/v1/previews/${encodeURIComponent(task.id)}/entries/preview`, {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json" },
        body: JSON.stringify({ path: att.id }),
        credentials: "omit",
        signal: controller.signal,
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok || !result.preview_url) {
        const msg = previewErrors[result.error] || `附件预览失败（HTTP ${response.status}）`;
        showAttachmentNotice(att, msg, true);
        return;
      }
      attCache.set(att.id, {
        previewURL: result.preview_url,
        expiresAt: result.expires_at ? Date.parse(result.expires_at) : 0,
      });
      if (attController === controller && activeAttID === att.id) {
        mountAttachmentFrame(att, result.preview_url);
      }
    } catch {
      if (controller.signal.aborted) return;
      showAttachmentNotice(att, "无法连接预览服务，请稍后重试。", true);
    } finally {
      if (attController === controller) attController = null;
    }
  }

  function renderBody() {
    if (activeMode === "html" && hasHTML) {
      const wrap = document.createElement("div");
      wrap.className = "email-html-body rich-content";
      wrap.append(renderRichNodes(doc.html_body, doc.images, blobStore));
      if (typeof highlightText === "function") highlightText(wrap);
      bodyBox.replaceChildren(wrap);
      return;
    }
    if (hasText) {
      const pre = document.createElement("pre");
      pre.className = "email-plain-body";
      pre.textContent = doc.text_body;
      if (typeof highlightText === "function") highlightText(pre);
      bodyBox.replaceChildren(pre);
      return;
    }
    const empty = document.createElement("p");
    empty.className = "email-empty-body";
    empty.textContent = "（此邮件无正文内容）";
    bodyBox.replaceChildren(empty);
  }

  renderBody();
}
