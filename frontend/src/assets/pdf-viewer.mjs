import { createPDFAnnotator } from "./pdf-annotator.mjs";

function isTypingTarget(target) {
  if (!target || !(target instanceof Element)) return false;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
}

export async function openPDFViewer(url, { content, display, status, headers, params, initialKeyword, highlightText, onPageChange, allowCopy = true, fileName = "" }) {
  const { getDocument, GlobalWorkerOptions, TextLayer } = await import("/pdfjs/build/pdf.min.mjs");
  const root = new URL("/pdfjs/", location.origin);
  GlobalWorkerOptions.workerSrc = new URL("build/pdf.worker.min.mjs", root).href;
  const pdf = await getDocument({
    url,
    httpHeaders: headers,
    cMapUrl: new URL("cmaps/", root).href,
    cMapPacked: true,
    standardFontDataUrl: new URL("standard_fonts/", root).href,
    wasmUrl: new URL("wasm/", root).href,
    iccUrl: new URL("iccs/", root).href,
    isEvalSupported: false,
    // Prefer on-demand HTTP Range chunks over full-file streaming so large
    // PDFs do not saturate low-bandwidth links before page 1 renders.
    // Keep 64 KiB chunks so scattered page-tree lookups in non-linearized PDFs
    // do not over-fetch adjacent large image streams.
    disableStream: true,
    disableAutoFetch: true,
    rangeChunkSize: 65536,
    // A password prompt is outside this viewer's supported formats.
    password: "",
  }).promise;

  const controls = document.querySelector("#controls");
  const sidebarToggle = document.querySelector("#sidebar-toggle");
  const previous = document.querySelector("#previous");
  const next = document.querySelector("#next");
  const pageInput = document.querySelector("#page-input");
  const pageNumber = document.querySelector("#page-number");
  const zoomOut = document.querySelector("#zoom-out");
  const zoomLevel = document.querySelector("#zoom-level");
  const zoomSelectWrap = document.querySelector("#zoom-select-wrap");
  const zoomSelect = document.querySelector("#zoom-select");
  const zoomIn = document.querySelector("#zoom-in");
  const fit = document.querySelector("#fit");
  const fitPageBtn = document.querySelector("#fit-page");
  const rotateBtn = document.querySelector("#rotate-btn");
  const searchToggle = document.querySelector("#search-toggle");
  const handToggle = document.querySelector("#hand-toggle");
  const annoTools = document.querySelector("#pdf-anno-tools");
  const annoHighlightBtn = document.querySelector("#anno-highlight");
  const annoTextBtn = document.querySelector("#anno-text");
  const annoDrawBtn = document.querySelector("#anno-draw");
  const annoImageBtn = document.querySelector("#anno-image");
  const moreWrap = document.querySelector("#pdf-more-wrap");
  const moreBtn = document.querySelector("#pdf-more-btn");
  const moreMenu = document.querySelector("#pdf-more-menu");

  sidebarToggle.hidden = false;
  searchToggle.hidden = false;
  if (zoomSelectWrap && zoomSelect) {
    zoomSelectWrap.hidden = false;
    zoomLevel.hidden = true;
    fit.hidden = true;
    if (fitPageBtn) fitPageBtn.hidden = true;
  } else {
    zoomLevel.hidden = false;
    fit.hidden = false;
    if (fitPageBtn) fitPageBtn.hidden = false;
  }
  if (moreWrap && moreBtn && moreMenu) {
    moreWrap.hidden = false;
    rotateBtn.hidden = true;
  } else {
    rotateBtn.hidden = false;
  }
  if (handToggle) handToggle.hidden = false;
  if (annoTools) annoTools.hidden = false;

  // Build split shell: collapsible sidebar (outline + thumbnails) + scrollable stage + floating search bar.
  const shell = document.createElement("div");
  shell.className = "pdf-shell sidebar-collapsed";

  const sidebar = document.createElement("aside");
  sidebar.className = "pdf-sidebar";
  sidebar.setAttribute("aria-label", "文档导航");

  const tabBar = document.createElement("div");
  tabBar.className = "pdf-sidebar-tabs";
  tabBar.setAttribute("role", "tablist");

  const outlineTabBtn = document.createElement("button");
  outlineTabBtn.type = "button";
  outlineTabBtn.className = "pdf-sidebar-tab";
  outlineTabBtn.setAttribute("role", "tab");
  outlineTabBtn.textContent = "目录";

  const thumbTabBtn = document.createElement("button");
  thumbTabBtn.type = "button";
  thumbTabBtn.className = "pdf-sidebar-tab";
  thumbTabBtn.setAttribute("role", "tab");
  thumbTabBtn.textContent = "缩略图";

  const sidebarCloseBtn = document.createElement("button");
  sidebarCloseBtn.type = "button";
  sidebarCloseBtn.className = "pdf-sidebar-close";
  sidebarCloseBtn.setAttribute("aria-label", "关闭侧栏");
  sidebarCloseBtn.title = "关闭";
  sidebarCloseBtn.textContent = "×";

  tabBar.append(outlineTabBtn, thumbTabBtn, sidebarCloseBtn);

  const outlinePane = document.createElement("div");
  outlinePane.className = "pdf-outline-pane";
  outlinePane.setAttribute("role", "tabpanel");

  const thumbPane = document.createElement("div");
  thumbPane.className = "pdf-thumb-pane";
  thumbPane.setAttribute("role", "tabpanel");
  thumbPane.hidden = true;

  sidebar.append(tabBar, outlinePane, thumbPane);

  const sidebarBackdrop = document.createElement("div");
  sidebarBackdrop.className = "pdf-sidebar-backdrop";
  sidebarBackdrop.setAttribute("aria-hidden", "true");

  const stageWrap = document.createElement("div");
  stageWrap.className = "pdf-stage-wrap";

  // Floating in-document search bar.
  const searchBar = document.createElement("div");
  searchBar.id = "pdf-search-bar";
  searchBar.className = "viewer-search-bar";
  searchBar.hidden = true;

  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.className = "viewer-search-input";
  searchInput.placeholder = "在文档中查找…";
  searchInput.setAttribute("aria-label", "在文档中查找");
  if (initialKeyword) searchInput.value = initialKeyword;

  const searchStatus = document.createElement("span");
  searchStatus.className = "viewer-search-count";
  searchStatus.setAttribute("aria-live", "polite");

  const searchPrevBtn = document.createElement("button");
  searchPrevBtn.type = "button";
  searchPrevBtn.className = "viewer-search-btn";
  searchPrevBtn.textContent = "↑";
  searchPrevBtn.title = "上一个匹配 (Shift+Enter)";
  searchPrevBtn.disabled = true;

  const searchNextBtn = document.createElement("button");
  searchNextBtn.type = "button";
  searchNextBtn.className = "viewer-search-btn";
  searchNextBtn.textContent = "↓";
  searchNextBtn.title = "下一个匹配 (Enter)";
  searchNextBtn.disabled = true;

  const searchCloseBtn = document.createElement("button");
  searchCloseBtn.type = "button";
  searchCloseBtn.className = "viewer-search-btn";
  searchCloseBtn.textContent = "×";
  searchCloseBtn.title = "关闭搜索 (Esc)";

  searchBar.append(searchInput, searchStatus, searchPrevBtn, searchNextBtn, searchCloseBtn);

  const stage = document.createElement("div");
  stage.className = "pdf-stage";
  stage.tabIndex = 0;

  const pagesContainer = document.createElement("div");
  pagesContainer.className = "pdf-pages";
  stage.append(pagesContainer);
  stageWrap.append(searchBar, stage);
  shell.append(sidebarBackdrop, sidebar, stageWrap);

  content.classList.add("pdf-mode");
  display.replaceChildren(shell);

  const firstPage = await pdf.getPage(1);
  const firstNatural = firstPage.getViewport({ scale: 1 });
  const rendered = new Map();
  let activePage = 0;
  let zoom = 1;
  let fitMode = "width"; // "width" | "page" | "custom"
  let rotation = 0;
  let spreadMode = "single"; // "single" | "double"
  let handMode = allowCopy === false;
  let stageWidth = stage.clientWidth;
  let stageHeight = stage.clientHeight;
  let frame = 0;
  let painting = false;
  let navigation;
  let sidebarOpen = false;
  let activeSidebarTab = "outline";

  // Annotation overlay controller (Highlight / Text / Ink Draw / Local Image).
  const annoButtons = {
    highlight: annoHighlightBtn,
    text: annoTextBtn,
    draw: annoDrawBtn,
    image: annoImageBtn,
  };
  const annotator = createPDFAnnotator({
    stageWrap,
    anchorButtons: annoButtons,
    getRotation: () => rotation,
    getActivePage: () => activePage,
    onToolChange: tool => {
      for (const [key, btn] of Object.entries(annoButtons)) {
        if (btn) btn.setAttribute("aria-pressed", String(tool === key));
      }
      if (tool && moreMenu && !moreMenu.hidden) setMoreMenuOpen(false);
      stage.classList.toggle("is-annotating", Boolean(tool));
      syncHandUI();
    },
  });

  // Search state
  let activeQuery = initialKeyword || "";
  let searchMatches = []; // [{ pageIndex, occurrence }]
  let activeMatchIndex = -1;
  let searchRunID = 0;
  const pageTextCache = new Map();

  function effectiveNatural(slot) {
    const swapped = rotation % 180 !== 0;
    return swapped
      ? { width: slot.baseNatural.height, height: slot.baseNatural.width }
      : { width: slot.baseNatural.width, height: slot.baseNatural.height };
  }

  function isDoubleSpreadActive() {
    return spreadMode === "double" && stageWidth >= 560;
  }

  function sizePage(slot) {
    const pad = getComputedStyle(stage);
    const sidePadding = parseFloat(pad.paddingLeft) + parseFloat(pad.paddingRight);
    const vertPadding = parseFloat(pad.paddingTop) + parseFloat(pad.paddingBottom);
    const nat = effectiveNatural(slot);
    const availW = Math.max(120, stageWidth - sidePadding);
    const availH = Math.max(120, stageHeight - vertPadding);
    const colW = isDoubleSpreadActive() ? Math.max(120, (availW - 14) / 2) : availW;
    const fitWidthScale = Math.min(colW / nat.width, 1.5);
    if (fitMode === "page") {
      const fitPageScale = Math.min(colW / nat.width, availH / nat.height, 2);
      slot.scale = Math.max(0.25, fitPageScale);
    } else if (fitMode === "width") {
      slot.scale = fitWidthScale;
    } else {
      slot.scale = fitWidthScale * zoom;
    }
    slot.sheet.style.width = `${nat.width * slot.scale}px`;
    slot.sheet.style.height = `${nat.height * slot.scale}px`;
    slot.sheet.style.setProperty("--total-scale-factor", slot.scale);
  }

  const stack = document.createDocumentFragment();
  const pages = Array.from({ length: pdf.numPages }, (_, index) => {
    const sheet = document.createElement("div");
    sheet.className = "sheet";
    sheet.dataset.loadingLabel = `正在加载第 ${index + 1} 页…`;
    const slot = { sheet, baseNatural: firstNatural, scale: 1 };
    sizePage(slot);
    stack.append(sheet);
    return slot;
  });
  pagesContainer.replaceChildren(stack);
  status.hidden = true;

  function pageAt(y) {
    let first = 0;
    let last = pages.length - 1;
    while (first < last) {
      const middle = Math.ceil((first + last) / 2);
      if (pages[middle].sheet.offsetTop <= y) first = middle;
      else last = middle - 1;
    }
    return first;
  }

  function firstPageAt(y) {
    let idx = pageAt(y);
    while (idx > 0 && pages[idx - 1].sheet.offsetTop === pages[idx].sheet.offsetTop) {
      idx--;
    }
    return idx;
  }

  function lastPageAt(y) {
    let idx = pageAt(y);
    while (idx + 1 < pages.length && pages[idx + 1].sheet.offsetTop === pages[idx].sheet.offsetTop) {
      idx++;
    }
    return idx;
  }

  function preservePosition(change) {
    const top = stage.scrollTop;
    const offset = top - pagesContainer.offsetTop;
    const sheet = pages[firstPageAt(offset)].sheet;
    const progress = sheet.offsetHeight > 0 ? (offset - sheet.offsetTop) / sheet.offsetHeight : 0;
    change();
    if (top > 0) {
      stage.scrollTop = pagesContainer.offsetTop + sheet.offsetTop + progress * sheet.offsetHeight;
    }
    if (navigation?.top === top) navigation.top = stage.scrollTop;
  }

  function updateZoomUI() {
    let pct;
    if (fitMode === "width") pct = 100;
    else if (fitMode === "page") {
      const nat = effectiveNatural(pages[activePage]);
      const baseScale = Math.min(Math.max(120, stageWidth - 24) / nat.width, 1.5);
      pct = Math.round((pages[activePage].scale / baseScale) * 100);
    } else {
      pct = Math.round(zoom * 100);
    }
    const clampedPct = Math.max(10, pct);
    zoomLevel.textContent = `${clampedPct}%`;
    zoomOut.disabled = fitMode === "custom" && zoom <= 0.5;
    zoomIn.disabled = fitMode === "custom" && zoom >= 3;
    fit.setAttribute("aria-pressed", String(fitMode === "width"));
    if (fitPageBtn) fitPageBtn.setAttribute("aria-pressed", String(fitMode === "page"));

    if (zoomSelect) {
      const existingCustom = zoomSelect.querySelector("option[data-custom='true']");
      if (fitMode === "width") {
        if (existingCustom) existingCustom.remove();
        zoomSelect.value = "fit-width";
      } else if (fitMode === "page") {
        if (existingCustom) existingCustom.remove();
        zoomSelect.value = "fit-page";
      } else {
        const presetValues = ["0.5", "0.75", "1", "1.25", "1.5", "2"];
        const matched = presetValues.find(v => Math.abs(Number(v) - zoom) < 0.01);
        if (matched) {
          if (existingCustom) existingCustom.remove();
          zoomSelect.value = matched;
        } else {
          const opt = existingCustom || document.createElement("option");
          opt.dataset.custom = "true";
          opt.value = "custom";
          opt.textContent = `${clampedPct}%`;
          if (!existingCustom) zoomSelect.append(opt);
          zoomSelect.value = "custom";
        }
      }
    }
  }

  function syncHandUI() {
    const active = handMode && !annotator.getTool();
    stage.classList.toggle("hand-mode", active);
    if (!active) stage.classList.remove("is-dragging");
    if (handToggle) handToggle.setAttribute("aria-pressed", String(handMode));
    if (moreMenu) {
      moreMenu.querySelector('[data-pdf-action="tool-select"]')?.setAttribute("aria-checked", String(!handMode));
      moreMenu.querySelector('[data-pdf-action="tool-hand"]')?.setAttribute("aria-checked", String(handMode));
    }
  }

  function syncSpreadUI() {
    pagesContainer.classList.toggle("pdf-pages-double", isDoubleSpreadActive());
    if (moreMenu) {
      moreMenu.querySelector('[data-pdf-action="spread-single"]')?.setAttribute("aria-checked", String(spreadMode === "single"));
      moreMenu.querySelector('[data-pdf-action="spread-double"]')?.setAttribute("aria-checked", String(spreadMode === "double"));
    }
  }

  // Thumbnail cards tracking
  const thumbCards = [];
  function syncActiveThumbnail(index) {
    thumbCards.forEach((card, cardIdx) => {
      const isCurrent = cardIdx === index;
      card.classList.toggle("is-active", isCurrent);
      card.setAttribute("aria-current", isCurrent ? "page" : "false");
    });
    if (sidebarOpen && activeSidebarTab === "thumbs" && thumbCards[index]) {
      thumbCards[index].scrollIntoView({ block: "nearest" });
    }
  }

  let lastNotifiedPage = -1;
  function updatePageNumber(index) {
    activePage = index;
    previous.disabled = index === 0;
    next.disabled = index === pages.length - 1;
    if (pageInput && document.activeElement !== pageInput) {
      pageInput.value = String(index + 1);
    }
    const label = pageInput ? `/ ${pages.length}` : `${index + 1} / ${pages.length}`;
    if (pageNumber.textContent !== label) pageNumber.textContent = label;
    if (lastNotifiedPage !== index + 1) {
      lastNotifiedPage = index + 1;
      onPageChange?.(index + 1, pages.length);
    }
    syncActiveThumbnail(index);
    annotator.refreshControls();
  }

  function clearPage(index, job) {
    rendered.delete(index);
    annotator.detachPage(index);
    job.task?.cancel();
    job.textLayer?.cancel();
    pages[index].sheet.replaceChildren();
  }

  function activeOccurrenceForPage(pageIndex) {
    if (activeMatchIndex < 0 || activeMatchIndex >= searchMatches.length) return -1;
    const match = searchMatches[activeMatchIndex];
    return match.pageIndex === pageIndex ? match.occurrence : -1;
  }

  function applyHighlightToOverlay(overlay, pageIndex) {
    // Remove previous marks before re-highlighting.
    const existingMarks = overlay.querySelectorAll("mark");
    for (const mark of existingMarks) {
      mark.replaceWith(document.createTextNode(mark.textContent || ""));
    }
    if (existingMarks.length > 0) overlay.normalize();
    if (!activeQuery) return;
    const marks = highlightText(overlay, activeQuery, { caseInsensitive: !searchBar.hidden });
    const targetOcc = activeOccurrenceForPage(pageIndex);
    if (targetOcc >= 0 && marks && marks[targetOcc]) {
      marks[targetOcc].classList.add("search-active");
      marks[targetOcc].scrollIntoView({ block: "center", inline: "nearest" });
    }
  }

  async function paintPage(index) {
    const slot = pages[index];
    const job = {};
    painting = true;
    rendered.set(index, job);
    try {
      const page = index === 0 ? firstPage : await pdf.getPage(index + 1);
      if (rendered.get(index) !== job) return;
      const baseNatural = page.getViewport({ scale: 1 });
      if (baseNatural.width !== slot.baseNatural.width || baseNatural.height !== slot.baseNatural.height) {
        preservePosition(() => {
          slot.baseNatural = baseNatural;
          sizePage(slot);
        });
      }
      const pageRotation = (page.rotate + rotation) % 360;
      const viewport = page.getViewport({ scale: slot.scale, rotation: pageRotation });
      const density = Math.min(
        devicePixelRatio || 1,
        3,
        8192 / Math.max(1, viewport.width),
        8192 / Math.max(1, viewport.height),
        Math.sqrt(16_000_000 / Math.max(1, viewport.width * viewport.height)),
      );
      const canvas = document.createElement("canvas");
      canvas.setAttribute("aria-label", `第 ${index + 1} 页`);
      canvas.width = Math.max(1, Math.floor(viewport.width * density));
      canvas.height = Math.max(1, Math.floor(viewport.height * density));
      const overlay = document.createElement("div");
      overlay.className = "textLayer";
      job.task = page.render({ canvas, viewport, transform: [density, 0, 0, density, 0, 0] });
      job.textLayer = new TextLayer({ textContentSource: page.streamTextContent(), container: overlay, viewport });
      await Promise.all([job.task.promise, job.textLayer.render()]);
      if (rendered.get(index) === job) {
        job.overlay = overlay;
        applyHighlightToOverlay(overlay, index);
        const annoLayer = annotator.attachToPage(index, slot);
        slot.sheet.replaceChildren(canvas, overlay, annoLayer);
      }
    } catch {
      if (rendered.get(index) === job) {
        job.task?.cancel();
        job.textLayer?.cancel();
        const message = document.createElement("p");
        message.className = "page-error";
        message.setAttribute("role", "status");
        message.textContent = `第 ${index + 1} 页无法显示`;
        slot.sheet.replaceChildren(message);
      }
    } finally {
      job.task = job.textLayer = null;
      painting = false;
      schedule();
    }
  }

  function update() {
    frame = 0;
    const scrollTop = stage.scrollTop;
    const top = scrollTop - pagesContainer.offsetTop;
    const first = firstPageAt(top);
    const last = lastPageAt(top + stage.clientHeight - 1);
    const maxScroll = stage.scrollHeight - stage.clientHeight;
    if (navigation?.top !== scrollTop) navigation = undefined;
    const focus = firstPageAt(top + Math.min(80, stage.clientHeight / 5));
    const current = scrollTop <= 1 ? 0 : maxScroll - scrollTop <= 1 ? last : focus;
    updatePageNumber(navigation?.index ?? current);

    const padCount = isDoubleSpreadActive() ? 2 : 1;
    const start = Math.max(0, first - padCount);
    const end = Math.min(pages.length - 1, last + padCount);
    for (const [index, job] of rendered) {
      if (index < start || index > end) clearPage(index, job);
    }
    if (painting) return;
    for (const [from, to] of [[activePage, activePage], [first, last], [start, end]]) {
      for (let index = Math.max(start, from); index <= Math.min(end, to); index++) {
        if (!rendered.has(index)) {
          void paintPage(index);
          return;
        }
      }
    }
  }

  function schedule() {
    if (!frame) frame = requestAnimationFrame(update);
  }

  function goToPage(index) {
    if (index < 0 || index >= pages.length) return;
    stage.scrollTop = pagesContainer.offsetTop + pages[index].sheet.offsetTop;
    navigation = { index, top: stage.scrollTop };
    updatePageNumber(index);
    schedule();
  }

  function resizePages() {
    syncSpreadUI();
    preservePosition(() => pages.forEach(sizePage));
    for (const [index, job] of rendered) clearPage(index, job);
    updateZoomUI();
    schedule();
  }

  function setCustomZoom(nextZoom) {
    fitMode = "custom";
    zoom = Math.min(3, Math.max(0.5, nextZoom));
    resizePages();
  }

  function setFitMode(nextMode) {
    fitMode = nextMode;
    if (nextMode === "width") zoom = 1;
    resizePages();
  }

  function rotateClockwise() {
    rotation = (rotation + 90) % 360;
    resizePages();
  }

  function rotateCounterClockwise() {
    rotation = (rotation + 270) % 360;
    resizePages();
  }

  function setSpreadMode(nextMode) {
    spreadMode = nextMode === "double" ? "double" : "single";
    resizePages();
  }

  function setHandMode(enabled) {
    handMode = Boolean(enabled);
    if (handMode && annotator.getTool()) {
      annotator.setTool(null);
    }
    syncHandUI();
  }

  // Sidebar tabs & toggle
  function setSidebarTab(tab) {
    activeSidebarTab = tab;
    const isOutline = tab === "outline";
    outlineTabBtn.setAttribute("aria-selected", String(isOutline));
    thumbTabBtn.setAttribute("aria-selected", String(!isOutline));
    outlinePane.hidden = !isOutline;
    thumbPane.hidden = isOutline;
    if (!isOutline && sidebarOpen) {
      initThumbnails();
      syncActiveThumbnail(activePage);
    }
  }

  function setSidebarOpen(open) {
    sidebarOpen = open;
    shell.classList.toggle("sidebar-collapsed", !open);
    sidebarToggle.setAttribute("aria-pressed", String(open));
    if (open && activeSidebarTab === "thumbs") {
      initThumbnails();
      syncActiveThumbnail(activePage);
    }
    // Wait a tick for layout to settle so ResizeObserver recalculates page width cleanly.
    requestAnimationFrame(() => {
      if (stageWidth !== stage.clientWidth || stageHeight !== stage.clientHeight) {
        stageWidth = stage.clientWidth;
        stageHeight = stage.clientHeight;
        resizePages();
      }
    });
  }

  const mobileQuery = window.matchMedia("(max-width: 760px)");

  outlineTabBtn.addEventListener("click", () => setSidebarTab("outline"));
  thumbTabBtn.addEventListener("click", () => setSidebarTab("thumbs"));
  sidebarToggle.addEventListener("click", () => setSidebarOpen(!sidebarOpen));
  sidebarCloseBtn.addEventListener("click", () => setSidebarOpen(false));
  sidebarBackdrop.addEventListener("click", () => setSidebarOpen(false));

  // Lazy Thumbnail rendering
  let thumbsInitialized = false;
  const thumbQueue = [];
  const thumbQueuedSet = new Set();
  const thumbDoneSet = new Set();
  let thumbWorking = false;

  async function processThumbQueue() {
    if (thumbWorking) return;
    thumbWorking = true;
    while (thumbQueue.length > 0) {
      const idx = thumbQueue.shift();
      thumbQueuedSet.delete(idx);
      if (thumbDoneSet.has(idx)) continue;
      try {
        const page = idx === 0 ? firstPage : await pdf.getPage(idx + 1);
        const vp1 = page.getViewport({ scale: 1 });
        const targetW = 136;
        const scale = targetW / Math.max(1, vp1.width);
        const vp = page.getViewport({ scale });
        const dpr = Math.min(devicePixelRatio || 1, 1.5);
        const canvas = document.createElement("canvas");
        canvas.width = Math.max(1, Math.floor(vp.width * dpr));
        canvas.height = Math.max(1, Math.floor(vp.height * dpr));
        canvas.style.width = `${Math.round(vp.width)}px`;
        canvas.style.height = `${Math.round(vp.height)}px`;
        await page.render({ canvas, viewport: vp, transform: [dpr, 0, 0, dpr, 0, 0] }).promise;
        const holder = thumbCards[idx]?.querySelector(".pdf-thumb-box");
        if (holder) {
          holder.replaceChildren(canvas);
        }
        thumbDoneSet.add(idx);
      } catch {
        // Ignore individual thumbnail failures.
      }
    }
    thumbWorking = false;
  }

  function initThumbnails() {
    if (thumbsInitialized) return;
    thumbsInitialized = true;
    const list = document.createElement("div");
    list.className = "pdf-thumb-list";

    const observer = new IntersectionObserver(entries => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        const idx = Number(entry.target.dataset.pageIndex);
        if (!thumbDoneSet.has(idx) && !thumbQueuedSet.has(idx)) {
          thumbQueuedSet.add(idx);
          thumbQueue.push(idx);
        }
      }
      if (thumbQueue.length > 0) void processThumbQueue();
    }, { root: thumbPane, rootMargin: "200px 0px" });

    for (let i = 0; i < pdf.numPages; i++) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "pdf-thumb-card";
      btn.dataset.pageIndex = String(i);
      const box = document.createElement("div");
      box.className = "pdf-thumb-box";
      box.textContent = String(i + 1);
      const caption = document.createElement("span");
      caption.className = "pdf-thumb-label";
      caption.textContent = `第 ${i + 1} 页`;
      btn.append(box, caption);
      btn.addEventListener("click", () => {
        goToPage(i);
        if (mobileQuery.matches) setSidebarOpen(false);
      });
      list.append(btn);
      thumbCards.push(btn);
      observer.observe(btn);
    }
    thumbPane.replaceChildren(list);
  }

  // Outline loading
  async function resolveDestPageIndex(dest) {
    try {
      let explicit = dest;
      if (typeof dest === "string") {
        explicit = await pdf.getDestination(dest);
      }
      if (!Array.isArray(explicit) || !explicit[0]) return -1;
      if (typeof explicit[0] === "number") return explicit[0];
      return await pdf.getPageIndex(explicit[0]);
    } catch {
      return -1;
    }
  }

  function buildOutlineList(items, depth = 0) {
    const ul = document.createElement("ul");
    ul.className = depth === 0 ? "pdf-outline-list" : "pdf-outline-sublist";
    for (const item of items) {
      const li = document.createElement("li");
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "pdf-outline-item";
      btn.style.paddingLeft = `${0.65 + Math.min(depth, 5) * 0.9}rem`;
      btn.textContent = item.title || "(无标题)";
      btn.title = item.title || "";
      btn.addEventListener("click", async () => {
        const idx = await resolveDestPageIndex(item.dest);
        if (idx >= 0 && idx < pages.length) {
          goToPage(idx);
          if (mobileQuery.matches) setSidebarOpen(false);
        }
      });
      li.append(btn);
      if (Array.isArray(item.items) && item.items.length > 0) {
        li.append(buildOutlineList(item.items, depth + 1));
      }
      ul.append(li);
    }
    return ul;
  }

  void pdf.getOutline().then(outline => {
    if (Array.isArray(outline) && outline.length > 0) {
      outlinePane.replaceChildren(buildOutlineList(outline));
      setSidebarTab("outline");
    } else {
      const empty = document.createElement("p");
      empty.className = "pdf-sidebar-empty";
      empty.textContent = "此文档没有书签目录，可切换「缩略图」浏览页面。";
      outlinePane.replaceChildren(empty);
      setSidebarTab("thumbs");
    }
  }).catch(() => {
    setSidebarTab("thumbs");
  });

  // In-document Search
  async function getPageSearchText(pageIndex) {
    if (pageTextCache.has(pageIndex)) return pageTextCache.get(pageIndex);
    const page = pageIndex === 0 ? firstPage : await pdf.getPage(pageIndex + 1);
    const tc = await page.getTextContent();
    let text = "";
    for (const item of tc.items) {
      if (typeof item.str === "string") text += item.str;
    }
    pageTextCache.set(pageIndex, text);
    return text;
  }

  function refreshVisibleHighlights() {
    for (const [pageIdx, job] of rendered) {
      if (job.overlay) {
        applyHighlightToOverlay(job.overlay, pageIdx);
      }
    }
  }

  function updateSearchUI(searching = false) {
    if (searching) {
      searchStatus.textContent = "搜索中…";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      return;
    }
    if (!searchInput.value.trim()) {
      searchStatus.textContent = "";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      return;
    }
    if (searchMatches.length === 0) {
      searchStatus.textContent = "无匹配";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      return;
    }
    searchStatus.textContent = `${activeMatchIndex + 1} / ${searchMatches.length}`;
    searchPrevBtn.disabled = false;
    searchNextBtn.disabled = false;
  }

  function jumpToMatch(matchIdx) {
    if (searchMatches.length === 0) return;
    activeMatchIndex = ((matchIdx % searchMatches.length) + searchMatches.length) % searchMatches.length;
    updateSearchUI();
    const target = searchMatches[activeMatchIndex];
    if (target.pageIndex !== activePage || !rendered.has(target.pageIndex)) {
      goToPage(target.pageIndex);
    }
    refreshVisibleHighlights();
  }

  async function runSearch(query) {
    const runID = ++searchRunID;
    const trimmed = query.trim();
    searchMatches = [];
    activeMatchIndex = -1;
    activeQuery = trimmed || initialKeyword || "";
    if (!trimmed) {
      updateSearchUI();
      refreshVisibleHighlights();
      return;
    }
    updateSearchUI(true);
    const needle = trimmed.toLowerCase();
    const found = [];
    for (let i = 0; i < pdf.numPages; i++) {
      if (runID !== searchRunID) return;
      let text = "";
      try {
        text = await getPageSearchText(i);
      } catch {
        continue;
      }
      const lower = text.toLowerCase();
      let occ = 0;
      for (let pos = 0; pos < lower.length;) {
        const hit = lower.indexOf(needle, pos);
        if (hit < 0) break;
        found.push({ pageIndex: i, occurrence: occ++ });
        pos = hit + needle.length;
      }
    }
    if (runID !== searchRunID) return;
    searchMatches = found;
    if (found.length > 0) {
      // Pick first match at or after the current page.
      let startIdx = found.findIndex(m => m.pageIndex >= activePage);
      if (startIdx < 0) startIdx = 0;
      jumpToMatch(startIdx);
    } else {
      updateSearchUI();
      refreshVisibleHighlights();
    }
  }

  let searchTimer = 0;
  function openSearchBar() {
    searchBar.hidden = false;
    searchToggle.setAttribute("aria-pressed", "true");
    searchInput.focus();
    searchInput.select();
    if (searchInput.value.trim()) {
      void runSearch(searchInput.value);
    }
  }

  function closeSearchBar() {
    searchBar.hidden = true;
    searchToggle.setAttribute("aria-pressed", "false");
    searchRunID++;
    searchMatches = [];
    activeMatchIndex = -1;
    activeQuery = initialKeyword || "";
    refreshVisibleHighlights();
  }

  searchToggle.addEventListener("click", () => {
    if (searchBar.hidden) openSearchBar();
    else closeSearchBar();
  });
  searchCloseBtn.addEventListener("click", closeSearchBar);
  searchPrevBtn.addEventListener("click", () => jumpToMatch(activeMatchIndex - 1));
  searchNextBtn.addEventListener("click", () => jumpToMatch(activeMatchIndex + 1));
  searchInput.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => void runSearch(searchInput.value), 180);
  });
  searchInput.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchMatches.length === 0) {
        clearTimeout(searchTimer);
        void runSearch(searchInput.value);
      } else {
        jumpToMatch(activeMatchIndex + (event.shiftKey ? -1 : 1));
      }
    } else if (event.key === "Escape") {
      event.preventDefault();
      closeSearchBar();
    }
  });

  // Page jump input
  function commitPageInput() {
    const parsed = Number.parseInt(pageInput.value, 10);
    if (Number.isSafeInteger(parsed)) {
      const clamped = Math.min(pages.length, Math.max(1, parsed));
      goToPage(clamped - 1);
    } else {
      pageInput.value = String(activePage + 1);
    }
  }
  if (pageInput) {
    pageInput.addEventListener("keydown", event => {
      if (event.key === "Enter") {
        event.preventDefault();
        commitPageInput();
        pageInput.blur();
      } else if (event.key === "Escape") {
        pageInput.value = String(activePage + 1);
        pageInput.blur();
      }
    });
    pageInput.addEventListener("change", commitPageInput);
    pageInput.addEventListener("focus", () => pageInput.select());
  }

  // Document Properties Modal (reads in-memory metadata, zero extra network requests)
  let propsModal = null;
  function closePropertiesModal() {
    if (!propsModal) return;
    propsModal.remove();
    propsModal = null;
  }

  async function openPropertiesModal() {
    closePropertiesModal();
    const backdrop = document.createElement("div");
    backdrop.className = "pdf-modal-backdrop";
    backdrop.setAttribute("role", "dialog");
    backdrop.setAttribute("aria-modal", "true");
    backdrop.setAttribute("aria-label", "文档属性");

    const card = document.createElement("div");
    card.className = "pdf-modal-card";

    const head = document.createElement("div");
    head.className = "pdf-modal-head";
    const title = document.createElement("h2");
    title.textContent = "文档属性";
    const closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "pdf-modal-close";
    closeBtn.textContent = "×";
    closeBtn.setAttribute("aria-label", "关闭");
    closeBtn.addEventListener("click", closePropertiesModal);
    head.append(title, closeBtn);

    const dl = document.createElement("dl");
    dl.className = "pdf-props-list";

    const addRow = (label, value) => {
      const dt = document.createElement("dt");
      dt.textContent = label;
      const dd = document.createElement("dd");
      dd.textContent = value || "—";
      dl.append(dt, dd);
    };

    const wMM = Math.round(firstNatural.width * 25.4 / 72);
    const hMM = Math.round(firstNatural.height * 25.4 / 72);
    addRow("文件名", fileName || document.title || "—");
    addRow("页数", `${pdf.numPages} 页`);
    addRow("页面尺寸", `${wMM} × ${hMM} mm (${Math.round(firstNatural.width)} × ${Math.round(firstNatural.height)} pt)`);

    try {
      const meta = await pdf.getMetadata();
      const info = meta?.info || {};
      addRow("PDF 版本", info.PDFFormatVersion ? `PDF ${info.PDFFormatVersion}` : "—");
      addRow("标题", info.Title || "—");
      addRow("作者", info.Author || "—");
      addRow("主题", info.Subject || "—");
      addRow("创建程序", info.Creator || "—");
      addRow("PDF 生成器", info.Producer || "—");
    } catch {
      addRow("元数据", "无法读取");
    }

    card.append(head, dl);
    backdrop.append(card);
    backdrop.addEventListener("click", event => {
      if (event.target === backdrop) closePropertiesModal();
    });
    document.body.append(backdrop);
    propsModal = backdrop;
    closeBtn.focus();
  }

  // More Menu (portal to document.body with fixed positioning so mobile
  // overflow-x: auto toolbars never clip the dropdown).
  function positionMoreMenu() {
    if (!moreMenu || !moreBtn || moreMenu.hidden) return;
    const rect = moreBtn.getBoundingClientRect();
    const menuW = moreMenu.offsetWidth || 184;
    const menuH = moreMenu.offsetHeight || 280;
    const margin = 8;
    const left = Math.min(window.innerWidth - menuW - margin, Math.max(margin, rect.right - menuW));
    let top = rect.bottom + 6;
    if (top + menuH > window.innerHeight - margin && rect.top - menuH - 6 >= margin) {
      top = rect.top - menuH - 6;
    }
    moreMenu.style.left = `${Math.round(left)}px`;
    moreMenu.style.top = `${Math.round(top)}px`;
  }

  function setMoreMenuOpen(open) {
    if (!moreMenu || !moreBtn) return;
    moreMenu.hidden = !open;
    moreBtn.setAttribute("aria-expanded", String(open));
    if (open) {
      requestAnimationFrame(positionMoreMenu);
    }
  }

  if (moreBtn && moreMenu) {
    document.body.append(moreMenu);
    moreBtn.addEventListener("click", event => {
      event.stopPropagation();
      if (moreMenu.hidden && annotator.isPopoverOpen()) annotator.closePopover();
      setMoreMenuOpen(moreMenu.hidden);
    });
    moreMenu.addEventListener("click", event => {
      const btn = event.target.closest("[data-pdf-action]");
      if (!btn) return;
      const action = btn.dataset.pdfAction;
      setMoreMenuOpen(false);
      switch (action) {
        case "first-page":
          goToPage(0);
          break;
        case "last-page":
          goToPage(pages.length - 1);
          break;
        case "rotate-cw":
          rotateClockwise();
          break;
        case "rotate-ccw":
          rotateCounterClockwise();
          break;
        case "tool-select":
          setHandMode(false);
          break;
        case "tool-hand":
          setHandMode(true);
          break;
        case "spread-single":
          setSpreadMode("single");
          break;
        case "spread-double":
          setSpreadMode("double");
          break;
        case "properties":
          void openPropertiesModal();
          break;
      }
    });
    document.addEventListener("click", event => {
      if (!moreMenu.hidden && !moreWrap.contains(event.target) && !moreMenu.contains(event.target)) {
        setMoreMenuOpen(false);
      }
    });
    window.addEventListener("resize", () => {
      if (!moreMenu.hidden) positionMoreMenu();
    });
    controls.addEventListener("scroll", () => {
      if (!moreMenu.hidden) positionMoreMenu();
    }, { passive: true });
  }

  // Zoom select dropdown
  if (zoomSelect) {
    zoomSelect.addEventListener("change", () => {
      const val = zoomSelect.value;
      if (val === "fit-width") setFitMode("width");
      else if (val === "fit-page") setFitMode("page");
      else {
        const num = Number(val);
        if (Number.isFinite(num) && num > 0) setCustomZoom(num);
      }
    });
  }

  // Hand drag-to-pan tool
  if (handToggle) {
    handToggle.addEventListener("click", () => setHandMode(!handMode));
  }
  stage.addEventListener("pointerdown", event => {
    if (!handMode || annotator.getTool() || event.button !== 0) return;
    if (event.target.closest(".pdf-anno-note, .pdf-anno-img-wrap")) return;
    event.preventDefault();
    const startX = event.clientX;
    const startY = event.clientY;
    const initLeft = stage.scrollLeft;
    const initTop = stage.scrollTop;
    stage.classList.add("is-dragging");
    stage.setPointerCapture(event.pointerId);
    const onMove = moveEvent => {
      stage.scrollLeft = initLeft - (moveEvent.clientX - startX);
      stage.scrollTop = initTop - (moveEvent.clientY - startY);
    };
    const onUp = () => {
      stage.classList.remove("is-dragging");
      stage.removeEventListener("pointermove", onMove);
      stage.removeEventListener("pointerup", onUp);
      stage.removeEventListener("pointercancel", onUp);
    };
    stage.addEventListener("pointermove", onMove);
    stage.addEventListener("pointerup", onUp);
    stage.addEventListener("pointercancel", onUp);
  });

  // Annotation tool buttons
  for (const [toolName, btn] of Object.entries(annoButtons)) {
    if (btn) btn.addEventListener("click", () => annotator.setTool(toolName));
  }

  previous.addEventListener("click", () => goToPage(activePage - 1));
  next.addEventListener("click", () => goToPage(activePage + 1));
  zoomIn.addEventListener("click", () => setCustomZoom((fitMode === "custom" ? zoom : 1) * 1.25));
  zoomOut.addEventListener("click", () => setCustomZoom((fitMode === "custom" ? zoom : 1) / 1.25));
  fit.addEventListener("click", () => setFitMode("width"));
  if (fitPageBtn) fitPageBtn.addEventListener("click", () => setFitMode("page"));
  rotateBtn.addEventListener("click", rotateClockwise);
  stage.addEventListener("scroll", schedule, { passive: true });

  // Ctrl/Cmd + Wheel zoom
  stage.addEventListener("wheel", event => {
    if (!event.ctrlKey && !event.metaKey) return;
    event.preventDefault();
    const factor = event.deltaY < 0 ? 1.15 : 1 / 1.15;
    setCustomZoom((fitMode === "custom" ? zoom : 1) * factor);
  }, { passive: false });

  // Mobile pinch-to-zoom: preview smoothly via CSS transform while pinching,
  // then re-render vector PDF canvas crisply at the new scale on release.
  let pinchState = null;
  function currentZoomFactor() {
    if (fitMode === "custom") return zoom;
    if (fitMode === "width") return 1;
    const nat = effectiveNatural(pages[activePage]);
    const pad = getComputedStyle(stage);
    const sidePadding = parseFloat(pad.paddingLeft) + parseFloat(pad.paddingRight);
    const availW = Math.max(120, stageWidth - sidePadding);
    const colW = isDoubleSpreadActive() ? Math.max(120, (availW - 14) / 2) : availW;
    const fitWidthScale = Math.min(colW / nat.width, 1.5);
    return Math.max(0.25, pages[activePage].scale / Math.max(0.01, fitWidthScale));
  }

  stage.addEventListener("touchstart", event => {
    if (event.touches.length !== 2) return;
    const [t0, t1] = event.touches;
    const dist = Math.hypot(t1.clientX - t0.clientX, t1.clientY - t0.clientY);
    if (dist < 10) return;
    const rect = stage.getBoundingClientRect();
    const localX = (t0.clientX + t1.clientX) / 2 - rect.left;
    const localY = (t0.clientY + t1.clientY) / 2 - rect.top;
    const originX = stage.scrollLeft + localX;
    const originY = stage.scrollTop + localY;
    const baseZoom = currentZoomFactor();
    pinchState = { dist, localX, localY, originX, originY, baseZoom, targetZoom: baseZoom, ratio: 1 };
    pagesContainer.style.transformOrigin = `${originX}px ${originY}px`;
    pagesContainer.style.willChange = "transform";
  }, { passive: true });

  stage.addEventListener("touchmove", event => {
    if (!pinchState || event.touches.length !== 2) return;
    event.preventDefault();
    const [t0, t1] = event.touches;
    const dist = Math.hypot(t1.clientX - t0.clientX, t1.clientY - t0.clientY);
    if (dist < 10) return;
    const rawRatio = dist / pinchState.dist;
    const targetZoom = Math.min(3, Math.max(0.5, pinchState.baseZoom * rawRatio));
    const ratio = targetZoom / pinchState.baseZoom;
    pinchState.targetZoom = targetZoom;
    pinchState.ratio = ratio;
    pagesContainer.style.transform = `scale(${ratio})`;
  }, { passive: false });

  function finishPinch() {
    if (!pinchState) return;
    const state = pinchState;
    pinchState = null;
    pagesContainer.style.transform = "";
    pagesContainer.style.transformOrigin = "";
    pagesContainer.style.willChange = "";
    if (Math.abs(state.ratio - 1) > 0.03) {
      setCustomZoom(state.targetZoom);
      stage.scrollLeft = Math.max(0, state.originX * state.ratio - state.localX);
      stage.scrollTop = Math.max(0, state.originY * state.ratio - state.localY);
    }
  }
  stage.addEventListener("touchend", event => {
    if (pinchState && event.touches.length < 2) finishPinch();
  });
  stage.addEventListener("touchcancel", finishPinch);
  // Prevent iOS Safari native page-level bitmap pinch zoom inside the PDF stage.
  stage.addEventListener("gesturestart", event => event.preventDefault());
  stage.addEventListener("gesturechange", event => event.preventDefault());

  // Keyboard shortcuts
  document.addEventListener("keydown", event => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "f") {
      event.preventDefault();
      openSearchBar();
      return;
    }
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "z" && !event.shiftKey && !isTypingTarget(event.target)) {
      if (annotator.getTool()) {
        event.preventDefault();
        annotator.undo();
      }
      return;
    }
    if (event.key === "Escape") {
      if (propsModal) {
        event.preventDefault();
        closePropertiesModal();
        return;
      }
      if (moreMenu && !moreMenu.hidden) {
        event.preventDefault();
        setMoreMenuOpen(false);
        return;
      }
      if (annotator.getTool() && !isTypingTarget(event.target)) {
        event.preventDefault();
        annotator.setTool(null);
        return;
      }
    }
    if (event.metaKey || event.ctrlKey || event.altKey || isTypingTarget(event.target)) return;
    switch (event.key) {
      case "ArrowLeft":
      case "PageUp":
        event.preventDefault();
        goToPage(activePage - 1);
        break;
      case "ArrowRight":
      case "PageDown":
        event.preventDefault();
        goToPage(activePage + 1);
        break;
      case "+":
      case "=":
        event.preventDefault();
        setCustomZoom((fitMode === "custom" ? zoom : 1) * 1.25);
        break;
      case "-":
        event.preventDefault();
        setCustomZoom((fitMode === "custom" ? zoom : 1) / 1.25);
        break;
      case "0":
        event.preventDefault();
        setFitMode("width");
        break;
      case "r":
      case "R":
        event.preventDefault();
        rotateClockwise();
        break;
      case "h":
      case "H":
        event.preventDefault();
        setHandMode(!handMode);
        break;
    }
  });

  const requestedPage = Number(params.get("page") || 1);
  const initialPage = Number.isSafeInteger(requestedPage) ? Math.min(pages.length, Math.max(1, requestedPage)) : 1;
  updatePageNumber(initialPage - 1);
  updateZoomUI();
  syncHandUI();
  syncSpreadUI();
  controls.hidden = false;

  new ResizeObserver(() => {
    if (stageWidth !== stage.clientWidth || stageHeight !== stage.clientHeight) {
      stageWidth = stage.clientWidth;
      stageHeight = stage.clientHeight;
      resizePages();
    }
  }).observe(stage);

  if (initialPage > 1) goToPage(initialPage - 1);
  schedule();

  return {
    totalPages: pages.length,
    getPage: () => activePage + 1,
    jumpToPage: targetPage => {
      const n = Number(targetPage);
      if (Number.isSafeInteger(n)) goToPage(Math.min(pages.length - 1, Math.max(0, n - 1)));
    },
    search: query => {
      const q = String(query ?? "");
      searchInput.value = q;
      openSearchBar();
      if (!q.trim()) void runSearch("");
    },
  };
}
