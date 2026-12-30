const MIN_ZOOM = 0.25;
const MAX_ZOOM = 4;
const MAX_CONCURRENT_FETCH = 4;

export function openImageStream(task, manifest, { content, display, headers, params, onPageChange }) {
  const pages = Array.isArray(manifest?.pages) ? manifest.pages : [];
  if (pages.length === 0) {
    throw new Error("empty image stream manifest");
  }

  const controls = document.querySelector("#controls");
  const prevBtn = document.querySelector("#previous");
  const nextBtn = document.querySelector("#next");
  const pageInput = document.querySelector("#page-input");
  const pageNumber = document.querySelector("#page-number");
  const zoomOutBtn = document.querySelector("#zoom-out");
  const zoomLevel = document.querySelector("#zoom-level");
  const zoomInBtn = document.querySelector("#zoom-in");
  const fitBtn = document.querySelector("#fit");
  const fitPageBtn = document.querySelector("#fit-page");
  const rotateBtn = document.querySelector("#rotate-btn");

  document.querySelector("#sidebar-toggle")?.setAttribute("hidden", "");
  document.querySelector("#search-toggle")?.setAttribute("hidden", "");
  if (rotateBtn) rotateBtn.hidden = false;
  controls.hidden = false;

  display.className = "pdf-pages image-stream-pages";
  display.replaceChildren();

  let fitMode = "width"; // "width" | "page" | "manual"
  let scale = 1;
  let rotation = 0;
  let currentPage = 1;

  const requested = Number(params.get("page") || 1);
  if (Number.isSafeInteger(requested) && requested >= 1 && requested <= pages.length) {
    currentPage = requested;
  }

  const pageNodes = [];
  const blobURLs = new Map();
  const stateByPage = new Map(); // page -> "idle" | "queued" | "loading" | "loaded" | "error"
  const fetchQueue = [];
  let activeFetches = 0;

  if (manifest.truncated && manifest.total_pages > pages.length) {
    const notice = document.createElement("div");
    notice.className = "image-stream-notice";
    notice.setAttribute("role", "status");
    notice.textContent = `当前为图片流预览模式，已渲染前 ${pages.length} 页（共 ${manifest.total_pages} 页）`;
    display.append(notice);
  }

  const fragment = document.createDocumentFragment();
  for (const meta of pages) {
    const sheet = document.createElement("section");
    sheet.className = "sheet image-stream-sheet";
    sheet.dataset.page = String(meta.page);
    sheet.setAttribute("aria-label", `第 ${meta.page} 页`);

    const placeholder = document.createElement("div");
    placeholder.className = "image-stream-placeholder";
    placeholder.textContent = `第 ${meta.page} 页加载中…`;

    const img = document.createElement("img");
    img.className = "image-stream-img";
    img.alt = `${task.name} - 第 ${meta.page} 页`;
    img.draggable = false;
    img.hidden = true;

    const badge = document.createElement("span");
    badge.className = "image-stream-page-badge";
    badge.textContent = `${meta.page} / ${pages.length}`;

    sheet.append(placeholder, img, badge);
    fragment.append(sheet);
    pageNodes.push({ meta, sheet, placeholder, img });
    stateByPage.set(meta.page, "idle");
  }
  display.append(fragment);

  function rotatedDims(meta) {
    const swapped = rotation % 180 !== 0;
    return {
      width: swapped ? meta.height : meta.width,
      height: swapped ? meta.width : meta.height,
    };
  }

  function computeScaleFor(meta) {
    const dims = rotatedDims(meta);
    const availWidth = Math.max(240, content.clientWidth - 32);
    const availHeight = Math.max(240, content.clientHeight - 32);
    if (fitMode === "width") {
      return Math.min(2, availWidth / dims.width);
    }
    if (fitMode === "page") {
      return Math.min(2, availWidth / dims.width, availHeight / dims.height);
    }
    return scale;
  }

  function layoutPages() {
    const first = pageNodes[0];
    if (first && fitMode !== "manual") {
      scale = computeScaleFor(first.meta);
    }
    for (const node of pageNodes) {
      const dims = rotatedDims(node.meta);
      const pageScale = fitMode === "manual" ? scale : computeScaleFor(node.meta);
      const boxW = Math.max(120, Math.round(dims.width * pageScale));
      const boxH = Math.max(120, Math.round(dims.height * pageScale));
      node.sheet.style.width = `${boxW}px`;
      node.sheet.style.height = `${boxH}px`;
      if (rotation === 0) {
        node.img.style.width = "100%";
        node.img.style.height = "100%";
        node.img.style.transform = "";
      } else {
        const innerW = Math.round(node.meta.width * pageScale);
        const innerH = Math.round(node.meta.height * pageScale);
        node.img.style.width = `${innerW}px`;
        node.img.style.height = `${innerH}px`;
        node.img.style.transform = `translate(-50%, -50%) rotate(${rotation}deg)`;
      }
      node.sheet.classList.toggle("is-rotated", rotation !== 0);
    }
    syncControls();
  }

  let lastNotifiedPage = -1;
  function syncControls() {
    pageInput.value = String(currentPage);
    pageNumber.textContent = `/ ${pages.length}`;
    prevBtn.disabled = currentPage <= 1;
    nextBtn.disabled = currentPage >= pages.length;
    zoomLevel.textContent = `${Math.round(scale * 100)}%`;
    zoomOutBtn.disabled = scale <= MIN_ZOOM + 0.01;
    zoomInBtn.disabled = scale >= MAX_ZOOM - 0.01;
    fitBtn.setAttribute("aria-pressed", String(fitMode === "width"));
    fitPageBtn.setAttribute("aria-pressed", String(fitMode === "page"));
    if (lastNotifiedPage !== currentPage) {
      lastNotifiedPage = currentPage;
      onPageChange?.(currentPage, pages.length);
    }
  }

  function jumpToPage(page, smooth = false) {
    const target = Math.min(pages.length, Math.max(1, page));
    currentPage = target;
    syncControls();
    const node = pageNodes[target - 1];
    if (node) {
      node.sheet.scrollIntoView({ behavior: smooth ? "smooth" : "auto", block: "start" });
      enqueuePage(target);
      if (target < pages.length) enqueuePage(target + 1);
    }
  }

  function enqueuePage(pageNum) {
    const st = stateByPage.get(pageNum);
    if (st === "queued" || st === "loading" || st === "loaded") return;
    stateByPage.set(pageNum, "queued");
    fetchQueue.push(pageNum);
    pumpQueue();
  }

  function pumpQueue() {
    while (activeFetches < MAX_CONCURRENT_FETCH && fetchQueue.length > 0) {
      const pageNum = fetchQueue.shift();
      if (stateByPage.get(pageNum) !== "queued") continue;
      stateByPage.set(pageNum, "loading");
      activeFetches++;
      void fetchPage(pageNum).finally(() => {
        activeFetches--;
        pumpQueue();
      });
    }
  }

  async function fetchPage(pageNum) {
    const node = pageNodes[pageNum - 1];
    if (!node) return;
    node.placeholder.textContent = `第 ${pageNum} 页加载中…`;
    node.placeholder.classList.remove("is-error");
    try {
      const res = await fetch(`/api/v1/previews/${encodeURIComponent(task.id)}/pages/${pageNum}`, {
        headers,
        credentials: "omit",
      });
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const old = blobURLs.get(pageNum);
      if (old) URL.revokeObjectURL(old);
      blobURLs.set(pageNum, url);
      node.img.src = url;
      node.img.hidden = false;
      node.placeholder.hidden = true;
      stateByPage.set(pageNum, "loaded");
    } catch {
      stateByPage.set(pageNum, "error");
      node.placeholder.hidden = false;
      node.placeholder.classList.add("is-error");
      node.placeholder.replaceChildren();
      const msg = document.createElement("span");
      msg.textContent = `第 ${pageNum} 页加载失败 `;
      const retry = document.createElement("button");
      retry.type = "button";
      retry.className = "image-stream-retry";
      retry.textContent = "重试";
      retry.addEventListener("click", () => {
        stateByPage.set(pageNum, "idle");
        enqueuePage(pageNum);
      });
      node.placeholder.append(msg, retry);
    }
  }

  const observer = new IntersectionObserver(
    entries => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        const pageNum = Number(entry.target.dataset.page);
        if (pageNum >= 1) enqueuePage(pageNum);
      }
    },
    { root: content, rootMargin: "700px 0px", threshold: 0.01 },
  );
  for (const node of pageNodes) observer.observe(node.sheet);

  let scrollRAF = 0;
  content.addEventListener("scroll", () => {
    if (scrollRAF) return;
    scrollRAF = requestAnimationFrame(() => {
      scrollRAF = 0;
      const mid = content.scrollTop + content.clientHeight * 0.35;
      let best = currentPage;
      let bestDist = Infinity;
      for (const node of pageNodes) {
        const top = node.sheet.offsetTop;
        const center = top + node.sheet.offsetHeight / 2;
        const dist = Math.abs(center - mid);
        if (dist < bestDist) {
          bestDist = dist;
          best = node.meta.page;
        }
      }
      if (best !== currentPage) {
        currentPage = best;
        syncControls();
      }
    });
  }, { passive: true });

  prevBtn.addEventListener("click", () => jumpToPage(currentPage - 1, true));
  nextBtn.addEventListener("click", () => jumpToPage(currentPage + 1, true));
  pageInput.addEventListener("change", () => {
    const val = Number(pageInput.value.trim());
    if (Number.isSafeInteger(val) && val >= 1 && val <= pages.length) {
      jumpToPage(val, true);
    } else {
      pageInput.value = String(currentPage);
    }
  });
  pageInput.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      pageInput.dispatchEvent(new Event("change"));
      pageInput.blur();
    }
  });

  function setManualZoom(next) {
    fitMode = "manual";
    scale = Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, next));
    layoutPages();
  }

  zoomOutBtn.addEventListener("click", () => setManualZoom(scale / 1.2));
  zoomInBtn.addEventListener("click", () => setManualZoom(scale * 1.2));
  fitBtn.addEventListener("click", () => {
    fitMode = "width";
    layoutPages();
  });
  fitPageBtn.addEventListener("click", () => {
    fitMode = "page";
    layoutPages();
  });
  rotateBtn?.addEventListener("click", () => {
    rotation = (rotation + 90) % 360;
    layoutPages();
  });

  content.addEventListener("wheel", event => {
    if (!event.ctrlKey && !event.metaKey) return;
    event.preventDefault();
    setManualZoom(event.deltaY < 0 ? scale * 1.15 : scale / 1.15);
  }, { passive: false });

  document.addEventListener("keydown", event => {
    if (event.target instanceof HTMLInputElement || event.target instanceof HTMLTextAreaElement) return;
    if (event.key === "r" || event.key === "R") {
      rotation = (rotation + 90) % 360;
      layoutPages();
    } else if (event.key === "ArrowLeft" || event.key === "PageUp") {
      if (currentPage > 1) {
        event.preventDefault();
        jumpToPage(currentPage - 1, true);
      }
    } else if (event.key === "ArrowRight" || event.key === "PageDown") {
      if (currentPage < pages.length) {
        event.preventDefault();
        jumpToPage(currentPage + 1, true);
      }
    }
  });

  let resizeTimer = 0;
  window.addEventListener("resize", () => {
    if (fitMode === "manual") return;
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(layoutPages, 120);
  });

  window.addEventListener("beforeunload", () => {
    observer.disconnect();
    for (const url of blobURLs.values()) URL.revokeObjectURL(url);
    blobURLs.clear();
  });

  layoutPages();
  if (currentPage > 1) {
    jumpToPage(currentPage, false);
  } else {
    enqueuePage(1);
    if (pages.length > 1) enqueuePage(2);
  }
  return {
    totalPages: pages.length,
    getPage: () => currentPage,
    jumpToPage: targetPage => {
      const n = Number(targetPage);
      if (Number.isSafeInteger(n)) jumpToPage(n, true);
    },
  };
}
