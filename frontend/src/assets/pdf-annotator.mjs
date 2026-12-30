const SVG_NS = "http://www.w3.org/2000/svg";

const HIGHLIGHT_COLORS = [
  { name: "荧光黄", value: "#fef08a" },
  { name: "薄荷绿", value: "#6ee7b7" },
  { name: "天空蓝", value: "#7dd3fc" },
  { name: "樱花粉", value: "#fbcfe8" },
  { name: "珊瑚红", value: "#fb7185" },
];

const INK_COLORS = [
  { name: "深黑", value: "#0f172a" },
  { name: "红色", value: "#ef4444" },
  { name: "蓝色", value: "#2563eb" },
  { name: "绿色", value: "#16a34a" },
  { name: "橙色", value: "#f59e0b" },
];

function clamp01(v) {
  return Math.max(0, Math.min(1, v));
}

function normRotation(rot) {
  return ((rot % 360) + 360) % 360;
}

function viewToBase(vx, vy, rot) {
  switch (normRotation(rot)) {
    case 90:
      return { x: clamp01(vy), y: clamp01(1 - vx) };
    case 180:
      return { x: clamp01(1 - vx), y: clamp01(1 - vy) };
    case 270:
      return { x: clamp01(1 - vy), y: clamp01(vx) };
    default:
      return { x: clamp01(vx), y: clamp01(vy) };
  }
}

function baseToView(bx, by, rot) {
  switch (normRotation(rot)) {
    case 90:
      return { x: clamp01(1 - by), y: clamp01(bx) };
    case 180:
      return { x: clamp01(1 - bx), y: clamp01(1 - by) };
    case 270:
      return { x: clamp01(by), y: clamp01(1 - bx) };
    default:
      return { x: clamp01(bx), y: clamp01(by) };
  }
}

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, String(v));
  }
  return el;
}

function pointsToPath(points, rot) {
  if (!points || points.length === 0) return "";
  const mapped = points.map(p => baseToView(p.x, p.y, rot));
  if (mapped.length === 1) {
    const x = (mapped[0].x * 1000).toFixed(1);
    const y = (mapped[0].y * 1000).toFixed(1);
    return `M ${x} ${y} L ${(Number(x) + 0.5).toFixed(1)} ${y}`;
  }
  let d = `M ${(mapped[0].x * 1000).toFixed(1)} ${(mapped[0].y * 1000).toFixed(1)}`;
  for (let i = 1; i < mapped.length; i++) {
    const prev = mapped[i - 1];
    const curr = mapped[i];
    const mx = (((prev.x + curr.x) / 2) * 1000).toFixed(1);
    const my = (((prev.y + curr.y) / 2) * 1000).toFixed(1);
    d += ` Q ${(prev.x * 1000).toFixed(1)} ${(prev.y * 1000).toFixed(1)} ${mx} ${my}`;
  }
  const last = mapped[mapped.length - 1];
  d += ` L ${(last.x * 1000).toFixed(1)} ${(last.y * 1000).toFixed(1)}`;
  return d;
}

/**
 * In-session PDF annotation overlay controller with anchored floating popover
 * controls (preset swatches + native color picker + continuous sliders for
 * stroke width / font size / opacity + show-all toggle).
 */
