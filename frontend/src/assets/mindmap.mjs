const SVG_NS = "http://www.w3.org/2000/svg";
const BRANCH_COLORS = ["#2b7a5b", "#2563eb", "#c26d1f", "#7c3aed", "#c84b4b", "#0d8a9c"];

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v !== undefined && v !== null && v !== "") el.setAttribute(k, String(v));
  }
  return el;
}

function measureLines(text, maxChars = 18) {
  const raw = String(text || "(无标题)").split(/\r?\n/);
  const lines = [];
  for (const seg of raw) {
    let cur = "";
    let units = 0;
    for (const ch of seg) {
      const w = ch.charCodeAt(0) > 255 ? 1 : 0.56;
      if (units + w > maxChars && cur) {
        lines.push(cur);
        cur = ch;
        units = w;
      } else {
        cur += ch;
        units += w;
      }
    }
    lines.push(cur);
  }
  return lines.slice(0, 4);
}

function computeNodeBox(topic, depth) {
  const fontSize = depth === 0 ? 16 : depth === 1 ? 14 : 13;
  const maxChars = depth === 0 ? 16 : 20;
  const lines = measureLines(topic.title, maxChars);
  let maxUnits = 3;
  for (const line of lines) {
    let u = 0;
    for (const ch of line) u += ch.charCodeAt(0) > 255 ? 1 : 0.58;
    if (u > maxUnits) maxUnits = u;
  }
  const padX = depth === 0 ? 22 : 14;
  const padY = depth === 0 ? 12 : 8;
  const lineH = fontSize * 1.38;
  const extraBadges = (topic.notes ? 18 : 0) + (topic.href ? 18 : 0);
  const w = Math.max(depth === 0 ? 110 : 72, Math.ceil(maxUnits * fontSize + padX * 2 + extraBadges));
  const h = Math.ceil(lines.length * lineH + padY * 2 + (Array.isArray(topic.labels) && topic.labels.length > 0 ? 18 : 0));
  return { w, h, lines, fontSize, lineH };
}

