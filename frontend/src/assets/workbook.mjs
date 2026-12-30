const rowGutter = 56;
const columnGutter = 31;
const defaultColumnWidth = 88;

function element(tag, className, role) {
  const node = document.createElement(tag);
  node.className = className;
  if (role) node.setAttribute("role", role);
  return node;
}

function columnLabel(index) {
  let label = "";
  for (let column = index + 1; column > 0; column = Math.floor((column - 1) / 26)) {
    label = String.fromCharCode(65 + (column - 1) % 26) + label;
  }
  return label;
}

function axis(count, offset, sizeAt) {
  const entries = [];
  const byIndex = new Map();
  for (let index = 0; index < count; index++) {
    const size = sizeAt(index);
    if (size > 0) {
      const entry = { index, offset, size };
      entries.push(entry);
      byIndex.set(index, entry);
      offset += size;
    }
  }
  return { entries, byIndex, length: offset };
}

function visibleEntries(entries, offset, length) {
  let low = 0;
  let high = entries.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    if (entries[mid].offset + entries[mid].size <= offset) low = mid + 1;
    else high = mid;
  }
  let end = low;
  while (end < entries.length && entries[end].offset < offset + length) end++;
  return entries.slice(Math.max(0, low - 2), end + 2);
}

function position(node, x, y, width, height) {
  node.style.left = `${x}px`;
  node.style.top = `${y}px`;
  node.style.width = `${width}px`;
  node.style.height = `${height}px`;
}

function buildMergeIndex(sheet) {
  const anchorMap = new Map();
  const coveredSet = new Set();
  const list = Array.isArray(sheet.merges) ? sheet.merges : [];
  for (const m of list) {
    if (!m || m.r1 < 1 || m.c1 < 0 || m.r2 < m.r1 || m.c2 < m.c1) continue;
    if (m.r1 === m.r2 && m.c1 === m.c2) continue;
    anchorMap.set(`${m.r1},${m.c1}`, m);
    for (let r = m.r1; r <= m.r2; r++) {
      for (let c = m.c1; c <= m.c2; c++) {
        if (r === m.r1 && c === m.c1) continue;
        coveredSet.add(`${r},${c}`);
      }
    }
  }
  return { anchorMap, coveredSet, list };
}

function spanExtent(axisData, startIdx, endIdx) {
  let start = null;
  let total = 0;
  for (let i = startIdx; i <= endIdx; i++) {
    const e = axisData.byIndex.get(i);
    if (!e) continue;
    if (start === null) start = e.offset;
    total += e.size;
  }
  return start === null ? null : { offset: start, size: total };
}

