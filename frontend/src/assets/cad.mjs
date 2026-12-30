// Interactive high-DPI Canvas CAD viewer for normalized DXF/DWG vector drawings.

function parseHexRGB(hex) {
  if (typeof hex !== "string" || !hex.startsWith("#") || hex.length !== 7) {
    return [255, 255, 255];
  }
  const r = parseInt(hex.slice(1, 3), 16);
  const g = parseInt(hex.slice(3, 5), 16);
  const b = parseInt(hex.slice(5, 7), 16);
  return [Number.isNaN(r) ? 255 : r, Number.isNaN(g) ? 255 : g, Number.isNaN(b) ? 255 : b];
}

function adaptColorForPaper(hex, lightCanvas) {
  const [r, g, b] = parseHexRGB(hex);
  const luma = 0.299 * r + 0.587 * g + 0.114 * b;
  if (lightCanvas) {
    // On white background, invert near-white to dark slate and darken bright yellow/cyan for readability.
    if (r > 235 && g > 235 && b > 235) return "#1e293b";
    if (luma > 185) {
      return `rgb(${Math.round(r * 0.52)}, ${Math.round(g * 0.52)}, ${Math.round(b * 0.52)})`;
    }
    return hex;
  }
  // On dark background, lighten near-black lines so they stay visible.
  if (luma < 45) return "#cbd5e1";
  return hex;
}