export function openMindmap(container, doc, options) {
  const { keyword, highlightText } = options;
  const sheets = Array.isArray(doc?.sheets) ? doc.sheets : [];
  if (sheets.length === 0) {
    const p = document.createElement("p");
    p.className = "page-error";
    p.textContent = "思维导图无可用画布。";
    container.replaceChildren(p);
    return;
  }

  let sheetIndex = 0;
  let viewMode = "map"; // "map" | "outline"
  let zoom = 1;
  let panX = 0;
  let panY = 0;
  const collapsed = new Set();

  // Header controls
  document.querySelector("#mindmap-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "mindmap-controls";
  nav.className = "image-controls";
  nav.setAttribute("aria-label", "思维导图控制");

  const makeBtn = (label, onClick) => {
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    b.addEventListener("click", onClick);
    return b;
  };
  const zoomOutBtn = makeBtn("−", () => setZoom(zoom / 1.2));
  const zoomLabel = document.createElement("output");
  zoomLabel.className = "zoom-label";
  const zoomInBtn = makeBtn("+", () => setZoom(zoom * 1.2));
  const fitBtn = makeBtn("适合", () => fitView());
  const expandBtn = makeBtn("全部展开", () => {
    collapsed.clear();
    render();
    fitView();
  });
  const collapseBtn = makeBtn("折叠深层", () => {
    collapsed.clear();
    const walk = (node, depth, key) => {
      if (depth >= 1 && Array.isArray(node.children) && node.children.length > 0) {
        collapsed.add(key);
      }
      (node.children || []).forEach((c, i) => walk(c, depth + 1, `${key}.${i}`));
    };
    if (sheets[sheetIndex]?.root) walk(sheets[sheetIndex].root, 0, "0");
    render();
    fitView();
  });
  const modeMapBtn = makeBtn("导图", () => switchMode("map"));
  const modeOutlineBtn = makeBtn("大纲", () => switchMode("outline"));
  modeMapBtn.className = "view-toggle";
  modeOutlineBtn.className = "view-toggle";
  modeMapBtn.setAttribute("aria-pressed", "true");
  modeOutlineBtn.setAttribute("aria-pressed", "false");

  nav.append(zoomOutBtn, zoomLabel, zoomInBtn, fitBtn, expandBtn, collapseBtn, modeMapBtn, modeOutlineBtn);
  document.querySelector("header").append(nav);

  const root = document.createElement("div");
  root.className = "mindmap-view";

  const stage = document.createElement("div");
  stage.className = "mindmap-stage";

  const detailCard = document.createElement("aside");
  detailCard.className = "mindmap-detail";
  detailCard.hidden = true;

  const footer = document.createElement("div");
  footer.className = "workbook-footer";
  const tabs = document.createElement("div");
  tabs.className = "workbook-tabs";
  tabs.setAttribute("role", "tablist");
  const countLabel = document.createElement("span");
  countLabel.className = "workbook-count";
  footer.append(tabs, countLabel);
  if (sheets.length <= 1) footer.hidden = true;

  root.append(stage, detailCard, footer);
  container.replaceChildren(root);

  let currentSVG = null;
  let currentWorld = null;
  let worldBounds = { minX: 0, minY: 0, width: 800, height: 500 };

  function switchMode(mode) {
    viewMode = mode;
    modeMapBtn.setAttribute("aria-pressed", String(mode === "map"));
    modeOutlineBtn.setAttribute("aria-pressed", String(mode === "outline"));
    zoomOutBtn.hidden = mode !== "map";
    zoomLabel.hidden = mode !== "map";
    zoomInBtn.hidden = mode !== "map";
    fitBtn.hidden = mode !== "map";
    detailCard.hidden = true;
    render();
    if (mode === "map") fitView();
  }

  function applyTransform() {
    if (!currentWorld) return;
    currentWorld.setAttribute("transform", `translate(${panX} ${panY}) scale(${zoom})`);
    zoomLabel.textContent = `${Math.round(zoom * 100)}%`;
  }

  function setZoom(nextZoom) {
    const rect = stage.getBoundingClientRect();
    const cx = rect.width / 2;
    const cy = rect.height / 2;
    const clamped = Math.min(4, Math.max(0.2, nextZoom));
    const factor = clamped / zoom;
    panX = cx - (cx - panX) * factor;
    panY = cy - (cy - panY) * factor;
    zoom = clamped;
    applyTransform();
  }

  function fitView() {
    if (viewMode !== "map") return;
    const rect = stage.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;
    const pad = 40;
    const scaleX = (rect.width - pad * 2) / Math.max(100, worldBounds.width);
    const scaleY = (rect.height - pad * 2) / Math.max(80, worldBounds.height);
    zoom = Math.min(1.25, Math.max(0.25, Math.min(scaleX, scaleY)));
    panX = (rect.width - worldBounds.width * zoom) / 2 - worldBounds.minX * zoom;
    panY = (rect.height - worldBounds.height * zoom) / 2 - worldBounds.minY * zoom;
    applyTransform();
  }

  function showNodeDetail(topic) {
    if (!topic.notes && (!topic.labels || topic.labels.length === 0) && !topic.href) {
      detailCard.hidden = true;
      return;
    }
    const frag = document.createDocumentFragment();
    const header = document.createElement("div");
    header.className = "mindmap-detail-head";
    const h = document.createElement("strong");
    h.textContent = topic.title;
    const close = document.createElement("button");
    close.type = "button";
    close.className = "archive-mini-btn";
    close.textContent = "×";
    close.addEventListener("click", () => { detailCard.hidden = true; });
    header.append(h, close);
    frag.append(header);

    if (Array.isArray(topic.labels) && topic.labels.length > 0) {
      const wrap = document.createElement("div");
      wrap.className = "mindmap-detail-labels";
      for (const lbl of topic.labels) {
        const chip = document.createElement("span");
        chip.textContent = lbl;
        wrap.append(chip);
      }
      frag.append(wrap);
    }
    if (topic.notes) {
      const note = document.createElement("p");
      note.className = "mindmap-detail-note";
      note.textContent = topic.notes;
      frag.append(note);
    }
    if (topic.href) {
      const link = document.createElement("a");
      link.href = topic.href;
      link.target = "_blank";
      link.rel = "noopener noreferrer";
      link.className = "archive-open-link";
      link.textContent = topic.href;
      frag.append(link);
    }
    detailCard.replaceChildren(frag);
    detailCard.hidden = false;
  }

  function layoutSubtree(topic, depth, key, dir, color) {
    const box = computeNodeBox(topic, depth);
    const isCollapsed = collapsed.has(key);
    const rawChildren = Array.isArray(topic.children) ? topic.children : [];
    const childLayouts = isCollapsed
      ? []
      : rawChildren.map((c, idx) => layoutSubtree(c, depth + 1, `${key}.${idx}`, dir, color));

    const vGap = 14;
    let childrenH = 0;
    for (let i = 0; i < childLayouts.length; i++) {
      childrenH += childLayouts[i].subH + (i > 0 ? vGap : 0);
    }
    const subH = Math.max(box.h, childrenH);
    return {
      topic,
      depth,
      key,
      dir,
      color,
      box,
      collapsed: isCollapsed,
      totalChildren: rawChildren.length,
      children: childLayouts,
      subH,
      x: 0,
      y: 0,
    };
  }

  function positionSubtree(node, x, centerY) {
    node.x = x;
    node.y = centerY - node.box.h / 2;
    if (node.children.length === 0) return;
    const hGap = node.depth === 0 ? 54 : 38;
    const vGap = 14;
    let totalH = 0;
    for (let i = 0; i < node.children.length; i++) {
      totalH += node.children[i].subH + (i > 0 ? vGap : 0);
    }
    let cursorY = centerY - totalH / 2;
    for (const child of node.children) {
      const childCenterY = cursorY + child.subH / 2;
      const childX = child.dir >= 0 ? x + node.box.w + hGap : x - hGap - child.box.w;
      positionSubtree(child, childX, childCenterY);
      cursorY += child.subH + vGap;
    }
  }

  function renderSVGMap(sheet) {
    const rootTopic = sheet.root;
    const rootBox = computeNodeBox(rootTopic, 0);
    const topChildren = Array.isArray(rootTopic.children) ? rootTopic.children : [];
    const rightCount = topChildren.length <= 2 ? topChildren.length : Math.ceil(topChildren.length / 2);

    const rightSubs = [];
    const leftSubs = [];
    topChildren.forEach((child, idx) => {
      const color = BRANCH_COLORS[idx % BRANCH_COLORS.length];
      const dir = idx < rightCount ? 1 : -1;
      const laid = layoutSubtree(child, 1, `0.${idx}`, dir, color);
      if (dir > 0) rightSubs.push(laid);
      else leftSubs.push(laid);
    });

    const rootNode = {
      topic: rootTopic,
      depth: 0,
      key: "0",
      dir: 0,
      color: "#1e2936",
      box: rootBox,
      collapsed: false,
      totalChildren: topChildren.length,
      children: [...rightSubs, ...leftSubs],
      x: -rootBox.w / 2,
      y: -rootBox.h / 2,
    };

    const placeSide = (subs, dir) => {
      const vGap = 20;
      const hGap = 56;
      let totalH = 0;
      for (let i = 0; i < subs.length; i++) totalH += subs[i].subH + (i > 0 ? vGap : 0);
      let cursorY = -totalH / 2;
      for (const sub of subs) {
        const cy = cursorY + sub.subH / 2;
        const x = dir > 0 ? rootNode.x + rootBox.w + hGap : rootNode.x - hGap - sub.box.w;
        positionSubtree(sub, x, cy);
        cursorY += sub.subH + vGap;
      }
    };
    placeSide(rightSubs, 1);
    placeSide(leftSubs, -1);

    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    let nodeCount = 0;
    const walkBounds = n => {
      nodeCount++;
      minX = Math.min(minX, n.x - 20);
      minY = Math.min(minY, n.y - 20);
      maxX = Math.max(maxX, n.x + n.box.w + 20);
      maxY = Math.max(maxY, n.y + n.box.h + 20);
      for (const c of n.children) walkBounds(c);
    };
    walkBounds(rootNode);
    worldBounds = { minX, minY, width: Math.max(200, maxX - minX), height: Math.max(120, maxY - minY) };
    countLabel.textContent = `${sheets.length} 张画布 · ${nodeCount} 个节点`;

    const svg = svgEl("svg", { class: "mindmap-svg", width: "100%", height: "100%" });
    const world = svgEl("g");
    const edgeLayer = svgEl("g");
    const nodeLayer = svgEl("g");
    world.append(edgeLayer, nodeLayer);
    svg.append(world);

    const drawNode = (node, parent) => {
      if (parent) {
        const sx = node.dir > 0 ? parent.x + parent.box.w : parent.x;
        const sy = parent.y + parent.box.h / 2;
        const tx = node.dir > 0 ? node.x : node.x + node.box.w;
        const ty = node.y + node.box.h / 2;
        const midX = (sx + tx) / 2;
        const d = `M ${sx} ${sy} C ${midX} ${sy}, ${midX} ${ty}, ${tx} ${ty}`;
        edgeLayer.append(svgEl("path", {
          d,
          fill: "none",
          stroke: node.color,
          "stroke-width": node.depth === 1 ? 2.4 : 1.6,
          "stroke-dasharray": node.topic.detached ? "5 4" : undefined,
          opacity: 0.82,
        }));
      }

      const g = svgEl("g", { class: "mindmap-node" });
      const matched = keyword && String(node.topic.title || "").includes(keyword);
      const fill = node.depth === 0
        ? "#1f5f46"
        : matched
          ? "#fff3a6"
          : node.depth === 1
            ? "#ffffff"
            : "#f8fafc";
      const stroke = node.depth === 0 ? "#184b37" : node.color;
      const textFill = node.depth === 0 ? "#ffffff" : "#1e2936";

      g.append(svgEl("rect", {
        x: node.x,
        y: node.y,
        width: node.box.w,
        height: node.box.h,
        rx: node.depth === 0 ? 12 : 8,
        fill,
        stroke,
        "stroke-width": node.depth <= 1 ? 2 : 1.3,
      }));

      const hasLabels = Array.isArray(node.topic.labels) && node.topic.labels.length > 0;
      const textBlockH = node.box.lines.length * node.box.lineH;
      const startY = node.y + (node.box.h - (hasLabels ? 16 : 0) - textBlockH) / 2 + node.box.fontSize * 0.88;
      node.box.lines.forEach((line, idx) => {
        const t = svgEl("text", {
          x: node.x + (node.depth === 0 ? 20 : 12),
          y: startY + idx * node.box.lineH,
          "font-size": node.box.fontSize,
          "font-weight": node.depth <= 1 ? "600" : "400",
          fill: textFill,
        });
        t.textContent = line;
        g.append(t);
      });

      if (hasLabels) {
        const lblText = svgEl("text", {
          x: node.x + 12,
          y: node.y + node.box.h - 6,
          "font-size": 10.5,
          fill: node.depth === 0 ? "#d1fae5" : node.color,
        });
        lblText.textContent = node.topic.labels.map(l => `#${l}`).join(" ");
        g.append(lblText);
      }

      if (node.topic.notes || node.topic.href) {
        const dot = svgEl("circle", {
          cx: node.x + node.box.w - 10,
          cy: node.y + 10,
          r: 4,
          fill: node.depth === 0 ? "#fbbf24" : node.color,
        });
        g.append(dot);
      }

      g.addEventListener("click", () => showNodeDetail(node.topic));

      // Collapse / expand toggle button on non-root parents
      if (node.depth > 0 && node.totalChildren > 0) {
        const bx = node.dir > 0 ? node.x + node.box.w : node.x;
        const by = node.y + node.box.h / 2;
        const btnG = svgEl("g", { class: "mindmap-toggle" });
        btnG.append(svgEl("circle", { cx: bx, cy: by, r: 8.5, fill: "#fff", stroke: node.color, "stroke-width": 1.5 }));
        const txt = svgEl("text", {
          x: bx,
          y: by + 3.5,
          "text-anchor": "middle",
          "font-size": node.collapsed ? 9.5 : 12,
          "font-weight": "700",
          fill: node.color,
        });
        txt.textContent = node.collapsed ? String(node.totalChildren) : "−";
        btnG.append(txt);
        btnG.addEventListener("click", event => {
          event.stopPropagation();
          if (collapsed.has(node.key)) collapsed.delete(node.key);
          else collapsed.add(node.key);
          render();
        });
        g.append(btnG);
      }

      nodeLayer.append(g);
      for (const child of node.children) drawNode(child, node);
    };
    drawNode(rootNode, null);

    // Drag to pan + wheel zoom
    let dragging = false;
    let startX = 0;
    let startY = 0;
    svg.addEventListener("pointerdown", event => {
      if (event.target.closest(".mindmap-toggle")) return;
      dragging = true;
      startX = event.clientX - panX;
      startY = event.clientY - panY;
      svg.setPointerCapture(event.pointerId);
    });
    svg.addEventListener("pointermove", event => {
      if (!dragging) return;
      panX = event.clientX - startX;
      panY = event.clientY - startY;
      applyTransform();
    });
    svg.addEventListener("pointerup", () => { dragging = false; });
    svg.addEventListener("wheel", event => {
      if (event.ctrlKey || event.metaKey) {
        event.preventDefault();
        setZoom(event.deltaY < 0 ? zoom * 1.12 : zoom / 1.12);
      } else {
        panX -= event.deltaX;
        panY -= event.deltaY;
        applyTransform();
      }
    }, { passive: false });

    currentSVG = svg;
    currentWorld = world;
    stage.replaceChildren(svg);
    applyTransform();
  }

  function renderOutline(sheet) {
    const wrap = document.createElement("div");
    wrap.className = "mindmap-outline";
    const buildList = (topic, depth) => {
      const li = document.createElement("li");
      li.className = `outline-depth-${Math.min(depth, 4)}`;
      const title = document.createElement("div");
      title.className = "outline-title";
      title.textContent = topic.title;
      li.append(title);
      if (Array.isArray(topic.labels) && topic.labels.length > 0) {
        const lbls = document.createElement("div");
        lbls.className = "mindmap-detail-labels";
        for (const l of topic.labels) {
          const s = document.createElement("span");
          s.textContent = l;
          lbls.append(s);
        }
        li.append(lbls);
      }
      if (topic.notes) {
        const p = document.createElement("p");
        p.className = "outline-note";
        p.textContent = topic.notes;
        li.append(p);
      }
      if (Array.isArray(topic.children) && topic.children.length > 0) {
        const ul = document.createElement("ul");
        for (const c of topic.children) ul.append(buildList(c, depth + 1));
        li.append(ul);
      }
      return li;
    };
    const rootList = document.createElement("ul");
    rootList.className = "outline-root";
    rootList.append(buildList(sheet.root, 0));
    wrap.append(rootList);
    if (typeof highlightText === "function") highlightText(wrap);
    currentSVG = null;
    currentWorld = null;
    stage.replaceChildren(wrap);
  }

  function renderTabs() {
    const frag = document.createDocumentFragment();
    sheets.forEach((s, idx) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "workbook-tab";
      btn.setAttribute("role", "tab");
      btn.setAttribute("aria-selected", String(idx === sheetIndex));
      btn.textContent = s.title || `画布 ${idx + 1}`;
      btn.addEventListener("click", () => {
        sheetIndex = idx;
        detailCard.hidden = true;
        renderTabs();
        render();
        if (viewMode === "map") fitView();
      });
      frag.append(btn);
    });
    tabs.replaceChildren(frag);
  }

  function render() {
    const sheet = sheets[sheetIndex];
    if (!sheet?.root) return;
    if (viewMode === "map") renderSVGMap(sheet);
    else renderOutline(sheet);
  }

  renderTabs();
  render();
  requestAnimationFrame(fitView);
  new ResizeObserver(() => {
    if (viewMode === "map" && currentSVG) fitView();
  }).observe(stage);
}