export function createPDFAnnotator({ stageWrap, anchorButtons = {}, getRotation, getActivePage, onToolChange }) {
  let activeTool = null; // null | "highlight" | "text" | "draw" | "image"
  let popoverOpen = false;
  let showAnnotations = true;
  let nextID = 1;
  const pageStore = new Map(); // pageIndex -> Annotation[]
  const mountedLayers = new Map(); // pageIndex -> { layer, slot }
  const history = []; // { type: "add" | "remove", pageIndex, item }
  const objectURLs = new Set();

  const prefs = {
    highlightColor: HIGHLIGHT_COLORS[0].value,
    highlightSize: 24,
    drawColor: INK_COLORS[0].value,
    drawSize: 4,
    drawOpacity: 100,
    textColor: INK_COLORS[0].value,
    textSize: 16,
  };

  let pendingImage = null; // { src, aspect }

  // Hidden local image input (stays in browser memory, never uploaded).
  const fileInput = document.createElement("input");
  fileInput.type = "file";
  fileInput.accept = "image/png,image/jpeg,image/webp,image/gif";
  fileInput.hidden = true;
  stageWrap.append(fileInput);

  // Floating popover anchored beneath the active tool button.
  const popover = document.createElement("div");
  popover.className = "pdf-anno-popover";
  popover.setAttribute("role", "dialog");
  popover.setAttribute("aria-label", "批注工具设置");
  popover.hidden = true;

  const arrow = document.createElement("span");
  arrow.className = "pdf-anno-arrow";
  arrow.setAttribute("aria-hidden", "true");

  const popBody = document.createElement("div");
  popBody.className = "pdf-anno-pop-body";

  const popFooter = document.createElement("div");
  popFooter.className = "pdf-anno-pop-footer";

  const undoBtn = document.createElement("button");
  undoBtn.type = "button";
  undoBtn.className = "pdf-anno-foot-btn";
  undoBtn.textContent = "撤销";
  undoBtn.title = "撤销上一步 (Ctrl/Cmd+Z)";

  const clearPageBtn = document.createElement("button");
  clearPageBtn.type = "button";
  clearPageBtn.className = "pdf-anno-foot-btn";
  clearPageBtn.textContent = "清空本页";

  const exitBtn = document.createElement("button");
  exitBtn.type = "button";
  exitBtn.className = "pdf-anno-foot-exit";
  exitBtn.textContent = "关闭";
  exitBtn.title = "关闭批注工具 (Esc)";

  popFooter.append(undoBtn, clearPageBtn, exitBtn);
  popover.append(arrow, popBody, popFooter);
  document.body.append(popover);

  function itemsOf(pageIndex) {
    let list = pageStore.get(pageIndex);
    if (!list) {
      list = [];
      pageStore.set(pageIndex, list);
    }
    return list;
  }

  function pushAdd(pageIndex, item) {
    itemsOf(pageIndex).push(item);
    history.push({ type: "add", pageIndex, item });
    updateFooterControls();
  }

  function removeItem(pageIndex, id) {
    const list = itemsOf(pageIndex);
    const idx = list.findIndex(entry => entry.id === id);
    if (idx < 0) return;
    const [removed] = list.splice(idx, 1);
    history.push({ type: "remove", pageIndex, item: removed });
    rerenderPage(pageIndex);
    updateFooterControls();
  }

  function undo() {
    const last = history.pop();
    if (!last) return;
    const list = itemsOf(last.pageIndex);
    if (last.type === "add") {
      const idx = list.findIndex(entry => entry.id === last.item.id);
      if (idx >= 0) list.splice(idx, 1);
    } else if (last.type === "remove") {
      list.push(last.item);
    }
    rerenderPage(last.pageIndex);
    updateFooterControls();
  }

  function clearPage(pageIndex) {
    const list = itemsOf(pageIndex);
    if (list.length === 0) return;
    while (list.length > 0) {
      const removed = list.pop();
      history.push({ type: "remove", pageIndex, item: removed });
    }
    rerenderPage(pageIndex);
    updateFooterControls();
  }

  function updateFooterControls() {
    undoBtn.disabled = history.length === 0;
    const cur = getActivePage();
    clearPageBtn.disabled = itemsOf(cur).length === 0;
  }

  function syncLayerState() {
    for (const { layer } of mountedLayers.values()) {
      layer.dataset.tool = activeTool || "";
      layer.classList.toggle("is-hidden-annos", !showAnnotations);
    }
  }

  function positionPopover() {
    if (!popoverOpen || !activeTool) return;
    const btn = anchorButtons[activeTool];
    if (!btn) return;
    const btnRect = btn.getBoundingClientRect();
    const popW = popover.offsetWidth || 256;
    const margin = 10;
    const anchorCenter = btnRect.left + btnRect.width / 2;
    const left = Math.min(window.innerWidth - popW - margin, Math.max(margin, anchorCenter - popW / 2));
    const top = btnRect.bottom + 8;
    popover.style.left = `${Math.round(left)}px`;
    popover.style.top = `${Math.round(top)}px`;
    const arrowLeft = Math.min(popW - 18, Math.max(18, anchorCenter - left));
    arrow.style.left = `${Math.round(arrowLeft)}px`;
  }

  function setPopoverOpen(open) {
    popoverOpen = Boolean(open && activeTool);
    popover.hidden = !popoverOpen;
    if (popoverOpen) {
      rebuildPopover();
      requestAnimationFrame(positionPopover);
    }
  }

  function createColorSection(labelText, palette, currentColor, onSelect) {
    const section = document.createElement("div");
    section.className = "pdf-anno-section";

    const label = document.createElement("div");
    label.className = "pdf-anno-label";
    label.textContent = labelText;

    const row = document.createElement("div");
    row.className = "pdf-anno-swatches";

    const isPreset = palette.some(p => p.value.toLowerCase() === currentColor.toLowerCase());

    for (const swatch of palette) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "pdf-anno-swatch";
      btn.style.backgroundColor = swatch.value;
      btn.title = swatch.name;
      btn.setAttribute("aria-label", swatch.name);
      btn.setAttribute("aria-pressed", String(currentColor.toLowerCase() === swatch.value.toLowerCase()));
      btn.addEventListener("click", () => {
        onSelect(swatch.value);
        rebuildPopover();
      });
      row.append(btn);
    }

    // Custom color picker swatch
    const pickerLabel = document.createElement("label");
    pickerLabel.className = "pdf-anno-color-picker";
    pickerLabel.title = "从调色板自定义颜色";
    pickerLabel.dataset.active = String(!isPreset);
    if (!isPreset) {
      pickerLabel.style.background = currentColor;
    }

    const colorInput = document.createElement("input");
    colorInput.type = "color";
    colorInput.value = currentColor;
    colorInput.setAttribute("aria-label", "自定义颜色");
    colorInput.addEventListener("input", () => {
      onSelect(colorInput.value);
      pickerLabel.dataset.active = "true";
      pickerLabel.style.background = colorInput.value;
      for (const b of row.querySelectorAll(".pdf-anno-swatch")) {
        b.setAttribute("aria-pressed", "false");
      }
    });
    pickerLabel.append(colorInput);
    row.append(pickerLabel);

    section.append(label, row);
    return section;
  }

  function createSliderSection({ labelText, min, max, step, value, unit = "", dots = false, onChange }) {
    const section = document.createElement("div");
    section.className = "pdf-anno-section";

    const head = document.createElement("div");
    head.className = "pdf-anno-slider-head";
    const label = document.createElement("span");
    label.className = "pdf-anno-label";
    label.textContent = labelText;
    const valOut = document.createElement("output");
    valOut.className = "pdf-anno-value";
    valOut.textContent = `${value}${unit}`;
    head.append(label, valOut);

    const track = document.createElement("div");
    track.className = "pdf-anno-slider-row";

    if (dots) {
      const smallDot = document.createElement("span");
      smallDot.className = "pdf-anno-dot is-small";
      smallDot.setAttribute("aria-hidden", "true");
      track.append(smallDot);
    }

    const input = document.createElement("input");
    input.type = "range";
    input.className = "pdf-anno-range";
    input.min = String(min);
    input.max = String(max);
    input.step = String(step);
    input.value = String(value);
    input.setAttribute("aria-label", labelText);
    input.addEventListener("input", () => {
      const num = Number(input.value);
      valOut.textContent = `${num}${unit}`;
      onChange(num);
    });
    track.append(input);

    if (dots) {
      const bigDot = document.createElement("span");
      bigDot.className = "pdf-anno-dot is-big";
      bigDot.setAttribute("aria-hidden", "true");
      track.append(bigDot);
    }

    section.append(head, track);
    return section;
  }

  function createShowAllToggle() {
    const row = document.createElement("label");
    row.className = "pdf-anno-toggle-row";

    const text = document.createElement("span");
    text.textContent = "显示全部批注";

    const toggle = document.createElement("input");
    toggle.type = "checkbox";
    toggle.className = "pdf-anno-switch";
    toggle.checked = showAnnotations;
    toggle.addEventListener("change", () => {
      showAnnotations = toggle.checked;
      syncLayerState();
    });

    row.append(text, toggle);
    return row;
  }

  function rebuildPopover() {
    popBody.replaceChildren();
    if (!activeTool) return;

    if (activeTool === "highlight") {
      popBody.append(
        createColorSection("高亮色", HIGHLIGHT_COLORS, prefs.highlightColor, c => { prefs.highlightColor = c; }),
        createSliderSection({
          labelText: "粗细",
          min: 10,
          max: 56,
          step: 2,
          value: prefs.highlightSize,
          unit: "px",
          dots: true,
          onChange: v => { prefs.highlightSize = v; },
        }),
        createShowAllToggle(),
      );
    } else if (activeTool === "text") {
      popBody.append(
        createColorSection("颜色", INK_COLORS, prefs.textColor, c => { prefs.textColor = c; }),
        createSliderSection({
          labelText: "字号",
          min: 10,
          max: 42,
          step: 1,
          value: prefs.textSize,
          unit: "px",
          onChange: v => { prefs.textSize = v; },
        }),
        createShowAllToggle(),
      );
    } else if (activeTool === "draw") {
      popBody.append(
        createColorSection("颜色", INK_COLORS, prefs.drawColor, c => { prefs.drawColor = c; }),
        createSliderSection({
          labelText: "粗细",
          min: 1,
          max: 24,
          step: 0.5,
          value: prefs.drawSize,
          unit: "px",
          onChange: v => { prefs.drawSize = v; },
        }),
        createSliderSection({
          labelText: "不透明度",
          min: 15,
          max: 100,
          step: 5,
          value: prefs.drawOpacity,
          unit: "%",
          onChange: v => { prefs.drawOpacity = v; },
        }),
        createShowAllToggle(),
      );
    } else if (activeTool === "image") {
      const pickBtn = document.createElement("button");
      pickBtn.type = "button";
      pickBtn.className = "pdf-anno-pick-btn";
      pickBtn.textContent = pendingImage ? "更换本地图片" : "选择本地图片";
      pickBtn.addEventListener("click", () => {
        fileInput.value = "";
        fileInput.click();
      });

      const tip = document.createElement("p");
      tip.className = "pdf-anno-pop-tip";
      tip.textContent = pendingImage
        ? "已选中图片，点击页面任意处放置，拖动右下角可缩放"
        : "图片仅保存在当前浏览器会话中，不上传服务器";

      popBody.append(pickBtn, tip, createShowAllToggle());
    }

    updateFooterControls();
  }

  function pruneEmptyTextNotes(keepID = null) {
    const affected = new Set();
    for (const [pageIdx, list] of pageStore.entries()) {
      for (let i = list.length - 1; i >= 0; i--) {
        const entry = list[i];
        if (entry.kind === "text" && entry.id !== keepID && !(entry.text || "").trim()) {
          list.splice(i, 1);
          for (let h = history.length - 1; h >= 0; h--) {
            if (history[h].item?.id === entry.id) history.splice(h, 1);
          }
          affected.add(pageIdx);
        }
      }
    }
    for (const pageIdx of affected) {
      rerenderPage(pageIdx);
    }
    if (affected.size > 0) updateFooterControls();
  }

  function setTool(tool) {
    pruneEmptyTextNotes();
    if (!tool) {
      activeTool = null;
      setPopoverOpen(false);
      syncLayerState();
      onToolChange?.(null);
      return;
    }
    if (activeTool === tool) {
      // Clicking an active tool whose popover was collapsed reopens settings;
      // clicking again while settings are already open exits the tool cleanly.
      if (!popoverOpen) {
        setPopoverOpen(true);
      } else {
        activeTool = null;
        setPopoverOpen(false);
        syncLayerState();
        onToolChange?.(null);
      }
      return;
    }
    activeTool = tool;
    if (!showAnnotations) {
      showAnnotations = true;
    }
    syncLayerState();
    onToolChange?.(activeTool);
    setPopoverOpen(true);
    if (activeTool === "image" && !pendingImage) {
      fileInput.value = "";
      fileInput.click();
    }
  }

  function insertImageOnPage(pageIndex, viewX, viewY, imgData) {
    const rot = getRotation();
    const base = viewToBase(viewX, viewY, rot);
    const widthFrac = 0.28;
    const item = {
      id: nextID++,
      kind: "image",
      x: clamp01(base.x),
      y: clamp01(base.y),
      w: widthFrac,
      aspect: imgData.aspect || 1,
      src: imgData.src,
    };
    pushAdd(pageIndex, item);
    rerenderPage(pageIndex);
  }

  fileInput.addEventListener("change", () => {
    const file = fileInput.files?.[0];
    if (!file) return;
    const url = URL.createObjectURL(file);
    objectURLs.add(url);
    const probe = new Image();
    probe.onload = () => {
      const aspect = probe.naturalWidth > 0 && probe.naturalHeight > 0
        ? probe.naturalHeight / probe.naturalWidth
        : 0.75;
      pendingImage = { src: url, aspect };
      const targetPage = getActivePage();
      insertImageOnPage(targetPage, 0.36, 0.32, pendingImage);
      setPopoverOpen(false);
    };
    probe.onerror = () => {
      URL.revokeObjectURL(url);
      objectURLs.delete(url);
    };
    probe.src = url;
  });

  undoBtn.addEventListener("click", undo);
  clearPageBtn.addEventListener("click", () => clearPage(getActivePage()));
  exitBtn.addEventListener("click", () => setTool(null));

  // Close popover, prune empty notes, & deselect notes when tapping outside.
  document.addEventListener("pointerdown", event => {
    if (!event.target.closest?.(".pdf-anno-note")) {
      const hadActiveNote = Boolean(document.querySelector(".pdf-anno-note.is-editing, .pdf-anno-note.is-selected"));
      for (const note of document.querySelectorAll(".pdf-anno-note.is-selected, .pdf-anno-note.is-editing")) {
        note.classList.remove("is-selected", "is-editing");
      }
      if (hadActiveNote) {
        pruneEmptyTextNotes();
      }
    }
    if (!popoverOpen) return;
    if (popover.contains(event.target)) return;
    for (const btn of Object.values(anchorButtons)) {
      if (btn && btn.contains(event.target)) return;
    }
    setPopoverOpen(false);
  });

  window.addEventListener("resize", () => {
    if (popoverOpen) positionPopover();
  });

  function renderTextNote(layer, pageIndex, item, rot, slot, autoFocus) {
    const pos = baseToView(item.x, item.y, rot);
    const box = document.createElement("div");
    box.className = "pdf-anno-note";
    box.style.left = `${(pos.x * 100).toFixed(2)}%`;
    box.style.top = `${(pos.y * 100).toFixed(2)}%`;
    if (typeof item.w === "number" && item.w > 0) {
      box.style.width = `${(item.w * 100).toFixed(2)}%`;
    }

    const handle = document.createElement("div");
    handle.className = "pdf-anno-note-bar";

    const grip = document.createElement("span");
    grip.className = "pdf-anno-grip";
    grip.textContent = "⋮⋮";
    grip.title = "拖动移动位置";

    // Inline quick color & font-size controls for editing an existing text note.
    const noteTools = document.createElement("div");
    noteTools.className = "pdf-anno-note-tools";

    const swatchBtns = [];
    const notePicker = document.createElement("label");
    notePicker.className = "pdf-anno-mini-picker";
    notePicker.title = "自定义文字颜色";

    const noteColorInput = document.createElement("input");
    noteColorInput.type = "color";
    noteColorInput.value = item.color;
    noteColorInput.setAttribute("aria-label", "自定义文字颜色");

    function applyNoteColor(nextColor) {
      item.color = nextColor;
      textarea.style.color = nextColor;
      noteColorInput.value = nextColor;
      const matched = INK_COLORS.some(c => c.value.toLowerCase() === nextColor.toLowerCase());
      for (const b of swatchBtns) {
        b.setAttribute("aria-pressed", String(b.dataset.color.toLowerCase() === nextColor.toLowerCase()));
      }
      notePicker.dataset.active = String(!matched);
      notePicker.style.background = matched ? "" : nextColor;
    }

    for (const c of INK_COLORS) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "pdf-anno-mini-swatch";
      btn.dataset.color = c.value;
      btn.style.backgroundColor = c.value;
      btn.title = c.name;
      btn.setAttribute("aria-label", `切换为${c.name}`);
      btn.addEventListener("pointerdown", event => {
        if (event.pointerType === "mouse") event.preventDefault();
        event.stopPropagation();
      });
      btn.addEventListener("click", event => {
        event.stopPropagation();
        applyNoteColor(c.value);
      });
      swatchBtns.push(btn);
      noteTools.append(btn);
    }

    notePicker.addEventListener("pointerdown", event => event.stopPropagation());
    noteColorInput.addEventListener("pointerdown", event => event.stopPropagation());
    noteColorInput.addEventListener("input", event => {
      event.stopPropagation();
      applyNoteColor(noteColorInput.value);
    });
    notePicker.append(noteColorInput);
    noteTools.append(notePicker);

    const fontDownBtn = document.createElement("button");
    fontDownBtn.type = "button";
    fontDownBtn.className = "pdf-anno-mini-step";
    fontDownBtn.textContent = "A−";
    fontDownBtn.title = "减小字号";

    const fontUpBtn = document.createElement("button");
    fontUpBtn.type = "button";
    fontUpBtn.className = "pdf-anno-mini-step";
    fontUpBtn.textContent = "A+";
    fontUpBtn.title = "增大字号";

    noteTools.append(fontDownBtn, fontUpBtn);

    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "pdf-anno-del";
    delBtn.textContent = "×";
    delBtn.title = "删除文字批注";
    delBtn.addEventListener("pointerdown", event => {
      if (event.pointerType === "mouse") event.preventDefault();
      event.stopPropagation();
    });
    delBtn.addEventListener("click", event => {
      event.stopPropagation();
      removeItem(pageIndex, item.id);
    });

    handle.append(grip, noteTools, delBtn);

    const textarea = document.createElement("textarea");
    textarea.className = "pdf-anno-textarea";
    textarea.rows = 1;
    textarea.placeholder = "输入批注文字…";
    textarea.value = item.text || "";

    function syncNoteFontSize() {
      const scaleFactor = Math.min(1.8, Math.max(1, slot.scale));
      const px = Math.max(10, Math.round(item.fontSize * scaleFactor));
      textarea.style.fontSize = `${px}px`;
    }
    syncNoteFontSize();
    applyNoteColor(item.color);

    const resizeHandle = document.createElement("span");
    resizeHandle.className = "pdf-anno-resize pdf-anno-note-resize";
    resizeHandle.title = "拖动调整文本框宽度，文字自动排开";

    function autoGrow() {
      textarea.style.height = "auto";
      textarea.style.height = `${Math.max(24, textarea.scrollHeight)}px`;
    }

    for (const [btn, delta] of [[fontDownBtn, -2], [fontUpBtn, 2]]) {
      btn.addEventListener("pointerdown", event => {
        if (event.pointerType === "mouse") event.preventDefault();
        event.stopPropagation();
      });
      btn.addEventListener("click", event => {
        event.stopPropagation();
        item.fontSize = Math.max(10, Math.min(48, item.fontSize + delta));
        syncNoteFontSize();
        autoGrow();
      });
    }

    textarea.addEventListener("input", () => {
      item.text = textarea.value;
      autoGrow();
    });
    textarea.addEventListener("blur", event => {
      if (event.relatedTarget && box.contains(event.relatedTarget)) {
        return;
      }
      if (!textarea.value.trim()) {
        removeItem(pageIndex, item.id);
      } else {
        box.classList.remove("is-editing");
      }
    });
    textarea.addEventListener("focus", () => {
      box.classList.add("is-editing");
      box.classList.add("is-selected");
    });
    textarea.addEventListener("keydown", event => {
      if (event.key === "Escape") {
        event.stopPropagation();
        textarea.blur();
      }
    });

    // Helper: start dragging the note from any grip area (bar or touch drag on note body).
    function startNoteDrag(captureEl, event, deferThreshold) {
      const rect = layer.getBoundingClientRect();
      const startX = event.clientX;
      const startY = event.clientY;
      const initPos = baseToView(item.x, item.y, getRotation());
      let dragging = !deferThreshold;
      try {
        captureEl.setPointerCapture(event.pointerId);
      } catch {
        // Ignore capture errors on synthetic pointers.
      }
      const onMove = moveEvent => {
        const dx = moveEvent.clientX - startX;
        const dy = moveEvent.clientY - startY;
        if (!dragging) {
          if (Math.hypot(dx, dy) < 7) return;
          dragging = true;
          box.classList.add("is-dragging");
          box.classList.add("is-selected");
          if (document.activeElement === textarea) textarea.blur();
        }
        moveEvent.preventDefault();
        const vx = clamp01(initPos.x + dx / Math.max(1, rect.width));
        const vy = clamp01(initPos.y + dy / Math.max(1, rect.height));
        const nextBase = viewToBase(vx, vy, getRotation());
        item.x = nextBase.x;
        item.y = nextBase.y;
        box.style.left = `${(vx * 100).toFixed(2)}%`;
        box.style.top = `${(vy * 100).toFixed(2)}%`;
      };
      const onUp = () => {
        captureEl.removeEventListener("pointermove", onMove);
        captureEl.removeEventListener("pointerup", onUp);
        captureEl.removeEventListener("pointercancel", onUp);
        box.classList.remove("is-dragging");
        if (deferThreshold && !dragging) {
          // Plain tap on touch/note body: select and focus textarea for editing.
          box.classList.add("is-selected");
          box.classList.add("is-editing");
          textarea.focus();
        }
      };
      captureEl.addEventListener("pointermove", onMove);
      captureEl.addEventListener("pointerup", onUp);
      captureEl.addEventListener("pointercancel", onUp);
    }

    // Prevent clicks/touches anywhere on the note from leaking to draw/highlight layer.
    box.addEventListener("pointerdown", event => {
      event.stopPropagation();
      // Deselect other notes on this layer.
      for (const other of layer.querySelectorAll(".pdf-anno-note.is-selected")) {
        if (other !== box) other.classList.remove("is-selected");
      }
      box.classList.add("is-selected");
    });

    // Touch drag directly on the note body moves the box; a plain tap opens keyboard.
    // On desktop mouse, dragging the top bar moves while clicking text edits normally.
    textarea.addEventListener("pointerdown", event => {
      event.stopPropagation();
      if (event.pointerType === "touch" && document.activeElement !== textarea) {
        event.preventDefault();
        startNoteDrag(textarea, event, true);
      }
    });

    handle.addEventListener("pointerdown", event => {
      if (event.target === delBtn || noteTools.contains(event.target)) return;
      event.preventDefault();
      event.stopPropagation();
      startNoteDrag(handle, event, false);
    });

    // Diagonal corner drag: resize note width so wrapped text reflows smoothly.
    resizeHandle.addEventListener("pointerdown", event => {
      event.preventDefault();
      event.stopPropagation();
      const layerRect = layer.getBoundingClientRect();
      const boxRect = box.getBoundingClientRect();
      const startX = event.clientX;
      const initW = boxRect.width / Math.max(1, layerRect.width);
      const maxW = Math.max(0.15, 0.98 - (boxRect.left - layerRect.left) / Math.max(1, layerRect.width));
      resizeHandle.setPointerCapture(event.pointerId);
      const onMove = moveEvent => {
        moveEvent.preventDefault();
        const nextW = Math.max(0.14, Math.min(maxW, initW + (moveEvent.clientX - startX) / Math.max(1, layerRect.width)));
        item.w = nextW;
        box.style.width = `${(nextW * 100).toFixed(2)}%`;
        autoGrow();
      };
      const onUp = () => {
        resizeHandle.removeEventListener("pointermove", onMove);
        resizeHandle.removeEventListener("pointerup", onUp);
        resizeHandle.removeEventListener("pointercancel", onUp);
      };
      resizeHandle.addEventListener("pointermove", onMove);
      resizeHandle.addEventListener("pointerup", onUp);
      resizeHandle.addEventListener("pointercancel", onUp);
    });

    box.append(handle, textarea, resizeHandle);
    layer.append(box);
    autoGrow();
    if (autoFocus) {
      box.classList.add("is-selected");
      box.classList.add("is-editing");
      // Call focus synchronously inside the click gesture so iOS Safari opens the keyboard.
      textarea.focus();
    }
  }

  function renderImageStamp(layer, pageIndex, item, rot) {
    const pos = baseToView(item.x, item.y, rot);
    const wrap = document.createElement("div");
    wrap.className = "pdf-anno-img-wrap";
    wrap.style.left = `${(pos.x * 100).toFixed(2)}%`;
    wrap.style.top = `${(pos.y * 100).toFixed(2)}%`;
    wrap.style.width = `${(item.w * 100).toFixed(2)}%`;

    const img = document.createElement("img");
    img.className = "pdf-anno-img";
    img.src = item.src;
    img.alt = "批注图片";
    img.draggable = false;

    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "pdf-anno-del pdf-anno-img-del";
    delBtn.textContent = "×";
    delBtn.title = "删除图片";
    delBtn.addEventListener("click", event => {
      event.stopPropagation();
      removeItem(pageIndex, item.id);
    });

    const resizeHandle = document.createElement("span");
    resizeHandle.className = "pdf-anno-resize";
    resizeHandle.title = "拖动缩放图片";

    wrap.addEventListener("pointerdown", event => {
      if (event.target === delBtn || event.target === resizeHandle) return;
      event.preventDefault();
      event.stopPropagation();
      const rect = layer.getBoundingClientRect();
      const startX = event.clientX;
      const startY = event.clientY;
      const initPos = baseToView(item.x, item.y, getRotation());
      wrap.setPointerCapture(event.pointerId);
      const onMove = moveEvent => {
        const vx = clamp01(initPos.x + (moveEvent.clientX - startX) / Math.max(1, rect.width));
        const vy = clamp01(initPos.y + (moveEvent.clientY - startY) / Math.max(1, rect.height));
        const nextBase = viewToBase(vx, vy, getRotation());
        item.x = nextBase.x;
        item.y = nextBase.y;
        wrap.style.left = `${(vx * 100).toFixed(2)}%`;
        wrap.style.top = `${(vy * 100).toFixed(2)}%`;
      };
      const onUp = () => {
        wrap.removeEventListener("pointermove", onMove);
        wrap.removeEventListener("pointerup", onUp);
        wrap.removeEventListener("pointercancel", onUp);
      };
      wrap.addEventListener("pointermove", onMove);
      wrap.addEventListener("pointerup", onUp);
      wrap.addEventListener("pointercancel", onUp);
    });

    resizeHandle.addEventListener("pointerdown", event => {
      event.preventDefault();
      event.stopPropagation();
      const rect = layer.getBoundingClientRect();
      const startX = event.clientX;
      const initW = item.w;
      resizeHandle.setPointerCapture(event.pointerId);
      const onMove = moveEvent => {
        const nextW = Math.max(0.06, Math.min(0.92, initW + (moveEvent.clientX - startX) / Math.max(1, rect.width)));
        item.w = nextW;
        wrap.style.width = `${(nextW * 100).toFixed(2)}%`;
      };
      const onUp = () => {
        resizeHandle.removeEventListener("pointermove", onMove);
        resizeHandle.removeEventListener("pointerup", onUp);
        resizeHandle.removeEventListener("pointercancel", onUp);
      };
      resizeHandle.addEventListener("pointermove", onMove);
      resizeHandle.addEventListener("pointerup", onUp);
      resizeHandle.addEventListener("pointercancel", onUp);
    });

    wrap.append(img, delBtn, resizeHandle);
    layer.append(wrap);
  }

  function renderLayerContents(layer, pageIndex, slot, focusTextID = null) {
    const rot = getRotation();
    const list = itemsOf(pageIndex);
    layer.replaceChildren();

    const svg = svgEl("svg", {
      class: "pdf-anno-svg",
      viewBox: "0 0 1000 1000",
      preserveAspectRatio: "none",
    });

    for (const item of list) {
      if (item.kind === "highlight" || item.kind === "draw") {
        const attrs = {
          d: pointsToPath(item.points, rot),
          fill: "none",
          stroke: item.color,
          "stroke-width": item.strokeWidth,
          "stroke-linecap": "round",
          "stroke-linejoin": "round",
          class: item.kind === "highlight" ? "pdf-anno-hl-path" : "pdf-anno-ink-path",
        };
        if (item.kind === "draw" && typeof item.opacity === "number") {
          attrs["stroke-opacity"] = String(item.opacity);
        }
        const path = svgEl("path", attrs);
        path.addEventListener("dblclick", event => {
          event.stopPropagation();
          removeItem(pageIndex, item.id);
        });
        svg.append(path);
      }
    }
    layer.append(svg);

    for (const item of list) {
      if (item.kind === "text") {
        renderTextNote(layer, pageIndex, item, rot, slot, item.id === focusTextID);
      } else if (item.kind === "image") {
        renderImageStamp(layer, pageIndex, item, rot);
      }
    }
    return svg;
  }

  function rerenderPage(pageIndex, focusTextID = null) {
    const entry = mountedLayers.get(pageIndex);
    if (!entry) return;
    renderLayerContents(entry.layer, pageIndex, entry.slot, focusTextID);
  }

  function attachToPage(pageIndex, slot) {
    const layer = document.createElement("div");
    layer.className = "pdf-anno-layer";
    layer.dataset.tool = activeTool || "";
    layer.classList.toggle("is-hidden-annos", !showAnnotations);
    mountedLayers.set(pageIndex, { layer, slot });
    renderLayerContents(layer, pageIndex, slot);

    // Use click (not pointerdown) for text/image placement so scrolling/swiping
    // on mobile never spawns accidental empty text boxes, and focus() stays
    // inside a trusted user gesture on iOS Safari.
    let suppressNextPlaceClick = false;

    layer.addEventListener("pointerdown", event => {
      if (!activeTool || event.button !== 0) return;
      if (event.target.closest(".pdf-anno-note, .pdf-anno-img-wrap")) return;
      const hadOpenUI = popoverOpen || Boolean(layer.querySelector(".pdf-anno-note.is-editing, .pdf-anno-note.is-selected"));
      if (popoverOpen) setPopoverOpen(false);
      if (activeTool === "text" || activeTool === "image") {
        // If user tapped outside to dismiss popover or finish an existing note,
        // do not immediately spawn another empty note on the same tap.
        suppressNextPlaceClick = hadOpenUI;
        return;
      }

      const rect = layer.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0) return;
      const vx = clamp01((event.clientX - rect.left) / rect.width);
      const vy = clamp01((event.clientY - rect.top) / rect.height);
      const rot = getRotation();

      if (activeTool === "highlight" || activeTool === "draw") {
        event.preventDefault();
        event.stopPropagation();
        const isHL = activeTool === "highlight";
        const opacity = isHL ? 0.42 : Math.max(0.15, Math.min(1, prefs.drawOpacity / 100));
        const item = {
          id: nextID++,
          kind: activeTool,
          color: isHL ? prefs.highlightColor : prefs.drawColor,
          strokeWidth: isHL ? prefs.highlightSize : prefs.drawSize,
          opacity,
          points: [viewToBase(vx, vy, rot)],
        };
        const svg = layer.querySelector(".pdf-anno-svg");
        const liveAttrs = {
          d: pointsToPath(item.points, rot),
          fill: "none",
          stroke: item.color,
          "stroke-width": item.strokeWidth,
          "stroke-linecap": "round",
          "stroke-linejoin": "round",
          class: isHL ? "pdf-anno-hl-path" : "pdf-anno-ink-path",
        };
        if (!isHL) liveAttrs["stroke-opacity"] = String(opacity);
        const livePath = svgEl("path", liveAttrs);
        svg?.append(livePath);

        layer.setPointerCapture(event.pointerId);
        const onMove = moveEvent => {
          const mvx = clamp01((moveEvent.clientX - rect.left) / rect.width);
          const mvy = clamp01((moveEvent.clientY - rect.top) / rect.height);
          const pt = viewToBase(mvx, mvy, rot);
          const prev = item.points[item.points.length - 1];
          const dx = pt.x - prev.x;
          const dy = pt.y - prev.y;
          if (dx * dx + dy * dy < 0.000004) return;
          item.points.push(pt);
          livePath.setAttribute("d", pointsToPath(item.points, rot));
        };
        const finish = () => {
          layer.removeEventListener("pointermove", onMove);
          layer.removeEventListener("pointerup", finish);
          layer.removeEventListener("pointercancel", finish);
          pushAdd(pageIndex, item);
          rerenderPage(pageIndex);
        };
        layer.addEventListener("pointermove", onMove);
        layer.addEventListener("pointerup", finish);
        layer.addEventListener("pointercancel", finish);
      }
    });

    layer.addEventListener("click", event => {
      if (!activeTool || (activeTool !== "text" && activeTool !== "image")) return;
      if (event.target.closest(".pdf-anno-note, .pdf-anno-img-wrap")) return;
      if (suppressNextPlaceClick) {
        suppressNextPlaceClick = false;
        return;
      }
      const rect = layer.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0) return;
      const vx = clamp01((event.clientX - rect.left) / rect.width);
      const vy = clamp01((event.clientY - rect.top) / rect.height);
      const rot = getRotation();

      if (activeTool === "text") {
        pruneEmptyTextNotes();
        const base = viewToBase(vx, vy, rot);
        const item = {
          id: nextID++,
          kind: "text",
          x: base.x,
          y: base.y,
          w: 0.32,
          text: "",
          color: prefs.textColor,
          fontSize: prefs.textSize,
        };
        pushAdd(pageIndex, item);
        rerenderPage(pageIndex, item.id);
        return;
      }

      if (activeTool === "image") {
        if (!pendingImage) {
          fileInput.value = "";
          fileInput.click();
          return;
        }
        insertImageOnPage(pageIndex, Math.max(0, vx - 0.12), Math.max(0, vy - 0.08), pendingImage);
      }
    });

    return layer;
  }

  function detachPage(pageIndex) {
    mountedLayers.delete(pageIndex);
  }

  return {
    attachToPage,
    detachPage,
    setTool,
    getTool: () => activeTool,
    isPopoverOpen: () => popoverOpen,
    closePopover: () => setPopoverOpen(false),
    undo,
    refreshControls: updateFooterControls,
  };
}
