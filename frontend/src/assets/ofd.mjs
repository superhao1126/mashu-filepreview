import { createBlobURLStore } from "./rich-dom.mjs";

const SVG_NS = "http://www.w3.org/2000/svg";
const MM_TO_PX = 96 / 25.4;

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v !== undefined && v !== null && v !== "") {
      el.setAttribute(k, String(v));
    }
  }
  return el;
}

function formatTransform(boundary, ctm, isImage = false) {
  const parts = [];
  if (boundary && (boundary[0] !== 0 || boundary[1] !== 0)) {
    parts.push(`translate(${boundary[0]} ${boundary[1]})`);
  }
  if (Array.isArray(ctm) && ctm.length === 6) {
    parts.push(`matrix(${ctm.join(" ")})`);
  } else if (isImage && boundary) {
    // Non-CTM images use boundary width/height directly on the <image> element.
  }
  return parts.join(" ");
}

export function openOFD(container, doc, options) {
  const { content, pageParam, keyword } = options;
  const pagesData = Array.isArray(doc?.pages) ? doc.pages : [];
  if (pagesData.length === 0) {
    const p = document.createElement("p");
    p.className = "page-error";
    p.textContent = "OFD 文档无可显示的页面。";
    container.replaceChildren(p);
    return;
  }

  const blobStore = createBlobURLStore();
  const controls = document.querySelector("#controls");
  const sidebarToggle = document.querySelector("#sidebar-toggle");
  const rotateBtn = document.querySelector("#rotate-btn");
  const searchToggle = document.querySelector("#search-toggle");
  const previous = document.querySelector("#previous");
  const next = document.querySelector("#next");
  const pageInput = document.querySelector("#page-input");
  const zoomIn = document.querySelector("#zoom-in");
  const zoomOut = document.querySelector("#zoom-out");
  const zoomLevel = document.querySelector("#zoom-level");
  const fit = document.querySelector("#fit");
  const fitPageBtn = document.querySelector("#fit-page");
  const pageNumber = document.querySelector("#page-number");

  if (sidebarToggle) sidebarToggle.hidden = true;
  if (rotateBtn) rotateBtn.hidden = true;
  if (searchToggle) searchToggle.hidden = true;
  if (fitPageBtn) fitPageBtn.hidden = false;

  // Optional signature badge next to header controls.
  document.querySelector("#ofd-meta-badge")?.remove();
  if (doc.has_signatures) {
    const badge = document.createElement("span");
    badge.id = "ofd-meta-badge";
    badge.className = "ofd-sig-badge";
    badge.textContent = `含电子签章（${doc.signature_count || 1}）`;
    document.querySelector("header").insertBefore(badge, controls);
  }

  let zoom = 1;
  let fitMode = "width"; // "width" | "page" | "custom"
  let activePage = 0;

  const stack = document.createDocumentFragment();
  const slots = pagesData.map((page, idx) => {
    const wMM = page.width_mm > 0 ? page.width_mm : 210;
    const hMM = page.height_mm > 0 ? page.height_mm : 297;
    const sheet = document.createElement("div");
    sheet.className = "sheet ofd-sheet";
    sheet.setAttribute("aria-label", `第 ${idx + 1} 页`);

    const svg = svgEl("svg", {
      viewBox: `0 0 ${wMM} ${hMM}`,
      width: "100%",
      height: "100%",
      class: "ofd-svg",
    });
    svg.append(svgEl("rect", { x: 0, y: 0, width: wMM, height: hMM, fill: "#ffffff" }));

    for (const item of page.items || []) {
      const b = item.b || [0, 0, 0, 0];
      const opacity = item.alpha > 0 && item.alpha < 1 ? item.alpha : undefined;

      if (item.type === "path" && item.d) {
        const pathAttrs = {
          d: item.d,
          fill: item.fill || "none",
          stroke: item.stroke || "none",
          "stroke-width": item.lw > 0 ? item.lw : undefined,
          "stroke-dasharray": item.dash || undefined,
          opacity,
          transform: formatTransform(b, item.ctm),
        };
        svg.append(svgEl("path", pathAttrs));
      } else if (item.type === "image" && item.img) {
        const url = blobStore.get(item.img, doc.images);
        if (!url) continue;
        const hasCTM = Array.isArray(item.ctm) && item.ctm.length === 6;
        const imgAttrs = hasCTM
          ? {
              href: url,
              x: 0,
              y: 0,
              width: 1,
              height: 1,
              preserveAspectRatio: "none",
              opacity,
              transform: formatTransform(b, item.ctm, true),
            }
          : {
              href: url,
              x: b[0],
              y: b[1],
              width: Math.max(0.1, b[2]),
              height: Math.max(0.1, b[3]),
              preserveAspectRatio: "none",
              opacity,
            };
        svg.append(svgEl("image", imgAttrs));
      } else if (item.type === "text" && Array.isArray(item.runs)) {
        const g = svgEl("g", {
          transform: formatTransform(b, item.ctm),
          opacity,
        });
        const fontSize = item.size > 0 ? item.size : 3.5;
        const fontWeight = item.weight >= 600 ? String(item.weight) : undefined;
        const fontStyle = item.italic ? "italic" : undefined;

        for (const run of item.runs) {
          if (!run.t) continue;
          const matched = keyword && run.t.includes(keyword);
          if (matched) {
            const hlW = Math.max(fontSize, run.t.length * fontSize * 0.85);
            g.append(svgEl("rect", {
              x: run.x,
              y: run.y - fontSize * 0.88,
              width: hlW,
              height: fontSize * 1.15,
              fill: "rgba(255, 224, 0, 0.45)",
              rx: 0.4,
            }));
          }
          const tEl = svgEl("text", {
            x: run.x,
            y: run.y,
            "font-family": item.font || "sans-serif",
            "font-size": fontSize,
            "font-weight": fontWeight,
            "font-style": fontStyle,
            fill: item.fill || "#000000",
            stroke: item.stroke || undefined,
            "stroke-width": item.stroke ? 0.12 : undefined,
            "xml:space": "preserve",
          });
          if (item.hscale && Math.abs(item.hscale - 1) > 0.02) {
            tEl.setAttribute("transform", `translate(${run.x} 0) scale(${item.hscale} 1) translate(${-run.x} 0)`);
          }
          tEl.textContent = run.t;
          g.append(tEl);
        }
        svg.append(g);
      }
    }

    sheet.append(svg);
    stack.append(sheet);
    return { sheet, naturalW: wMM * MM_TO_PX, naturalH: hMM * MM_TO_PX };
  });

  container.classList.add("pdf-pages", "ofd-pages");
  container.replaceChildren(stack);

  function sizePages() {
    const pad = getComputedStyle(content);
    const sidePad = parseFloat(pad.paddingLeft) + parseFloat(pad.paddingRight);
    const vertPad = parseFloat(pad.paddingTop) + parseFloat(pad.paddingBottom);
    const availableW = Math.max(120, content.clientWidth - sidePad);
    const availableH = Math.max(120, content.clientHeight - vertPad);
    for (const slot of slots) {
      const widthScale = Math.min(availableW / slot.naturalW, 1.6);
      let scale;
      if (fitMode === "page") {
        scale = Math.min(availableW / slot.naturalW, availableH / slot.naturalH, 2);
      } else if (fitMode === "width") {
        scale = widthScale;
      } else {
        scale = widthScale * zoom;
      }
      slot.scale = scale;
      slot.sheet.style.width = `${Math.round(slot.naturalW * scale)}px`;
      slot.sheet.style.height = `${Math.round(slot.naturalH * scale)}px`;
    }
  }

  function updatePageNumber(index) {
    activePage = index;
    previous.disabled = index <= 0;
    next.disabled = index >= slots.length - 1;
    if (pageInput && document.activeElement !== pageInput) {
      pageInput.value = String(index + 1);
    }
    pageNumber.textContent = pageInput ? `/ ${slots.length}` : `${index + 1} / ${slots.length}`;
  }

  function goToPage(index) {
    if (index < 0 || index >= slots.length) return;
    content.scrollTop = container.offsetTop + slots[index].sheet.offsetTop;
    updatePageNumber(index);
  }

  function updateZoomButtons() {
    zoomOut.disabled = fitMode === "custom" && zoom <= 0.5;
    zoomIn.disabled = fitMode === "custom" && zoom >= 3;
    if (zoomLevel) {
      zoomLevel.textContent = fitMode === "width" ? "100%" : `${Math.round(zoom * 100)}%`;
    }
    fit.setAttribute("aria-pressed", String(fitMode === "width"));
    if (fitPageBtn) fitPageBtn.setAttribute("aria-pressed", String(fitMode === "page"));
  }

  function setZoom(nextZoom) {
    fitMode = "custom";
    zoom = Math.min(3, Math.max(0.5, nextZoom));
    updateZoomButtons();
    sizePages();
  }

  function setFit(mode) {
    fitMode = mode;
    if (mode === "width") zoom = 1;
    updateZoomButtons();
    sizePages();
  }

  if (pageInput) {
    const commitPage = () => {
      const parsed = Number.parseInt(pageInput.value, 10);
      if (Number.isSafeInteger(parsed)) {
        goToPage(Math.min(slots.length, Math.max(1, parsed)) - 1);
      } else {
        pageInput.value = String(activePage + 1);
      }
    };
    pageInput.addEventListener("keydown", event => {
      if (event.key === "Enter") {
        event.preventDefault();
        commitPage();
        pageInput.blur();
      } else if (event.key === "Escape") {
        pageInput.value = String(activePage + 1);
        pageInput.blur();
      }
    });
    pageInput.addEventListener("change", commitPage);
    pageInput.addEventListener("focus", () => pageInput.select());
  }

  previous.addEventListener("click", () => goToPage(activePage - 1));
  next.addEventListener("click", () => goToPage(activePage + 1));
  zoomIn.addEventListener("click", () => setZoom((fitMode === "custom" ? zoom : 1) * 1.25));
  zoomOut.addEventListener("click", () => setZoom((fitMode === "custom" ? zoom : 1) / 1.25));
  fit.addEventListener("click", () => setFit("width"));
  if (fitPageBtn) fitPageBtn.addEventListener("click", () => setFit("page"));

  document.addEventListener("keydown", event => {
    const tag = event.target?.tagName;
    if (event.metaKey || event.ctrlKey || event.altKey || tag === "INPUT" || tag === "TEXTAREA") return;
    if (event.key === "ArrowLeft" || event.key === "PageUp") {
      event.preventDefault();
      goToPage(activePage - 1);
    } else if (event.key === "ArrowRight" || event.key === "PageDown") {
      event.preventDefault();
      goToPage(activePage + 1);
    } else if (event.key === "+" || event.key === "=") {
      event.preventDefault();
      setZoom((fitMode === "custom" ? zoom : 1) * 1.25);
    } else if (event.key === "-") {
      event.preventDefault();
      setZoom((fitMode === "custom" ? zoom : 1) / 1.25);
    } else if (event.key === "0") {
      event.preventDefault();
      setFit("width");
    }
  });

  content.addEventListener("scroll", () => {
    const y = content.scrollTop - container.offsetTop + 60;
    let found = 0;
    for (let i = 0; i < slots.length; i++) {
      if (slots[i].sheet.offsetTop <= y) found = i;
      else break;
    }
    if (found !== activePage) updatePageNumber(found);
  }, { passive: true });

  new ResizeObserver(sizePages).observe(content);

  sizePages();
  const reqPage = Number(pageParam || 1);
  const initial = Number.isSafeInteger(reqPage) ? Math.min(slots.length, Math.max(1, reqPage)) : 1;
  updatePageNumber(initial - 1);
  updateZoomButtons();
  controls.hidden = false;
  if (initial > 1) goToPage(initial - 1);
}