export function openCAD(display, drawing, { keyword = "", insertHeaderControl }) {
  const bounds = drawing?.bounds || { minX: 0, minY: 0, maxX: 100, maxY: 100 };
  const layers = Array.isArray(drawing?.layers) ? drawing.layers : [];
  const entities = Array.isArray(drawing?.entities) ? drawing.entities : [];

  const drawWidth = Math.max(1e-6, bounds.maxX - bounds.minX);
  const drawHeight = Math.max(1e-6, bounds.maxY - bounds.minY);

  const visibleLayers = layers.map(layer => Boolean(layer.visible));
  if (visibleLayers.length > 0 && !visibleLayers.some(Boolean)) {
    visibleLayers.fill(true);
  }

  let lightCanvas = false;
  const isNarrowViewport = () => window.matchMedia("(max-width: 768px)").matches;
  let sidebarOpen = layers.length > 1 && !isNarrowViewport();
  let scale = 1;
  let baseFitScale = 1;
  let offsetX = 0;
  let offsetY = 0;
  let userTransformed = false;
  let rafId = 0;

  // Text entities index for keyword search
  const textEntities = [];
  for (let i = 0; i < entities.length; i++) {
    const e = entities[i];
    if (e.t === "T" && e.txt) {
      textEntities.push({ index: i, entity: e, lower: e.txt.toLowerCase() });
    }
  }
  let searchMatches = [];
  let activeMatchIdx = -1;

  // Root layout
  const shell = document.createElement("div");
  shell.className = "cad-shell";

  // Sidebar: layer manager
  const sidebar = document.createElement("aside");
  sidebar.className = "cad-sidebar";
  sidebar.setAttribute("aria-label", "图纸图层");
  sidebar.hidden = !sidebarOpen;

  const sidebarHeader = document.createElement("div");
  sidebarHeader.className = "cad-sidebar-header";
  const sidebarTitle = document.createElement("strong");
  sidebarTitle.textContent = `图层 (${layers.length})`;
  const sidebarActions = document.createElement("div");
  sidebarActions.className = "cad-sidebar-actions";
  const showAllBtn = document.createElement("button");
  showAllBtn.type = "button";
  showAllBtn.textContent = "全选";
  const hideAllBtn = document.createElement("button");
  hideAllBtn.type = "button";
  hideAllBtn.textContent = "全隐";
  const closeSidebarBtn = document.createElement("button");
  closeSidebarBtn.type = "button";
  closeSidebarBtn.className = "cad-sidebar-close";
  closeSidebarBtn.textContent = "×";
  closeSidebarBtn.title = "关闭图层面板";
  closeSidebarBtn.setAttribute("aria-label", "关闭图层面板");
  sidebarActions.append(showAllBtn, hideAllBtn, closeSidebarBtn);
  sidebarHeader.append(sidebarTitle, sidebarActions);

  const layerFilter = document.createElement("input");
  layerFilter.type = "search";
  layerFilter.className = "cad-layer-filter";
  layerFilter.placeholder = "筛选图层…";
  layerFilter.setAttribute("aria-label", "筛选图层");

  const layerList = document.createElement("div");
  layerList.className = "cad-layer-list";

  const layerCheckboxes = [];
  const layerRows = [];
  layers.forEach((layer, idx) => {
    const row = document.createElement("label");
    row.className = "cad-layer-row";
    row.dataset.layerName = (layer.name || "").toLowerCase();

    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = visibleLayers[idx];
    cb.addEventListener("change", () => {
      visibleLayers[idx] = cb.checked;
      syncLayerCount();
      scheduleDraw();
    });

    const swatch = document.createElement("span");
    swatch.className = "cad-layer-swatch";
    swatch.style.backgroundColor = layer.color || "#ffffff";

    const nameSpan = document.createElement("span");
    nameSpan.className = "cad-layer-name";
    nameSpan.textContent = layer.name || "0";
    nameSpan.title = layer.name || "0";

    const countSpan = document.createElement("span");
    countSpan.className = "cad-layer-count";
    countSpan.textContent = String(layer.count || 0);

    row.append(cb, swatch, nameSpan, countSpan);
    layerList.append(row);
    layerCheckboxes.push(cb);
    layerRows.push(row);
  });

  layerFilter.addEventListener("input", () => {
    const q = layerFilter.value.trim().toLowerCase();
    for (const row of layerRows) {
      row.hidden = Boolean(q && !row.dataset.layerName.includes(q));
    }
  });

  sidebar.append(sidebarHeader, layerFilter, layerList);

  // Stage & Canvas
  const stage = document.createElement("div");
  stage.className = "cad-stage";

  const canvas = document.createElement("canvas");
  canvas.className = "cad-canvas";
  stage.append(canvas);

  const hud = document.createElement("div");
  hud.className = "cad-hud";
  const coordsLabel = document.createElement("span");
  coordsLabel.className = "cad-coords";
  coordsLabel.textContent = "X: 0.00  Y: 0.00";
  const metaParts = [];
  if (drawing.version) metaParts.push(drawing.version);
  if (drawing.units) metaParts.push(`单位: ${drawing.units}`);
  metaParts.push(`${drawing.entityCount || entities.length} 图元`);
  if (drawing.truncated) metaParts.push("已按上限截断");
  const metaLabel = document.createElement("span");
  metaLabel.className = "cad-meta";
  metaLabel.textContent = metaParts.join(" · ");
  hud.append(coordsLabel, metaLabel);
  stage.append(hud);

  const backdrop = document.createElement("div");
  backdrop.className = "cad-sidebar-backdrop";
  backdrop.hidden = !(sidebarOpen && isNarrowViewport());

  shell.append(sidebar, backdrop, stage);
  display.replaceChildren(shell);

  // Header controls
  document.querySelector("#cad-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "cad-controls";
  nav.className = "cad-controls";
  nav.setAttribute("aria-label", "CAD 图纸控制");

  const layersBtn = document.createElement("button");
  layersBtn.type = "button";
  layersBtn.setAttribute("aria-pressed", String(sidebarOpen));

  function setSidebarOpen(next) {
    sidebarOpen = Boolean(next);
    sidebar.hidden = !sidebarOpen;
    backdrop.hidden = !(sidebarOpen && isNarrowViewport());
    layersBtn.setAttribute("aria-pressed", String(sidebarOpen));
    resizeCanvas(!userTransformed);
  }

  layersBtn.addEventListener("click", () => setSidebarOpen(!sidebarOpen));
  closeSidebarBtn.addEventListener("click", () => setSidebarOpen(false));
  backdrop.addEventListener("click", () => setSidebarOpen(false));

  function syncLayerCount() {
    const vis = visibleLayers.filter(Boolean).length;
    layersBtn.textContent = `图层 ${vis}/${layers.length}`;
  }
  syncLayerCount();

  showAllBtn.addEventListener("click", () => {
    for (let i = 0; i < visibleLayers.length; i++) {
      visibleLayers[i] = true;
      layerCheckboxes[i].checked = true;
    }
    syncLayerCount();
    scheduleDraw();
  });
  hideAllBtn.addEventListener("click", () => {
    for (let i = 0; i < visibleLayers.length; i++) {
      visibleLayers[i] = false;
      layerCheckboxes[i].checked = false;
    }
    syncLayerCount();
    scheduleDraw();
  });

  const bgBtn = document.createElement("button");
  bgBtn.type = "button";
  bgBtn.textContent = "白底";
  bgBtn.title = "切换图纸背景色（专业黑底 / 打印白底）";
  bgBtn.addEventListener("click", () => {
    lightCanvas = !lightCanvas;
    stage.classList.toggle("is-light-paper", lightCanvas);
    bgBtn.textContent = lightCanvas ? "黑底" : "白底";
    bgBtn.setAttribute("aria-pressed", String(lightCanvas));
    scheduleDraw();
  });

  const zoomOutBtn = document.createElement("button");
  zoomOutBtn.type = "button";
  zoomOutBtn.textContent = "−";
  zoomOutBtn.title = "缩小";
  const zoomLabel = document.createElement("output");
  zoomLabel.className = "zoom-label";
  zoomLabel.textContent = "100%";
  const zoomInBtn = document.createElement("button");
  zoomInBtn.type = "button";
  zoomInBtn.textContent = "+";
  zoomInBtn.title = "放大";
  const fitBtn = document.createElement("button");
  fitBtn.type = "button";
  fitBtn.textContent = "适合全图";
  fitBtn.title = "缩放并居中显示整张图纸";

  // Text search controls
  const searchGroup = document.createElement("span");
  searchGroup.className = "cad-search-group";
  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.className = "cad-search-input";
  searchInput.placeholder = "搜索文字…";
  searchInput.setAttribute("aria-label", "搜索图纸文字");
  if (keyword) searchInput.value = keyword;
  const searchCount = document.createElement("span");
  searchCount.className = "viewer-search-count";
  const prevHitBtn = document.createElement("button");
  prevHitBtn.type = "button";
  prevHitBtn.textContent = "‹";
  prevHitBtn.title = "上一个匹配";
  prevHitBtn.disabled = true;
  const nextHitBtn = document.createElement("button");
  nextHitBtn.type = "button";
  nextHitBtn.textContent = "›";
  nextHitBtn.title = "下一个匹配";
  nextHitBtn.disabled = true;
  searchGroup.append(searchInput, searchCount, prevHitBtn, nextHitBtn);

  nav.append(layersBtn, bgBtn, zoomOutBtn, zoomLabel, zoomInBtn, fitBtn);
  if (textEntities.length > 0) {
    nav.append(searchGroup);
  }
  insertHeaderControl(nav);

  const ctx = canvas.getContext("2d");

  function worldToScreen(wx, wy) {
    return [
      (wx - bounds.minX) * scale + offsetX,
      (bounds.maxY - wy) * scale + offsetY,
    ];
  }

  function screenToWorld(sx, sy) {
    return [
      (sx - offsetX) / scale + bounds.minX,
      bounds.maxY - (sy - offsetY) / scale,
    ];
  }

  function syncZoomLabel() {
    const pct = baseFitScale > 0 ? Math.round((scale / baseFitScale) * 100) : 100;
    zoomLabel.textContent = `${Math.max(1, pct)}%`;
  }

  function fitToView() {
    const rect = stage.getBoundingClientRect();
    const w = Math.max(100, rect.width);
    const h = Math.max(100, rect.height);
    const pad = 28;
    const sx = (w - pad * 2) / drawWidth;
    const sy = (h - pad * 2) / drawHeight;
    scale = Math.min(sx, sy);
    if (!Number.isFinite(scale) || scale <= 0) scale = 1;
    baseFitScale = scale;
    offsetX = (w - drawWidth * scale) / 2;
    offsetY = (h - drawHeight * scale) / 2;
    userTransformed = false;
    syncZoomLabel();
    scheduleDraw();
  }

  function zoomAt(factor, cx, cy) {
    const minScale = baseFitScale * 0.05;
    const maxScale = baseFitScale * 200;
    const next = Math.min(maxScale, Math.max(minScale, scale * factor));
    const ratio = next / scale;
    offsetX = cx - (cx - offsetX) * ratio;
    offsetY = cy - (cy - offsetY) * ratio;
    scale = next;
    userTransformed = true;
    syncZoomLabel();
    scheduleDraw();
  }

  function resizeCanvas(doFit) {
    const rect = stage.getBoundingClientRect();
    const w = Math.max(1, Math.floor(rect.width));
    const h = Math.max(1, Math.floor(rect.height));
    const dpr = Math.min(window.devicePixelRatio || 1, 2);
    canvas.width = Math.floor(w * dpr);
    canvas.height = Math.floor(h * dpr);
    canvas.style.width = `${w}px`;
    canvas.style.height = `${h}px`;
    if (doFit) {
      fitToView();
    } else {
      scheduleDraw();
    }
  }

  function scheduleDraw() {
    if (rafId) return;
    rafId = requestAnimationFrame(() => {
      rafId = 0;
      render();
    });
  }

  function render() {
    if (!ctx) return;
    const dpr = canvas.width / Math.max(1, canvas.clientWidth);
    const cssW = canvas.width / dpr;
    const cssH = canvas.height / dpr;

    ctx.save();
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.fillStyle = lightCanvas ? "#ffffff" : "#11161f";
    ctx.fillRect(0, 0, cssW, cssH);

    // Subtle origin crosshair if origin is in view
    const [ox, oy] = worldToScreen(0, 0);
    if (ox >= -50 && ox <= cssW + 50 && oy >= -50 && oy <= cssH + 50) {
      ctx.strokeStyle = lightCanvas ? "rgba(15,23,42,0.12)" : "rgba(148,163,184,0.15)";
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(ox - 12, oy);
      ctx.lineTo(ox + 12, oy);
      ctx.moveTo(ox, oy - 12);
      ctx.lineTo(ox, oy + 12);
      ctx.stroke();
    }

    const layerColors = layers.map(l => adaptColorForPaper(l.color || "#ffffff", lightCanvas));
    const colorCache = new Map();
    const resolveColor = e => {
      if (!e.c) return layerColors[e.l] || (lightCanvas ? "#1e293b" : "#ffffff");
      let adapted = colorCache.get(e.c);
      if (!adapted) {
        adapted = adaptColorForPaper(e.c, lightCanvas);
        colorCache.set(e.c, adapted);
      }
      return adapted;
    };

    ctx.lineCap = "round";
    ctx.lineJoin = "round";
    ctx.lineWidth = 1.1;

    const pad = 40;
    for (let i = 0; i < entities.length; i++) {
      const e = entities[i];
      if (e.l >= 0 && e.l < visibleLayers.length && !visibleLayers[e.l]) continue;
      const d = e.d;
      if (!d || d.length === 0) continue;

      switch (e.t) {
        case "L": {
          const x1 = (d[0] - bounds.minX) * scale + offsetX;
          const y1 = (bounds.maxY - d[1]) * scale + offsetY;
          const x2 = (d[2] - bounds.minX) * scale + offsetX;
          const y2 = (bounds.maxY - d[3]) * scale + offsetY;
          if ((x1 < -pad && x2 < -pad) || (x1 > cssW + pad && x2 > cssW + pad) ||
              (y1 < -pad && y2 < -pad) || (y1 > cssH + pad && y2 > cssH + pad)) {
            continue;
          }
          ctx.strokeStyle = resolveColor(e);
          ctx.beginPath();
          ctx.moveTo(x1, y1);
          ctx.lineTo(x2, y2);
          ctx.stroke();
          break;
        }
        case "P": {
          if (d.length < 4) continue;
          ctx.strokeStyle = resolveColor(e);
          ctx.beginPath();
          ctx.moveTo((d[0] - bounds.minX) * scale + offsetX, (bounds.maxY - d[1]) * scale + offsetY);
          for (let j = 2; j + 1 < d.length; j += 2) {
            ctx.lineTo((d[j] - bounds.minX) * scale + offsetX, (bounds.maxY - d[j + 1]) * scale + offsetY);
          }
          if (e.cl) ctx.closePath();
          ctx.stroke();
          break;
        }
        case "F": {
          if (d.length < 6) continue;
          ctx.fillStyle = resolveColor(e);
          ctx.beginPath();
          ctx.moveTo((d[0] - bounds.minX) * scale + offsetX, (bounds.maxY - d[1]) * scale + offsetY);
          for (let j = 2; j + 1 < d.length; j += 2) {
            ctx.lineTo((d[j] - bounds.minX) * scale + offsetX, (bounds.maxY - d[j + 1]) * scale + offsetY);
          }
          ctx.closePath();
          ctx.fill();
          break;
        }
        case "C": {
          const cx = (d[0] - bounds.minX) * scale + offsetX;
          const cy = (bounds.maxY - d[1]) * scale + offsetY;
          const r = d[2] * scale;
          if (r < 0.3 || cx + r < -pad || cx - r > cssW + pad || cy + r < -pad || cy - r > cssH + pad) continue;
          ctx.strokeStyle = resolveColor(e);
          ctx.beginPath();
          ctx.arc(cx, cy, r, 0, Math.PI * 2);
          ctx.stroke();
          break;
        }
        case "A": {
          const cx = (d[0] - bounds.minX) * scale + offsetX;
          const cy = (bounds.maxY - d[1]) * scale + offsetY;
          const r = d[2] * scale;
          if (r < 0.3 || cx + r < -pad || cx - r > cssW + pad || cy + r < -pad || cy - r > cssH + pad) continue;
          const startRad = (-d[3] * Math.PI) / 180;
          const endRad = (-d[4] * Math.PI) / 180;
          ctx.strokeStyle = resolveColor(e);
          ctx.beginPath();
          ctx.arc(cx, cy, r, startRad, endRad, true);
          ctx.stroke();
          break;
        }
        case "PT": {
          const px = (d[0] - bounds.minX) * scale + offsetX;
          const py = (bounds.maxY - d[1]) * scale + offsetY;
          if (px < -pad || px > cssW + pad || py < -pad || py > cssH + pad) continue;
          ctx.fillStyle = resolveColor(e);
          ctx.fillRect(px - 1.5, py - 1.5, 3, 3);
          break;
        }
        case "T": {
          const fontPx = d[2] * scale;
          if (fontPx < 3.5) continue;
          const tx = (d[0] - bounds.minX) * scale + offsetX;
          const ty = (bounds.maxY - d[1]) * scale + offsetY;
          if (tx < -cssW || tx > cssW * 2 || ty < -cssH || ty > cssH * 2) continue;
          ctx.save();
          ctx.translate(tx, ty);
          if (d[3]) ctx.rotate((-d[3] * Math.PI) / 180);
          ctx.fillStyle = resolveColor(e);
          const clampedPx = Math.min(fontPx, 240);
          ctx.font = `${clampedPx}px "PingFang SC", "Microsoft YaHei", "Noto Sans CJK SC", sans-serif`;
          ctx.textBaseline = "alphabetic";
          ctx.textAlign = e.al === 1 ? "center" : e.al === 2 ? "right" : "left";
          const lines = (e.txt || "").split("\n");
          for (let li = 0; li < lines.length; li++) {
            ctx.fillText(lines[li], 0, li * clampedPx * 1.25);
          }
          ctx.restore();
          break;
        }
      }
    }

    // Highlight text search hits
    if (searchMatches.length > 0) {
      for (let mi = 0; mi < searchMatches.length; mi++) {
        const hit = searchMatches[mi].entity;
        if (hit.l >= 0 && hit.l < visibleLayers.length && !visibleLayers[hit.l]) continue;
        const [hx, hy] = worldToScreen(hit.d[0], hit.d[1]);
        const fontPx = Math.max(10, Math.min(hit.d[2] * scale, 120));
        const boxW = Math.max(24, (hit.txt.length || 2) * fontPx * 0.72);
        const boxH = fontPx * 1.35;
        const isActive = mi === activeMatchIdx;
        ctx.save();
        ctx.strokeStyle = isActive ? "#f97316" : "#facc15";
        ctx.fillStyle = isActive ? "rgba(249, 115, 22, 0.25)" : "rgba(250, 204, 21, 0.18)";
        ctx.lineWidth = isActive ? 2.5 : 1.5;
        ctx.fillRect(hx - 4, hy - boxH + 4, boxW + 8, boxH);
        ctx.strokeRect(hx - 4, hy - boxH + 4, boxW + 8, boxH);
        ctx.restore();
      }
    }

    ctx.restore();
  }

  // Mouse pan, touch pinch-to-zoom & wheel zoom
  const activePointers = new Map();
  let dragging = false;
  let lastX = 0;
  let lastY = 0;
  let lastPinchDist = 0;
  let lastPinchMidX = 0;
  let lastPinchMidY = 0;

  function twoPointerState() {
    const pts = [...activePointers.values()];
    const dx = pts[1].x - pts[0].x;
    const dy = pts[1].y - pts[0].y;
    return {
      dist: Math.hypot(dx, dy),
      midX: (pts[0].x + pts[1].x) / 2,
      midY: (pts[0].y + pts[1].y) / 2,
    };
  }

  canvas.addEventListener("pointerdown", event => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    canvas.setPointerCapture(event.pointerId);
    activePointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    if (activePointers.size === 1) {
      dragging = true;
      lastX = event.clientX;
      lastY = event.clientY;
      stage.classList.add("is-dragging");
    } else if (activePointers.size === 2) {
      dragging = false;
      const st = twoPointerState();
      lastPinchDist = st.dist;
      lastPinchMidX = st.midX;
      lastPinchMidY = st.midY;
    }
  });

  canvas.addEventListener("pointermove", event => {
    const rect = canvas.getBoundingClientRect();
    if (event.pointerType === "mouse") {
      const sx = event.clientX - rect.left;
      const sy = event.clientY - rect.top;
      const [wx, wy] = screenToWorld(sx, sy);
      coordsLabel.textContent = `X: ${wx.toFixed(2)}  Y: ${wy.toFixed(2)}`;
    }
    if (!activePointers.has(event.pointerId)) return;
    activePointers.set(event.pointerId, { x: event.clientX, y: event.clientY });

    if (activePointers.size === 2) {
      const st = twoPointerState();
      if (lastPinchDist > 4 && st.dist > 4) {
        const factor = st.dist / lastPinchDist;
        const cx = st.midX - rect.left;
        const cy = st.midY - rect.top;
        offsetX += st.midX - lastPinchMidX;
        offsetY += st.midY - lastPinchMidY;
        zoomAt(factor, cx, cy);
      }
      lastPinchDist = st.dist;
      lastPinchMidX = st.midX;
      lastPinchMidY = st.midY;
      return;
    }

    if (!dragging) return;
    offsetX += event.clientX - lastX;
    offsetY += event.clientY - lastY;
    lastX = event.clientX;
    lastY = event.clientY;
    userTransformed = true;
    scheduleDraw();
  });

  const endPointer = event => {
    activePointers.delete(event.pointerId);
    if (activePointers.size === 1) {
      const [rem] = activePointers.values();
      dragging = true;
      lastX = rem.x;
      lastY = rem.y;
      lastPinchDist = 0;
    } else if (activePointers.size === 0) {
      dragging = false;
      lastPinchDist = 0;
      stage.classList.remove("is-dragging");
    }
  };
  canvas.addEventListener("pointerup", endPointer);
  canvas.addEventListener("pointercancel", endPointer);

  canvas.addEventListener("dblclick", fitToView);

  canvas.addEventListener("wheel", event => {
    event.preventDefault();
    const rect = canvas.getBoundingClientRect();
    const cx = event.clientX - rect.left;
    const cy = event.clientY - rect.top;
    const factor = event.deltaY < 0 ? 1.18 : 1 / 1.18;
    zoomAt(factor, cx, cy);
  }, { passive: false });

  zoomInBtn.addEventListener("click", () => {
    const rect = stage.getBoundingClientRect();
    zoomAt(1.3, rect.width / 2, rect.height / 2);
  });
  zoomOutBtn.addEventListener("click", () => {
    const rect = stage.getBoundingClientRect();
    zoomAt(1 / 1.3, rect.width / 2, rect.height / 2);
  });
  fitBtn.addEventListener("click", fitToView);

  // Search logic
  function focusMatch(idx) {
    if (searchMatches.length === 0) return;
    activeMatchIdx = (idx + searchMatches.length) % searchMatches.length;
    searchCount.textContent = `${activeMatchIdx + 1} / ${searchMatches.length}`;
    const hit = searchMatches[activeMatchIdx].entity;
    if (hit.l >= 0 && hit.l < visibleLayers.length && !visibleLayers[hit.l]) {
      visibleLayers[hit.l] = true;
      layerCheckboxes[hit.l].checked = true;
      syncLayerCount();
    }
    const rect = stage.getBoundingClientRect();
    const desiredScale = Math.max(scale, Math.min(baseFitScale * 25, 18 / Math.max(hit.d[2], 0.1)));
    scale = desiredScale;
    offsetX = rect.width / 2 - (hit.d[0] - bounds.minX) * scale;
    offsetY = rect.height / 2 - (bounds.maxY - hit.d[1]) * scale;
    userTransformed = true;
    syncZoomLabel();
    scheduleDraw();
  }

  function applySearch(focusFirst) {
    const q = searchInput.value.trim().toLowerCase();
    if (!q) {
      searchMatches = [];
      activeMatchIdx = -1;
      searchCount.textContent = "";
      prevHitBtn.disabled = true;
      nextHitBtn.disabled = true;
      scheduleDraw();
      return;
    }
    searchMatches = textEntities.filter(item => item.lower.includes(q));
    if (searchMatches.length === 0) {
      activeMatchIdx = -1;
      searchCount.textContent = "无匹配";
      prevHitBtn.disabled = true;
      nextHitBtn.disabled = true;
      scheduleDraw();
      return;
    }
    prevHitBtn.disabled = false;
    nextHitBtn.disabled = false;
    if (focusFirst) {
      focusMatch(0);
    } else {
      activeMatchIdx = 0;
      searchCount.textContent = `1 / ${searchMatches.length}`;
      scheduleDraw();
    }
  }

  searchInput.addEventListener("input", () => applySearch(true));
  searchInput.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchMatches.length > 0) focusMatch(activeMatchIdx + (event.shiftKey ? -1 : 1));
    } else if (event.key === "Escape") {
      searchInput.value = "";
      applySearch(false);
      searchInput.blur();
    }
  });
  prevHitBtn.addEventListener("click", () => focusMatch(activeMatchIdx - 1));
  nextHitBtn.addEventListener("click", () => focusMatch(activeMatchIdx + 1));

  document.addEventListener("keydown", event => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "f" && textEntities.length > 0) {
      event.preventDefault();
      searchInput.focus();
      searchInput.select();
    }
  });

  const resizeObserver = new ResizeObserver(() => {
    backdrop.hidden = !(sidebarOpen && isNarrowViewport());
    resizeCanvas(!userTransformed);
  });
  resizeObserver.observe(stage);

  resizeCanvas(true);
  requestAnimationFrame(() => {
    if (!userTransformed) resizeCanvas(true);
  });
  if (keyword && textEntities.length > 0) {
    applySearch(true);
  }
}
