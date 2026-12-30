const SVG_NS = "http://www.w3.org/2000/svg";

const bpmnSubTypeLabels = {
  userTask: "人工",
  serviceTask: "服务",
  scriptTask: "脚本",
  manualTask: "手动",
  sendTask: "发送",
  receiveTask: "接收",
  businessRuleTask: "规则",
  callActivity: "调用",
};

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v !== undefined && v !== null && v !== "") el.setAttribute(k, String(v));
  }
  return el;
}

function wrapLabelLines(label, width, fontSize) {
  const maxChars = Math.max(4, Math.floor((width - 14) / Math.max(8, fontSize * 0.88)));
  const raw = String(label || "").split(/\r?\n/);
  const out = [];
  for (const seg of raw) {
    let cur = "";
    let units = 0;
    for (const ch of seg) {
      const u = ch.charCodeAt(0) > 255 ? 1 : 0.58;
      if (units + u > maxChars && cur) {
        out.push(cur);
        cur = ch;
        units = u;
      } else {
        cur += ch;
        units += u;
      }
    }
    if (cur || out.length === 0) out.push(cur);
  }
  return out.slice(0, 6);
}

function centerOf(node) {
  return { x: node.x + node.width / 2, y: node.y + node.height / 2 };
}

function clipPointToRect(node, target) {
  const c = centerOf(node);
  const dx = target.x - c.x;
  const dy = target.y - c.y;
  if (dx === 0 && dy === 0) return c;
  const hw = Math.max(1, node.width / 2);
  const hh = Math.max(1, node.height / 2);
  const scale = Math.min(hw / Math.max(Math.abs(dx), 1e-4), hh / Math.max(Math.abs(dy), 1e-4));
  return { x: c.x + dx * scale, y: c.y + dy * scale };
}

