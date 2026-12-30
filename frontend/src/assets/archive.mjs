import { previewErrors } from "./preview-errors.mjs";

const kindLabels = {
  pdf: "文档",
  spreadsheet: "表格",
  image: "图片",
  text: "文本",
  archive: "压缩包",
  ofd: "OFD",
  email: "邮件",
  mindmap: "导图",
  diagram: "图表",
  cad: "CAD",
  epub: "电子书",
  audio: "音频",
  video: "视频",
};

const reasonMessages = {
  unsupported_format: "暂不支持在线预览此文件格式。",
  empty_file: "该文件为空（0 字节），无可预览内容。",
  too_large: "该文件体积超过单文件预览大小上限。",
  nesting_limit: "已达到压缩包最大嵌套预览深度，无法继续展开。",
  symlink: "出于安全防护，不支持预览符号链接或硬链接条目。",
};

function formatBytes(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "-";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10240 ? 1 : 0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function formatTime(iso) {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString("zh-CN", { hour12: false });
}

function collectAllFiles(nodes, out = []) {
  for (const node of nodes || []) {
    if (node.dir) collectAllFiles(node.children, out);
    else out.push(node);
  }
  return out;
}

function collectAllDirs(nodes, out = []) {
  for (const node of nodes || []) {
    if (node.dir) {
      out.push(node.path);
      collectAllDirs(node.children, out);
    }
  }
  return out;
}

function filterTree(nodes, query, previewableOnly) {
  const result = [];
  for (const node of nodes || []) {
    if (node.dir) {
      const dirMatched = query !== "" && (
        node.name.toLowerCase().includes(query) ||
        node.path.toLowerCase().includes(query)
      );
      const children = filterTree(node.children, dirMatched ? "" : query, previewableOnly);
      if (children.length > 0 || (dirMatched && !previewableOnly)) {
        result.push({ ...node, children });
      }
      continue;
    }
    if (previewableOnly && !node.previewable) continue;
    if (query === "" ||
      node.name.toLowerCase().includes(query) ||
      node.path.toLowerCase().includes(query)) {
      result.push(node);
    }
  }
  return result;
}

function countVisibleFiles(nodes) {
  let count = 0;
  for (const node of nodes || []) {
    if (node.dir) count += countVisibleFiles(node.children);
    else count++;
  }
  return count;
}

export function openArchive(container, tree, options) {
  const { task, headers, keyword, insertHeaderControl } = options;
  const rootEntries = Array.isArray(tree?.entries) ? tree.entries : [];
  const allFiles = collectAllFiles(rootEntries);
  const allDirPaths = collectAllDirs(rootEntries);
  const previewableCount = allFiles.filter(item => item.previewable).length;
  const mobileMedia = window.matchMedia("(max-width: 768px)");
  const isMobileViewport = () => mobileMedia.matches;

  const expanded = new Set();
  for (const node of rootEntries) {
    if (node.dir) expanded.add(node.path);
  }

  let searchQuery = "";
  let previewableOnly = false;
  let selectedPath = "";
  let sidebarCollapsed = false;
  let activeController = null;
  const childCache = new Map();

  // Mount header toggle control so users can hide/show the directory tree sidebar.
  document.querySelector("#archive-controls")?.remove();
  const headerNav = document.createElement("nav");
  headerNav.id = "archive-controls";
  headerNav.className = "archive-controls";
  headerNav.setAttribute("aria-label", "压缩包视图控制");
  const toggleSidebarBtn = document.createElement("button");
  toggleSidebarBtn.type = "button";
  toggleSidebarBtn.className = "view-toggle";
  headerNav.append(toggleSidebarBtn);
  if (typeof insertHeaderControl === "function") {
    insertHeaderControl(headerNav);
  } else {
    document.querySelector("header").append(headerNav);
  }

  const root = document.createElement("div");
  root.className = "archive-view";

  const sidebarBackdrop = document.createElement("div");
  sidebarBackdrop.className = "archive-sidebar-backdrop";
  sidebarBackdrop.hidden = true;

  // Sidebar
  const sidebar = document.createElement("aside");
  sidebar.className = "archive-sidebar";
  sidebar.setAttribute("aria-label", "压缩包目录树");

  const summary = document.createElement("div");
  summary.className = "archive-summary";
  const summaryMain = document.createElement("div");
  summaryMain.className = "archive-summary-main";
  const formatBadge = document.createElement("span");
  formatBadge.className = "archive-format-badge";
  formatBadge.textContent = String(tree?.format || task.format || "archive").toUpperCase();

  const statsText = document.createElement("span");
  statsText.className = "archive-stats";
  const dirCount = Number(tree?.total_dirs || 0);
  const fileCount = Number(tree?.total_files || allFiles.length);
  const totalSize = Number(tree?.total_size || 0);
  const archiveSize = Number(tree?.archive_size || 0);
  statsText.textContent = `${fileCount} 个文件` +
    (dirCount > 0 ? ` · ${dirCount} 个目录` : "") +
    ` · 解压 ${formatBytes(totalSize)}` +
    (archiveSize > 0 ? `（原包 ${formatBytes(archiveSize)}）` : "");

  summaryMain.append(formatBadge, statsText);
  if (Number(tree?.depth) > 0) {
    const depthBadge = document.createElement("span");
    depthBadge.className = "archive-depth-badge";
    depthBadge.textContent = `第 ${tree.depth} 层嵌套`;
    summaryMain.append(depthBadge);
  }

  const closeSidebarBtn = document.createElement("button");
  closeSidebarBtn.type = "button";
  closeSidebarBtn.className = "archive-sidebar-close";
  closeSidebarBtn.textContent = "×";
  closeSidebarBtn.title = "关闭目录";
  closeSidebarBtn.setAttribute("aria-label", "关闭目录");

  summary.append(summaryMain, closeSidebarBtn);

  const toolbar = document.createElement("div");
  toolbar.className = "archive-toolbar";

  const searchWrap = document.createElement("div");
  searchWrap.className = "archive-search-wrap";
  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.className = "archive-search";
  searchInput.placeholder = "搜索文件名或路径…";
  searchInput.setAttribute("aria-label", "搜索压缩包内文件");
  searchWrap.append(searchInput);

  const filterRow = document.createElement("div");
  filterRow.className = "archive-filter-row";

  const filterLabel = document.createElement("label");
  filterLabel.className = "archive-filter-check";
  const filterCheckbox = document.createElement("input");
  filterCheckbox.type = "checkbox";
  filterLabel.append(filterCheckbox, document.createTextNode(`仅看可预览（${previewableCount}）`));

  const treeActions = document.createElement("div");
  treeActions.className = "archive-tree-actions";
  const expandAllBtn = document.createElement("button");
  expandAllBtn.type = "button";
  expandAllBtn.className = "archive-mini-btn";
  expandAllBtn.textContent = "展开";
  const collapseAllBtn = document.createElement("button");
  collapseAllBtn.type = "button";
  collapseAllBtn.className = "archive-mini-btn";
  collapseAllBtn.textContent = "收起";
  if (allDirPaths.length === 0) {
    expandAllBtn.hidden = true;
    collapseAllBtn.hidden = true;
  }
  treeActions.append(expandAllBtn, collapseAllBtn);
  filterRow.append(filterLabel, treeActions);
  toolbar.append(searchWrap, filterRow);

  const treeRegion = document.createElement("div");
  treeRegion.className = "archive-tree";
  treeRegion.setAttribute("role", "tree");

  sidebar.append(summary, toolbar, treeRegion);

  // Right preview pane
  const pane = document.createElement("section");
  pane.className = "archive-pane";
  pane.setAttribute("aria-label", "子文件预览区域");

  const paneHeader = document.createElement("div");
  paneHeader.className = "archive-pane-header";
  paneHeader.hidden = true;

  const panePath = document.createElement("div");
  panePath.className = "archive-pane-path";
  const paneMeta = document.createElement("div");
  paneMeta.className = "archive-pane-meta";
  const paneTitleWrap = document.createElement("div");
  paneTitleWrap.className = "archive-pane-title";
  paneTitleWrap.append(panePath, paneMeta);

  const openNewTab = document.createElement("a");
  openNewTab.className = "archive-open-link";
  openNewTab.target = "_blank";
  openNewTab.rel = "noopener noreferrer";
  openNewTab.textContent = "在新窗口打开";
  openNewTab.hidden = true;

  paneHeader.append(paneTitleWrap, openNewTab);

  const paneBody = document.createElement("div");
  paneBody.className = "archive-pane-body";

  pane.append(paneHeader, paneBody);
  root.append(sidebarBackdrop, sidebar, pane);
  container.replaceChildren(root);

  function syncSidebarUI() {
    const mobile = isMobileViewport();
    const isOpen = !sidebarCollapsed;
    root.classList.toggle("sidebar-collapsed", sidebarCollapsed);
    sidebarBackdrop.hidden = !(mobile && isOpen);
    toggleSidebarBtn.textContent = mobile
      ? (isOpen ? "收起目录" : `目录 (${fileCount})`)
      : (isOpen ? "隐藏目录" : "显示目录");
    toggleSidebarBtn.setAttribute("aria-pressed", String(isOpen));
  }

  function setSidebarCollapsed(collapsed) {
    sidebarCollapsed = collapsed;
    syncSidebarUI();
  }

  toggleSidebarBtn.addEventListener("click", () => {
    setSidebarCollapsed(!sidebarCollapsed);
  });
  closeSidebarBtn.addEventListener("click", () => {
    setSidebarCollapsed(true);
  });
  sidebarBackdrop.addEventListener("click", () => {
    setSidebarCollapsed(true);
  });
  mobileMedia.addEventListener("change", () => {
    if (isMobileViewport() && selectedPath) {
      sidebarCollapsed = true;
    }
    syncSidebarUI();
  });

  function showPaneNotice(title, detail, isError = false, action = null) {
    const box = document.createElement("div");
    box.className = isError ? "archive-placeholder is-error" : "archive-placeholder";
    const heading = document.createElement("h2");
    heading.textContent = title;
    const desc = document.createElement("p");
    desc.textContent = detail;
    box.append(heading, desc);
    if (action) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "archive-placeholder-btn";
      btn.textContent = action.label;
      btn.addEventListener("click", action.onClick);
      box.append(btn);
    }
    paneBody.replaceChildren(box);
  }

  function showDefaultEmptyPane() {
    paneHeader.hidden = true;
    openNewTab.hidden = true;
    if (fileCount === 0) {
      showPaneNotice("空压缩包", "此压缩包内没有文件条目。");
      return;
    }
    if (previewableCount === 0) {
      showPaneNotice("无可在线预览的文件", `压缩包共包含 ${fileCount} 个文件，但均不属于当前支持在线预览的格式或超出限制。`);
      return;
    }
    showPaneNotice(
      "请选择要预览的文件",
      `目录共有 ${fileCount} 个文件，其中 ${previewableCount} 个支持在线预览。`,
      false,
      {
        label: "打开文件目录",
        onClick: () => setSidebarCollapsed(false),
      },
    );
  }

  function buildChildURL(basePreviewURL) {
    const url = new URL(basePreviewURL, location.origin);
    if (keyword) url.searchParams.set("highlightall", keyword);
    return url.href;
  }

  function updatePaneHeader(node) {
    panePath.textContent = node.path;
    panePath.title = node.path;
    const parts = [];
    if (node.format) parts.push(node.format.toUpperCase());
    parts.push(`大小 ${formatBytes(node.size)}`);
    if (typeof node.compressed_size === "number") {
      parts.push(`压缩后 ${formatBytes(node.compressed_size)}`);
    }
    const mod = formatTime(node.modified_at);
    if (mod) parts.push(mod);
    paneMeta.textContent = parts.join(" · ");
    paneHeader.hidden = false;
  }

  function mountChildFrame(node, previewURL) {
    const childHref = buildChildURL(previewURL);
    const iframe = document.createElement("iframe");
    iframe.className = "archive-frame";
    iframe.title = node.name;
    iframe.referrerPolicy = "no-referrer";
    iframe.src = childHref;
    paneBody.replaceChildren(iframe);

    openNewTab.href = childHref;
    openNewTab.hidden = false;
  }

  async function selectFile(node) {
    selectedPath = node.path;
    renderTree();
    updatePaneHeader(node);
    openNewTab.hidden = true;
    if (isMobileViewport()) {
      setSidebarCollapsed(true);
    }

    activeController?.abort();
    activeController = null;

    if (!node.previewable) {
      const reason = reasonMessages[node.reason] || "该条目暂不支持在线预览。";
      showPaneNotice(node.name, reason);
      return;
    }

    const cached = childCache.get(node.path);
    if (cached && (!cached.expiresAt || cached.expiresAt > Date.now() + 15_000)) {
      mountChildFrame(node, cached.previewURL);
      return;
    }

    const controller = new AbortController();
    activeController = controller;
    showPaneNotice("正在提取子文件…", `正在安全解析 ${node.name}，请稍候…`);

    try {
      const response = await fetch(`/api/v1/previews/${encodeURIComponent(task.id)}/entries/preview`, {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json" },
        body: JSON.stringify({ path: node.path }),
        credentials: "omit",
        signal: controller.signal,
      });
      if (response.status === 401 || response.status === 404) {
        const errBody = await response.json().catch(() => ({}));
        if (errBody.error === "archive_entry_not_found") {
          showPaneNotice("未找到该文件", previewErrors.archive_entry_not_found, true);
          return;
        }
        showPaneNotice("预览链接已过期", "请从业务系统重新打开压缩包预览。", true);
        return;
      }
      const result = await response.json().catch(() => ({}));
      if (!response.ok) {
        const msg = previewErrors[result.error] || `子文件预览请求失败（HTTP ${response.status}）`;
        showPaneNotice("无法预览此子文件", msg, true);
        return;
      }
      if (!result.preview_url) {
        showPaneNotice("无法预览此子文件", "服务未返回有效的子文件预览地址。", true);
        return;
      }
      const expiresAt = result.expires_at ? Date.parse(result.expires_at) : 0;
      childCache.set(node.path, { previewURL: result.preview_url, expiresAt });
      if (activeController === controller && selectedPath === node.path) {
        mountChildFrame(node, result.preview_url);
      }
    } catch (err) {
      if (controller.signal.aborted) return;
      showPaneNotice("提取子文件失败", "无法连接预览服务，请检查网络后重试。", true);
    } finally {
      if (activeController === controller) activeController = null;
    }
  }

  function renderNodes(nodes, depth, containerEl, forceExpand) {
    for (const node of nodes) {
      if (node.dir) {
        const isOpen = forceExpand || expanded.has(node.path);
        const item = document.createElement("div");
        item.className = "archive-tree-item";
        item.setAttribute("role", "treeitem");
        item.setAttribute("aria-expanded", String(isOpen));

        const row = document.createElement("button");
        row.type = "button";
        row.className = "archive-row archive-dir";
        row.style.paddingLeft = `${0.65 + depth * 1.05}rem`;

        const chevron = document.createElement("span");
        chevron.className = "archive-chevron";
        chevron.setAttribute("aria-hidden", "true");
        chevron.textContent = isOpen ? "▾" : "▸";

        const icon = document.createElement("span");
        icon.className = "archive-node-tag is-dir";
        icon.textContent = "目录";

        const name = document.createElement("span");
        name.className = "archive-node-name";
        name.textContent = node.name;
        name.title = node.path;

        const count = document.createElement("span");
        count.className = "archive-node-meta";
        count.textContent = `${(node.children || []).length} 项`;

        row.append(chevron, icon, name, count);
        row.addEventListener("click", () => {
          if (expanded.has(node.path)) expanded.delete(node.path);
          else expanded.add(node.path);
          renderTree();
        });
        item.append(row);

        if (isOpen && Array.isArray(node.children) && node.children.length > 0) {
          const group = document.createElement("div");
          group.className = "archive-children";
          group.setAttribute("role", "group");
          renderNodes(node.children, depth + 1, group, forceExpand);
          item.append(group);
        }
        containerEl.append(item);
        continue;
      }

      const item = document.createElement("div");
      item.className = "archive-tree-item";
      item.setAttribute("role", "treeitem");

      const row = document.createElement("button");
      row.type = "button";
      row.className = "archive-row archive-file" +
        (node.previewable ? " is-previewable" : " is-unsupported") +
        (selectedPath === node.path ? " is-selected" : "");
      row.style.paddingLeft = `${0.65 + depth * 1.05}rem`;
      if (selectedPath === node.path) {
        row.setAttribute("aria-current", "true");
      }

      const spacer = document.createElement("span");
      spacer.className = "archive-chevron";
      spacer.setAttribute("aria-hidden", "true");

      const badge = document.createElement("span");
      badge.className = "archive-node-tag" + (node.previewable ? ` is-${node.kind || "file"}` : " is-muted");
      badge.textContent = node.previewable
        ? (kindLabels[node.kind] || String(node.format || "文件").toUpperCase())
        : "不可预览";

      const name = document.createElement("span");
      name.className = "archive-node-name";
      name.textContent = node.name;
      name.title = node.path;

      const meta = document.createElement("span");
      meta.className = "archive-node-meta";
      meta.textContent = formatBytes(node.size);
      if (typeof node.compressed_size === "number") {
        meta.title = `原始大小 ${formatBytes(node.size)}，压缩后 ${formatBytes(node.compressed_size)}`;
      }

      row.append(spacer, badge, name, meta);
      row.addEventListener("click", () => {
        void selectFile(node);
      });
      item.append(row);
      containerEl.append(item);
    }
  }

  function renderTree() {
    const query = searchQuery.trim().toLowerCase();
    const filtered = (query !== "" || previewableOnly)
      ? filterTree(rootEntries, query, previewableOnly)
      : rootEntries;
    const forceExpand = query !== "" || previewableOnly;

    const fragment = document.createDocumentFragment();
    if (query !== "" || previewableOnly) {
      const hint = document.createElement("div");
      hint.className = "archive-filter-status";
      hint.textContent = `匹配 ${countVisibleFiles(filtered)} 个文件`;
      fragment.append(hint);
    }
    if (filtered.length === 0) {
      const empty = document.createElement("p");
      empty.className = "archive-empty-tree";
      empty.textContent = query !== "" || previewableOnly ? "没有匹配的文件。" : "压缩包为空。";
      fragment.append(empty);
    } else {
      renderNodes(filtered, 0, fragment, forceExpand);
    }
    treeRegion.replaceChildren(fragment);
  }

  searchInput.addEventListener("input", () => {
    searchQuery = searchInput.value;
    renderTree();
  });
  filterCheckbox.addEventListener("change", () => {
    previewableOnly = filterCheckbox.checked;
    renderTree();
  });
  expandAllBtn.addEventListener("click", () => {
    for (const p of allDirPaths) expanded.add(p);
    renderTree();
  });
  collapseAllBtn.addEventListener("click", () => {
    expanded.clear();
    renderTree();
  });

  renderTree();
  if (allFiles.length === 1 && allFiles[0].previewable) {
    setSidebarCollapsed(isMobileViewport());
    void selectFile(allFiles[0]);
  } else {
    setSidebarCollapsed(false);
    showDefaultEmptyPane();
  }
}