export function openWorkbook(display, workbook, { page, keyword, highlightText, insertHeaderControl, copyText, allowCopy = true, onPageChange }) {
  const { sheets } = workbook;
  const root = element("div", "workbook-view");

  // Formula / cell value inspector bar
  const formulaBar = element("div", "workbook-formula-bar");
  const cellRef = element("span", "workbook-cell-ref");
  cellRef.textContent = "A1";
  const cellValueInput = document.createElement("input");
  cellValueInput.type = "text";
  cellValueInput.readOnly = true;
  cellValueInput.className = "workbook-cell-preview";
  cellValueInput.placeholder = "点击单元格查看完整内容";
  cellValueInput.setAttribute("aria-label", "当前单元格完整内容");
  const copyCellBtn = document.createElement("button");
  copyCellBtn.type = "button";
  copyCellBtn.className = "workbook-copy-btn";
  copyCellBtn.textContent = "复制";
  copyCellBtn.disabled = true;
  if (!allowCopy) copyCellBtn.hidden = true;
  formulaBar.append(cellRef, cellValueInput, copyCellBtn);

  const viewport = element("div", "workbook-viewport", "tabpanel");
  viewport.id = "workbook-sheet";
  viewport.tabIndex = 0;
  const grid = element("div", "workbook-grid", "table");
  const footer = element("div", "workbook-footer");
  const tabs = element("div", "workbook-tabs", "tablist");
  tabs.setAttribute("aria-label", "工作表");
  const sheetCount = element("span", "workbook-count");
  sheetCount.textContent = `${sheets.length} 张工作表`;
  viewport.append(grid);
  footer.append(tabs, sheetCount);
  root.append(formulaBar, viewport, footer);
  display.replaceChildren(root);

  // Header toolbar: sheet search + freeze first row toggle
  document.querySelector("#workbook-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "workbook-controls";
  nav.className = "workbook-controls";
  nav.setAttribute("aria-label", "表格预览控制");

  const freezeBtn = document.createElement("button");
  freezeBtn.type = "button";
  freezeBtn.className = "view-toggle";
  freezeBtn.textContent = "冻结首行";
  freezeBtn.setAttribute("aria-pressed", "false");

  const searchGroup = document.createElement("div");
  searchGroup.className = "inline-search-group";
  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.className = "inline-search-input";
  searchInput.placeholder = "搜索单元格…";
  searchInput.setAttribute("aria-label", "搜索当前工作表单元格");
  const searchCount = document.createElement("span");
  searchCount.className = "viewer-search-count";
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
  searchGroup.append(searchInput, searchCount, searchPrevBtn, searchNextBtn);
  nav.append(freezeBtn, searchGroup);
  if (typeof insertHeaderControl === "function") {
    insertHeaderControl(nav);
  } else {
    document.querySelector("header").append(nav);
  }

  let sheet = null;
  let columns;
  let rows;
  let mergeIndex = { anchorMap: new Map(), coveredSet: new Set(), list: [] };
  let active = -1;
  let frame = 0;
  const scrollPositions = [];
  const freezeOverrides = new Map(); // sheetIndex -> boolean | undefined

  let selectedCell = null; // { row: 1-based, col: 0-based }
  let searchQuery = "";
  let searchHits = []; // [{ row: 1-based, col: 0-based }]
  let activeHitIndex = -1;

  function currentFreezeRows() {
    if (!sheet) return 0;
    const override = freezeOverrides.get(active);
    if (override === true) return Math.max(1, sheet.freezeRows || 0);
    if (override === false) return 0;
    return sheet.freezeRows || 0;
  }

  function currentFreezeCols() {
    if (!sheet) return 0;
    return sheet.freezeCols || 0;
  }

  function syncFreezeButton() {
    const frozen = currentFreezeRows() > 0;
    freezeBtn.setAttribute("aria-pressed", String(frozen));
    freezeBtn.textContent = frozen ? `已冻结 ${currentFreezeRows()} 行` : "冻结首行";
  }

  function updateInspector() {
    if (!sheet || !selectedCell) {
      cellRef.textContent = "—";
      cellValueInput.value = "";
      copyCellBtn.disabled = true;
      return;
    }
    const val = sheet.rows[selectedCell.row]?.[selectedCell.col] ?? "";
    cellRef.textContent = `${columnLabel(selectedCell.col)}${selectedCell.row}`;
    cellValueInput.value = val;
    copyCellBtn.disabled = val === "";
  }

  let copyTimer = 0;
  copyCellBtn.addEventListener("click", async () => {
    if (!cellValueInput.value || typeof copyText !== "function") return;
    try {
      await copyText(cellValueInput.value);
      copyCellBtn.textContent = "已复制";
    } catch {
      copyCellBtn.textContent = "失败";
    }
    clearTimeout(copyTimer);
    copyTimer = setTimeout(() => { copyCellBtn.textContent = "复制"; }, 1500);
  });

  function selectCell(rowNumber, colIndex, scrollIntoView = false) {
    selectedCell = { row: rowNumber, col: colIndex };
    updateInspector();
    if (scrollIntoView && rows && columns) {
      const rEntry = rows.byIndex.get(rowNumber - 1);
      const cEntry = columns.byIndex.get(colIndex);
      if (rEntry && cEntry) {
        const targetTop = Math.max(0, rEntry.offset - Math.floor(viewport.clientHeight / 2));
        const targetLeft = Math.max(0, cEntry.offset - Math.floor(viewport.clientWidth / 2));
        viewport.scrollTo(targetLeft, targetTop);
      }
    }
    schedule();
  }

  function buildCellElement(rowNumber, colIndex, left, top, width, height, extraClass = "") {
    const value = sheet.rows[rowNumber]?.[colIndex] ?? "";
    const cell = element("div", `workbook-cell${extraClass ? " " + extraClass : ""}`, "cell");
    cell.setAttribute("aria-colindex", String(colIndex + 2));
    cell.dataset.row = String(rowNumber);
    cell.dataset.col = String(colIndex);
    cell.textContent = value;
    if (value) cell.title = value;

    const activeTerm = searchQuery || keyword;
    if (activeTerm) {
      if (searchQuery) {
        if (value.toLowerCase().includes(searchQuery.toLowerCase())) {
          highlightText(cell, searchQuery, { caseInsensitive: true });
        }
      } else if (value.includes(keyword)) {
        highlightText(cell, keyword);
      }
    }
    if (selectedCell && selectedCell.row === rowNumber && selectedCell.col === colIndex) {
      cell.classList.add("is-selected");
    }
    if (activeHitIndex >= 0 && searchHits[activeHitIndex]) {
      const hit = searchHits[activeHitIndex];
      if (hit.row === rowNumber && hit.col === colIndex) {
        cell.classList.add("is-search-hit");
      }
    }
    position(cell, left, top, width, height);
    return cell;
  }

  function renderCellForPosition(rowNumber, colIndex, rowOffset, colOffset, colSize, rowSize, renderedMerges, container, localTop, localLeft, extraClass = "") {
    const key = `${rowNumber},${colIndex}`;
    if (mergeIndex.coveredSet.has(key)) return;
    const merge = mergeIndex.anchorMap.get(key);
    if (merge) {
      if (renderedMerges.has(key)) return;
      renderedMerges.add(key);
      const xSpan = spanExtent(columns, merge.c1, merge.c2);
      const ySpan = spanExtent(rows, merge.r1 - 1, merge.r2 - 1);
      if (!xSpan || !ySpan) return;
      const cls = `is-merged${merge.r2 > merge.r1 ? " is-multirow-merge" : ""}${extraClass ? " " + extraClass : ""}`;
      const cell = buildCellElement(
        merge.r1,
        merge.c1,
        localLeft !== null ? localLeft : xSpan.offset,
        localTop !== null ? localTop : ySpan.offset,
        xSpan.size,
        ySpan.size,
        cls,
      );
      container.append(cell);
      return;
    }
    const cell = buildCellElement(
      rowNumber,
      colIndex,
      localLeft !== null ? localLeft : colOffset,
      localTop !== null ? localTop : rowOffset,
      colSize,
      rowSize,
      extraClass,
    );
    container.append(cell);
  }

  function paint() {
    frame = 0;
    if (!sheet) return;
    const { scrollLeft, scrollTop, clientWidth, clientHeight } = viewport;
    const freezeR = currentFreezeRows();
    const freezeC = currentFreezeCols();

    const frozenRowEntries = rows.entries.filter(r => r.index < freezeR);
    const frozenColEntries = columns.entries.filter(c => c.index < freezeC);
    const freezeHeight = frozenRowEntries.reduce((sum, r) => sum + r.size, 0);
    const freezeWidth = frozenColEntries.reduce((sum, c) => sum + c.size, 0);

    const visibleColumns = visibleEntries(columns.entries, scrollLeft + rowGutter + freezeWidth, clientWidth);
    const visibleRows = visibleEntries(rows.entries, scrollTop + columnGutter + freezeHeight, clientHeight);
    const fragment = document.createDocumentFragment();

    // 1. Column headings bar
    const heading = element("div", "workbook-column-headings", "row");
    heading.setAttribute("aria-rowindex", "1");
    position(heading, 0, scrollTop, columns.length, columnGutter);
    const corner = element("div", "workbook-corner", "columnheader");
    corner.setAttribute("aria-label", "行号");
    position(corner, scrollLeft, 0, rowGutter, columnGutter);
    heading.append(corner);
    for (const col of visibleColumns) {
      if (col.index < freezeC) continue;
      const cell = element("div", "workbook-heading", "columnheader");
      cell.setAttribute("aria-colindex", String(col.index + 2));
      cell.textContent = columnLabel(col.index);
      position(cell, col.offset, 0, col.size, columnGutter);
      heading.append(cell);
    }
    for (const col of frozenColEntries) {
      const cell = element("div", "workbook-heading workbook-freeze-heading", "columnheader");
      cell.setAttribute("aria-colindex", String(col.index + 2));
      cell.textContent = columnLabel(col.index);
      position(cell, scrollLeft + col.offset, 0, col.size, columnGutter);
      heading.append(cell);
    }
    fragment.append(heading);

    // 2. Normal scrollable body cells
    const bodyLayer = element("div", "workbook-body-layer");
    const renderedMerges = new Set();

    // Render any merged cells whose anchor is scrolled out of view but whose span intersects the visible area.
    const minVisRow = visibleRows.length > 0 ? visibleRows[0].index + 1 : 1;
    const maxVisRow = visibleRows.length > 0 ? visibleRows[visibleRows.length - 1].index + 1 : 0;
    const minVisCol = visibleColumns.length > 0 ? visibleColumns[0].index : 0;
    const maxVisCol = visibleColumns.length > 0 ? visibleColumns[visibleColumns.length - 1].index : -1;

    for (const m of mergeIndex.list) {
      if (m.r1 <= freezeR || m.c1 < freezeC) continue;
      if (m.r2 < minVisRow || m.r1 > maxVisRow || m.c2 < minVisCol || m.c1 > maxVisCol) continue;
      const key = `${m.r1},${m.c1}`;
      if (renderedMerges.has(key)) continue;
      const xSpan = spanExtent(columns, m.c1, m.c2);
      const ySpan = spanExtent(rows, m.r1 - 1, m.r2 - 1);
      if (!xSpan || !ySpan) continue;
      renderedMerges.add(key);
      const cls = `is-merged${m.r2 > m.r1 ? " is-multirow-merge" : ""}`;
      bodyLayer.append(buildCellElement(m.r1, m.c1, xSpan.offset, ySpan.offset, xSpan.size, ySpan.size, cls));
    }

    for (const row of visibleRows) {
      if (row.index < freezeR) continue;
      const rowNumber = row.index + 1;
      const number = element("div", "workbook-heading workbook-row-number", "rowheader");
      number.setAttribute("aria-colindex", "1");
      number.textContent = rowNumber;
      position(number, scrollLeft, row.offset, rowGutter, row.size);
      bodyLayer.append(number);

      for (const col of visibleColumns) {
        if (col.index < freezeC) continue;
        renderCellForPosition(rowNumber, col.index, row.offset, col.offset, col.size, row.size, renderedMerges, bodyLayer, null, null);
      }
    }
    fragment.append(bodyLayer);

    // 3. Frozen left columns (below frozen rows)
    if (frozenColEntries.length > 0) {
      const freezeColLayer = element("div", "workbook-freeze-cols");
      const renderedFreezeColMerges = new Set();
      for (const row of visibleRows) {
        if (row.index < freezeR) continue;
        const rowNumber = row.index + 1;
        for (const col of frozenColEntries) {
          const isLastFreezeCol = col.index === frozenColEntries[frozenColEntries.length - 1].index;
          renderCellForPosition(
            rowNumber,
            col.index,
            row.offset,
            scrollLeft + col.offset,
            col.size,
            row.size,
            renderedFreezeColMerges,
            freezeColLayer,
            row.offset,
            scrollLeft + col.offset,
            isLastFreezeCol ? "is-freeze-right" : "",
          );
        }
      }
      fragment.append(freezeColLayer);
    }

    // 4. Frozen top rows (to the right of frozen cols)
    if (frozenRowEntries.length > 0) {
      const freezeRowLayer = element("div", "workbook-freeze-rows");
      position(freezeRowLayer, 0, scrollTop + columnGutter, columns.length, freezeHeight);
      const renderedFreezeRowMerges = new Set();
      let relY = 0;
      for (const row of frozenRowEntries) {
        const rowNumber = row.index + 1;
        const isLastFreezeRow = row.index === frozenRowEntries[frozenRowEntries.length - 1].index;
        const number = element("div", `workbook-heading workbook-row-number${isLastFreezeRow ? " is-freeze-bottom" : ""}`, "rowheader");
        number.setAttribute("aria-colindex", "1");
        number.textContent = rowNumber;
        position(number, scrollLeft, relY, rowGutter, row.size);
        freezeRowLayer.append(number);

        for (const col of visibleColumns) {
          if (col.index < freezeC) continue;
          const key = `${rowNumber},${col.index}`;
          if (mergeIndex.coveredSet.has(key)) continue;
          const merge = mergeIndex.anchorMap.get(key);
          if (merge && merge.r2 <= freezeR) {
            if (renderedFreezeRowMerges.has(key)) continue;
            renderedFreezeRowMerges.add(key);
            const xSpan = spanExtent(columns, merge.c1, merge.c2);
            const ySpan = spanExtent(rows, merge.r1 - 1, merge.r2 - 1);
            if (!xSpan || !ySpan) continue;
            const cls = `is-merged${merge.r2 === frozenRowEntries[frozenRowEntries.length - 1].index + 1 ? " is-freeze-bottom" : ""}`;
            freezeRowLayer.append(buildCellElement(merge.r1, merge.c1, xSpan.offset, relY, xSpan.size, ySpan.size, cls));
          } else {
            freezeRowLayer.append(buildCellElement(
              rowNumber,
              col.index,
              col.offset,
              relY,
              col.size,
              row.size,
              isLastFreezeRow ? "is-freeze-bottom" : "",
            ));
          }
        }
        relY += row.size;
      }
      fragment.append(freezeRowLayer);
    }

    // 5. Top-left frozen intersection
    if (frozenRowEntries.length > 0 && frozenColEntries.length > 0) {
      const cornerLayer = element("div", "workbook-freeze-corner");
      position(cornerLayer, scrollLeft + rowGutter, scrollTop + columnGutter, freezeWidth, freezeHeight);
      let relY = 0;
      for (const row of frozenRowEntries) {
        const rowNumber = row.index + 1;
        const isLastFreezeRow = row.index === frozenRowEntries[frozenRowEntries.length - 1].index;
        let relX = 0;
        for (const col of frozenColEntries) {
          const isLastFreezeCol = col.index === frozenColEntries[frozenColEntries.length - 1].index;
          const cls = `${isLastFreezeRow ? "is-freeze-bottom" : ""} ${isLastFreezeCol ? "is-freeze-right" : ""}`.trim();
          cornerLayer.append(buildCellElement(rowNumber, col.index, relX, relY, col.size, row.size, cls));
          relX += col.size;
        }
        relY += row.size;
      }
      fragment.append(cornerLayer);
    }

    grid.replaceChildren(fragment);
  }

  function schedule() {
    if (!frame) frame = requestAnimationFrame(paint);
  }

  // Click cell to inspect & select
  grid.addEventListener("click", event => {
    const cell = event.target instanceof Element ? event.target.closest(".workbook-cell") : null;
    if (!cell) return;
    const r = Number(cell.dataset.row);
    const c = Number(cell.dataset.col);
    if (Number.isSafeInteger(r) && Number.isSafeInteger(c)) {
      selectCell(r, c, false);
    }
  });

  // Sheet search
  function runSheetSearch(jumpFirst = true) {
    searchQuery = searchInput.value.trim();
    searchHits = [];
    activeHitIndex = -1;
    if (!searchQuery || !sheet) {
      searchCount.textContent = "";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      schedule();
      return;
    }
    const needle = searchQuery.toLowerCase();
    const rowNumbers = Object.keys(sheet.rows).map(Number).sort((a, b) => a - b);
    for (const r of rowNumbers) {
      if (sheet.heights?.[r] === 0) continue;
      const cols = sheet.rows[r];
      if (!Array.isArray(cols)) continue;
      for (let c = 0; c < cols.length; c++) {
        if (sheet.widths[c] === 0) continue;
        const val = cols[c];
        if (val && val.toLowerCase().includes(needle)) {
          searchHits.push({ row: r, col: c });
        }
      }
    }
    if (searchHits.length === 0) {
      searchCount.textContent = "无匹配";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      schedule();
      return;
    }
    searchPrevBtn.disabled = false;
    searchNextBtn.disabled = false;
    if (jumpFirst) {
      jumpToHit(0);
    } else {
      activeHitIndex = 0;
      searchCount.textContent = `1 / ${searchHits.length}`;
      schedule();
    }
  }

  function jumpToHit(idx) {
    if (searchHits.length === 0) return;
    activeHitIndex = ((idx % searchHits.length) + searchHits.length) % searchHits.length;
    searchCount.textContent = `${activeHitIndex + 1} / ${searchHits.length}`;
    const hit = searchHits[activeHitIndex];
    selectCell(hit.row, hit.col, true);
  }

  searchInput.addEventListener("input", () => runSheetSearch(true));
  searchInput.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchHits.length > 0) jumpToHit(activeHitIndex + (event.shiftKey ? -1 : 1));
    } else if (event.key === "Escape") {
      event.preventDefault();
      searchInput.value = "";
      runSheetSearch(false);
      searchInput.blur();
    }
  });
  searchPrevBtn.addEventListener("click", () => jumpToHit(activeHitIndex - 1));
  searchNextBtn.addEventListener("click", () => jumpToHit(activeHitIndex + 1));

  freezeBtn.addEventListener("click", () => {
    const currentlyFrozen = currentFreezeRows() > 0;
    freezeOverrides.set(active, !currentlyFrozen);
    syncFreezeButton();
    schedule();
  });

  document.addEventListener("keydown", event => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "f") {
      event.preventDefault();
      searchInput.focus();
      searchInput.select();
    }
  });

  function select(index) {
    if (index === active) return;
    if (active >= 0) scrollPositions[active] = [viewport.scrollLeft, viewport.scrollTop];
    active = index;
    sheet = sheets[index];
    mergeIndex = buildMergeIndex(sheet);
    selectedCell = null;
    updateInspector();
    syncFreezeButton();
    buttons.forEach((button, buttonIndex) => {
      const selected = index === buttonIndex;
      button.setAttribute("aria-selected", String(selected));
      button.tabIndex = selected ? 0 : -1;
    });
    viewport.setAttribute("aria-labelledby", buttons[index].id);
    const columnCount = Math.max(sheet.widths.length, 12);
    const rowCount = Math.max(sheet.rowCount, 32);
    columns = axis(columnCount, rowGutter, col => sheet.widths[col] ?? defaultColumnWidth);
    rows = axis(rowCount, columnGutter, row => sheet.heights?.[row + 1] ?? sheet.rowHeight);
    grid.setAttribute("aria-rowcount", String(rowCount + 1));
    grid.setAttribute("aria-colcount", String(columnCount + 1));
    grid.style.width = `${columns.length}px`;
    grid.style.height = `${rows.length}px`;
    sheetCount.textContent = sheets.length > 1
      ? `${sheets.length} 张工作表 · ${sheet.rowCount} 行`
      : `${sheet.rowCount} 行 · ${sheet.widths.length} 列`;
    const [left, top] = scrollPositions[index] ?? [0, 0];
    viewport.scrollTo(left, top);
    if (searchInput.value.trim()) {
      runSheetSearch(false);
    } else {
      searchHits = [];
      activeHitIndex = -1;
      searchCount.textContent = "";
      searchPrevBtn.disabled = true;
      searchNextBtn.disabled = true;
      schedule();
    }
  }

  const buttons = sheets.map(({ name }, index) => {
    const button = element("button", "workbook-tab", "tab");
    button.id = `workbook-tab-${index}`;
    button.type = "button";
    button.textContent = name;
    button.title = name;
    button.setAttribute("aria-controls", viewport.id);
    button.addEventListener("click", () => select(index));
    tabs.append(button);
    return button;
  });
  tabs.addEventListener("keydown", event => {
    let index;
    switch (event.key) {
      case "ArrowLeft": index = (active + buttons.length - 1) % buttons.length; break;
      case "ArrowRight": index = (active + 1) % buttons.length; break;
      case "Home": index = 0; break;
      case "End": index = buttons.length - 1; break;
      default: return;
    }
    event.preventDefault();
    select(index);
    buttons[index].focus();
  });
  viewport.addEventListener("scroll", schedule, { passive: true });
  new ResizeObserver(schedule).observe(viewport);
  const requested = Number(page);
  let lastNotifiedSheet = -1;
  const selectWithNotify = index => {
    select(index);
    if (lastNotifiedSheet !== active + 1) {
      lastNotifiedSheet = active + 1;
      onPageChange?.(active + 1, sheets.length);
    }
  };
  buttons.forEach((button, idx) => {
    button.addEventListener("click", () => {
      if (lastNotifiedSheet !== active + 1) {
        lastNotifiedSheet = active + 1;
        onPageChange?.(active + 1, sheets.length);
      }
    });
  });
  selectWithNotify(page && Number.isSafeInteger(requested)
    ? Math.min(sheets.length - 1, Math.max(0, requested - 1))
    : workbook.active);

  return {
    totalPages: sheets.length,
    getPage: () => active + 1,
    jumpToPage: targetPage => {
      const n = Number(targetPage);
      if (Number.isSafeInteger(n)) {
        selectWithNotify(Math.min(sheets.length - 1, Math.max(0, n - 1)));
      }
    },
    search: query => {
      searchInput.value = String(query ?? "");
      runSheetSearch(true);
    },
  };
}