export function openDiagram(container, doc, options) {
  const { keyword } = options;
  const pages = Array.isArray(doc?.pages) ? doc.pages : [];
  if (pages.length === 0) {
    const p = document.createElement("p");
    p.className = "page-error";
    p.textContent = "图表无可用页面。";
    container.replaceChildren(p);
    return;
  }

  let pageIndex = 0;
  let zoom = 1;
  let panX = 0;
  let panY = 0;
  let currentWorld = null;

  document.querySelector("#diagram-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "diagram-controls";
  nav.className = "image-controls";
  nav.setAttribute("aria-label", "图表视图控制");

  const typeBadge = document.createElement("span");
  typeBadge.className = "diagram-type-badge";
  typeBadge.textContent = doc.diagram_type === "bpmn" ? "BPMN 2.0" : "Draw.io";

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
  const actualBtn = makeBtn("1:1", () => setZoom(1));

  nav.append(typeBadge, zoomOutBtn, zoomLabel, zoomInBtn, fitBtn, actualBtn);
  document.querySelector("header").append(nav);

  const root = document.createElement("div");
  root.className = "mindmap-view";
  const stage = document.createElement("div");
  stage.className = "mindmap-stage diagram-stage";

  const footer = document.createElement("div");
  footer.className = "workbook-footer";
  const tabs = document.createElement("div");
  tabs.className = "workbook-tabs";
  tabs.setAttribute("role", "tablist");
  const countLabel = document.createElement("span");
  countLabel.className = "workbook-count";
  footer.append(tabs, countLabel);
  if (pages.length <= 1) footer.hidden = true;

  root.append(stage, footer);
  container.replaceChildren(root);

  function applyTransform() {
    if (!currentWorld) return;
    currentWorld.setAttribute("transform", `translate(${panX} ${panY}) scale(${zoom})`);
    zoomLabel.textContent = `${Math.round(zoom * 100)}%`;
  }

  function setZoom(nextZoom) {
    const rect = stage.getBoundingClientRect();
    const cx = rect.width / 2;
    const cy = rect.height / 2;
    const clamped = Math.min(5, Math.max(0.2, nextZoom));
    const factor = clamped / zoom;
    panX = cx - (cx - panX) * factor;
    panY = cy - (cy - panY) * factor;
    zoom = clamped;
    applyTransform();
  }

  function fitView() {
    const page = pages[pageIndex];
    if (!page) return;
    const rect = stage.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;
    const pad = 28;
    const scaleX = (rect.width - pad * 2) / Math.max(120, page.width);
    const scaleY = (rect.height - pad * 2) / Math.max(100, page.height);
    zoom = Math.min(1.5, Math.max(0.2, Math.min(scaleX, scaleY)));
    panX = (rect.width - page.width * zoom) / 2 - page.min_x * zoom;
    panY = (rect.height - page.height * zoom) / 2 - page.min_y * zoom;
    applyTransform();
  }

  function appendMultilineText(g, label, cx, cy, width, fontSize, color, bold) {
    if (!label) return;
    const lines = wrapLabelLines(label, width, fontSize);
    const lineH = fontSize * 1.32;
    const startY = cy - ((lines.length - 1) * lineH) / 2 + fontSize * 0.35;
    lines.forEach((line, idx) => {
      const t = svgEl("text", {
        x: cx,
        y: startY + idx * lineH,
        "text-anchor": "middle",
        "font-size": fontSize,
        "font-weight": bold ? "600" : "400",
        fill: color || "#1e2936",
      });
      t.textContent = line;
      g.append(t);
    });
  }

  function drawNodeShape(layer, node) {
    const g = svgEl("g");
    const matched = keyword && String(node.label || "").includes(keyword);
    const x = node.x;
    const y = node.y;
    const w = Math.max(10, node.width);
    const h = Math.max(10, node.height);
    const cx = x + w / 2;
    const cy = y + h / 2;
    const fontSize = node.font_size || 12;
    const dash = node.dashed ? "6 4" : undefined;

    switch (node.shape) {
      case "bpmn-start":
        g.append(svgEl("circle", { cx, cy, r: Math.min(w, h) / 2, fill: matched ? "#fff3a6" : "#ecfdf3", stroke: "#15803d", "stroke-width": 2 }));
        if (node.label) appendMultilineText(g, node.label, cx, y + h + 15, Math.max(90, w * 2), 11.5, "#1e2936", false);
        break;
      case "bpmn-end":
        g.append(svgEl("circle", { cx, cy, r: Math.min(w, h) / 2, fill: matched ? "#fff3a6" : "#fef2f2", stroke: "#b91c1c", "stroke-width": 3.5 }));
        if (node.label) appendMultilineText(g, node.label, cx, y + h + 15, Math.max(90, w * 2), 11.5, "#1e2936", false);
        break;
      case "bpmn-intermediate": {
        const r = Math.min(w, h) / 2;
        g.append(svgEl("circle", { cx, cy, r, fill: matched ? "#fff3a6" : "#fffbeb", stroke: "#b45309", "stroke-width": 1.8 }));
        g.append(svgEl("circle", { cx, cy, r: Math.max(2, r - 3.5), fill: "none", stroke: "#b45309", "stroke-width": 1.3 }));
        if (node.label) appendMultilineText(g, node.label, cx, y + h + 15, Math.max(90, w * 2), 11.5, "#1e2936", false);
        break;
      }
      case "bpmn-gateway-xor":
      case "bpmn-gateway-and":
      case "bpmn-gateway-or":
      case "bpmn-gateway": {
        const pts = `${cx},${y} ${x + w},${cy} ${cx},${y + h} ${x},${cy}`;
        g.append(svgEl("polygon", { points: pts, fill: matched ? "#fff3a6" : "#fef9c3", stroke: "#b45309", "stroke-width": 2 }));
        const sym = node.shape === "bpmn-gateway-xor" ? "×" : node.shape === "bpmn-gateway-and" ? "+" : node.shape === "bpmn-gateway-or" ? "○" : "";
        if (sym) {
          const sEl = svgEl("text", { x: cx, y: cy + 6, "text-anchor": "middle", "font-size": 19, "font-weight": "700", fill: "#92400e" });
          sEl.textContent = sym;
          g.append(sEl);
        }
        if (node.label) appendMultilineText(g, node.label, cx, y + h + 15, Math.max(100, w * 2), 11.5, "#1e2936", false);
        break;
      }
      case "bpmn-task": {
        g.append(svgEl("rect", {
          x, y, width: w, height: h, rx: 9,
          fill: matched ? "#fff3a6" : "#eff6ff",
          stroke: "#1d4ed8",
          "stroke-width": 1.8,
        }));
        const tag = bpmnSubTypeLabels[node.sub_type];
        if (tag) {
          const badge = svgEl("text", { x: x + 8, y: y + 14, "font-size": 9.5, "font-weight": "600", fill: "#1e40af" });
          badge.textContent = tag;
          g.append(badge);
        }
        appendMultilineText(g, node.label, cx, cy + (tag ? 4 : 0), w, 12, "#1e2936", true);
        break;
      }
      case "bpmn-pool":
      case "bpmn-lane": {
        g.append(svgEl("rect", {
          x, y, width: w, height: h,
          fill: node.shape === "bpmn-pool" ? "#f8fafc" : "#ffffff",
          stroke: "#64748b",
          "stroke-width": node.shape === "bpmn-pool" ? 2 : 1.2,
        }));
        g.append(svgEl("rect", { x, y, width: 30, height: h, fill: "#eef2f6", stroke: "#64748b", "stroke-width": 1 }));
        if (node.label) {
          const lbl = svgEl("text", {
            x: x + 15, y: cy,
            "text-anchor": "middle",
            "dominant-baseline": "middle",
            "font-size": 12,
            "font-weight": "600",
            fill: "#334155",
            transform: `rotate(-90 ${x + 15} ${cy})`,
          });
          lbl.textContent = node.label;
          g.append(lbl);
        }
        break;
      }
      case "bpmn-subprocess":
        g.append(svgEl("rect", { x, y, width: w, height: h, rx: 10, fill: "#f8fafc", stroke: "#3b82f6", "stroke-width": 1.6, "stroke-dasharray": "5 3" }));
        if (node.label) appendMultilineText(g, node.label, cx, y + 16, w, 12, "#1e3a8a", true);
        break;
      case "bpmn-data": {
        const fold = Math.min(12, w * 0.25);
        const d = `M ${x} ${y} L ${x + w - fold} ${y} L ${x + w} ${y + fold} L ${x + w} ${y + h} L ${x} ${y + h} Z M ${x + w - fold} ${y} L ${x + w - fold} ${y + fold} L ${x + w} ${y + fold}`;
        g.append(svgEl("path", { d, fill: matched ? "#fff3a6" : "#f8fafc", stroke: "#475569", "stroke-width": 1.5 }));
        if (node.label) appendMultilineText(g, node.label, cx, y + h + 14, Math.max(90, w * 2), 11, "#1e2936", false);
        break;
      }
      case "bpmn-annotation": {
        const d = `M ${x + 12} ${y} L ${x} ${y} L ${x} ${y + h} L ${x + 12} ${y + h}`;
        g.append(svgEl("path", { d, fill: "none", stroke: "#64748b", "stroke-width": 1.6 }));
        appendMultilineText(g, node.label, cx + 4, cy, w - 8, 11.5, "#334155", false);
        break;
      }
      case "ellipse":
        g.append(svgEl("ellipse", {
          cx, cy, rx: w / 2, ry: h / 2,
          fill: matched ? "#fff3a6" : (node.fill || "#ffffff"),
          stroke: node.stroke || "#334155",
          "stroke-width": 1.6,
          "stroke-dasharray": dash,
        }));
        appendMultilineText(g, node.label, cx, cy, w * 0.85, fontSize, node.font_color, node.bold);
        break;
      case "diamond": {
        const pts = `${cx},${y} ${x + w},${cy} ${cx},${y + h} ${x},${cy}`;
        g.append(svgEl("polygon", {
          points: pts,
          fill: matched ? "#fff3a6" : (node.fill || "#ffffff"),
          stroke: node.stroke || "#334155",
          "stroke-width": 1.6,
          "stroke-dasharray": dash,
        }));
        appendMultilineText(g, node.label, cx, cy, w * 0.72, fontSize, node.font_color, node.bold);
        break;
      }
      case "cylinder": {
        const ry = Math.min(12, h * 0.22);
        const body = `M ${x} ${y + ry} L ${x} ${y + h - ry} A ${w / 2} ${ry} 0 0 0 ${x + w} ${y + h - ry} L ${x + w} ${y + ry}`;
        g.append(svgEl("path", { d: body, fill: matched ? "#fff3a6" : (node.fill || "#ffffff"), stroke: node.stroke || "#334155", "stroke-width": 1.6 }));
        g.append(svgEl("ellipse", { cx, cy: y + ry, rx: w / 2, ry, fill: matched ? "#fff3a6" : (node.fill || "#f8fafc"), stroke: node.stroke || "#334155", "stroke-width": 1.6 }));
        appendMultilineText(g, node.label, cx, cy + ry * 0.4, w, fontSize, node.font_color, node.bold);
        break;
      }
      case "parallelogram": {
        const skew = Math.min(20, w * 0.18);
        const pts = `${x + skew},${y} ${x + w},${y} ${x + w - skew},${y + h} ${x},${y + h}`;
        g.append(svgEl("polygon", { points: pts, fill: matched ? "#fff3a6" : (node.fill || "#ffffff"), stroke: node.stroke || "#334155", "stroke-width": 1.6, "stroke-dasharray": dash }));
        appendMultilineText(g, node.label, cx, cy, w - skew * 2, fontSize, node.font_color, node.bold);
        break;
      }
      case "swimlane": {
        const hdrH = Math.min(28, h * 0.3);
        g.append(svgEl("rect", { x, y, width: w, height: h, rx: 4, fill: node.fill || "#f8fafc", stroke: node.stroke || "#64748b", "stroke-width": 1.6 }));
        g.append(svgEl("rect", { x, y, width: w, height: hdrH, rx: 4, fill: node.fill || "#e2e8f0", stroke: node.stroke || "#64748b", "stroke-width": 1.4 }));
        appendMultilineText(g, node.label, cx, y + hdrH / 2, w, fontSize, node.font_color, true);
        break;
      }
      case "text":
        appendMultilineText(g, node.label, cx, cy, w, fontSize, node.font_color, node.bold);
        break;
      default:
        g.append(svgEl("rect", {
          x, y, width: w, height: h,
          rx: node.shape === "rounded" || node.shape === "cloud" ? 8 : 2,
          fill: matched ? "#fff3a6" : (node.fill || "#ffffff"),
          stroke: node.stroke || "#334155",
          "stroke-width": 1.6,
          "stroke-dasharray": dash,
        }));
        appendMultilineText(g, node.label, cx, cy, w, fontSize, node.font_color, node.bold);
    }
    layer.append(g);
  }

  function drawEdge(layer, edge, nodeMap) {
    let pts = Array.isArray(edge.points) ? edge.points.slice() : [];
    const srcNode = edge.source ? nodeMap.get(edge.source) : null;
    const tgtNode = edge.target ? nodeMap.get(edge.target) : null;

    if (pts.length < 2 && srcNode && tgtNode) {
      const start = clipPointToRect(srcNode, centerOf(tgtNode));
      const end = clipPointToRect(tgtNode, centerOf(srcNode));
      pts = [start, ...pts, end];
    } else if (pts.length >= 2 && srcNode && tgtNode && doc.diagram_type === "drawio") {
      // Draw.io Array points are intermediate waypoints between source and target.
      const start = clipPointToRect(srcNode, pts[0]);
      const end = clipPointToRect(tgtNode, pts[pts.length - 1]);
      pts = [start, ...pts, end];
    }
    if (pts.length < 2) return;

    let d = `M ${pts[0].x} ${pts[0].y}`;
    if (edge.curved && pts.length === 3) {
      d += ` Q ${pts[1].x} ${pts[1].y} ${pts[2].x} ${pts[2].y}`;
    } else {
      for (let i = 1; i < pts.length; i++) {
        d += ` L ${pts[i].x} ${pts[i].y}`;
      }
    }

    const attrs = {
      d,
      fill: "none",
      stroke: edge.stroke || "#334155",
      "stroke-width": 1.6,
      "stroke-dasharray": edge.dashed ? "5 4" : undefined,
    };
    if (edge.arrow_end === "classic") attrs["marker-end"] = "url(#diag-arrow-classic)";
    else if (edge.arrow_end === "open") attrs["marker-end"] = "url(#diag-arrow-open)";
    if (edge.arrow_start === "circle") attrs["marker-start"] = "url(#diag-start-circle)";
    layer.append(svgEl("path", attrs));

    if (edge.label) {
      const midIdx = Math.floor(pts.length / 2);
      const p1 = pts[midIdx - 1];
      const p2 = pts[midIdx];
      const mx = (p1.x + p2.x) / 2;
      const my = (p1.y + p2.y) / 2;
      const lblW = Math.max(30, edge.label.length * 10 + 12);
      layer.append(svgEl("rect", {
        x: mx - lblW / 2,
        y: my - 10,
        width: lblW,
        height: 18,
        rx: 4,
        fill: "#ffffff",
        opacity: 0.9,
      }));
      const txt = svgEl("text", {
        x: mx,
        y: my + 3,
        "text-anchor": "middle",
        "font-size": 11,
        fill: "#334155",
      });
      txt.textContent = edge.label;
      layer.append(txt);
    }
  }

  function renderPage() {
    const page = pages[pageIndex];
    if (!page) return;
    countLabel.textContent = `${pages.length} 页 · ${(page.nodes || []).length} 个节点 · ${(page.edges || []).length} 条连线`;

    const svg = svgEl("svg", { class: "mindmap-svg", width: "100%", height: "100%" });
    const defs = svgEl("defs");

    const mkClassic = svgEl("marker", { id: "diag-arrow-classic", viewBox: "0 0 10 10", refX: 9, refY: 5, markerWidth: 7, markerHeight: 7, orient: "auto-start-reverse" });
    mkClassic.append(svgEl("path", { d: "M 0 1 L 10 5 L 0 9 z", fill: "#334155" }));

    const mkOpen = svgEl("marker", { id: "diag-arrow-open", viewBox: "0 0 10 10", refX: 9, refY: 5, markerWidth: 8, markerHeight: 8, orient: "auto" });
    mkOpen.append(svgEl("path", { d: "M 1 1 L 9 5 L 1 9", fill: "none", stroke: "#334155", "stroke-width": 1.6 }));

    const mkCircle = svgEl("marker", { id: "diag-start-circle", viewBox: "0 0 10 10", refX: 5, refY: 5, markerWidth: 6, markerHeight: 6 });
    mkCircle.append(svgEl("circle", { cx: 5, cy: 5, r: 3.5, fill: "#fff", stroke: "#334155", "stroke-width": 1.5 }));

    defs.append(mkClassic, mkOpen, mkCircle);
    svg.append(defs);

    const world = svgEl("g");
    const bgLayer = svgEl("g");
    const containerLayer = svgEl("g");
    const edgeLayer = svgEl("g");
    const nodeLayer = svgEl("g");

    bgLayer.append(svgEl("rect", {
      x: page.min_x,
      y: page.min_y,
      width: page.width,
      height: page.height,
      rx: 8,
      fill: "#ffffff",
      stroke: "#dbe3ec",
      "stroke-width": 1,
    }));

    const nodeMap = new Map();
    for (const node of page.nodes || []) {
      nodeMap.set(node.id, node);
      drawNodeShape(node.is_container ? containerLayer : nodeLayer, node);
    }
    for (const edge of page.edges || []) {
      drawEdge(edgeLayer, edge, nodeMap);
    }

    world.append(bgLayer, containerLayer, edgeLayer, nodeLayer);
    svg.append(world);

    let dragging = false;
    let startX = 0;
    let startY = 0;
    svg.addEventListener("pointerdown", event => {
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

    currentWorld = world;
    stage.replaceChildren(svg);
    fitView();
  }

  function renderTabs() {
    const frag = document.createDocumentFragment();
    pages.forEach((p, idx) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "workbook-tab";
      btn.setAttribute("role", "tab");
      btn.setAttribute("aria-selected", String(idx === pageIndex));
      btn.textContent = p.name || `页面 ${idx + 1}`;
      btn.addEventListener("click", () => {
        pageIndex = idx;
        renderTabs();
        renderPage();
      });
      frag.append(btn);
    });
    tabs.replaceChildren(frag);
  }

  renderTabs();
  renderPage();
  new ResizeObserver(fitView).observe(stage);
}
