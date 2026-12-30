const safeLinkProtocols = new Set(["http:", "https:", "mailto:"]);

function safeURL(raw) {
  try {
    const parsed = new URL(raw.trim());
    return safeLinkProtocols.has(parsed.protocol) ? parsed.href : null;
  } catch {
    return null;
  }
}

function appendInline(parent, text) {
  const pattern = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(~~[^~\n]+~~)|(\*[^*\n]+\*)|(\[[^\]\n]+\]\(([^)\s]+)\))/g;
  let last = 0;
  for (const match of text.matchAll(pattern)) {
    if (match.index > last) parent.append(text.slice(last, match.index));
    const token = match[0];
    if (match[1]) {
      const code = document.createElement("code");
      code.textContent = token.slice(1, -1);
      parent.append(code);
    } else if (match[2]) {
      const strong = document.createElement("strong");
      appendInline(strong, token.slice(2, -2));
      parent.append(strong);
    } else if (match[3]) {
      const del = document.createElement("del");
      appendInline(del, token.slice(2, -2));
      parent.append(del);
    } else if (match[4]) {
      const em = document.createElement("em");
      appendInline(em, token.slice(1, -1));
      parent.append(em);
    } else if (match[5]) {
      const label = token.slice(1, token.indexOf("]("));
      const href = safeURL(match[6]);
      if (href) {
        const link = document.createElement("a");
        link.href = href;
        link.target = "_blank";
        link.rel = "noopener noreferrer";
        link.textContent = label;
        parent.append(link);
      } else {
        parent.append(token);
      }
    }
    last = match.index + token.length;
  }
  if (last < text.length) parent.append(text.slice(last));
}

function splitTableRow(line) {
  const trimmed = line.trim().replace(/^\|/, "").replace(/\|$/, "");
  return trimmed.split("|").map(cell => cell.trim());
}

function isTableSeparator(line) {
  const trimmed = line.trim();
  if (!trimmed.includes("|")) return false;
  return splitTableRow(trimmed).every(cell => /^:?-{3,}:?$/.test(cell));
}

function isBlockStarter(lines, index) {
  const line = lines[index];
  if (!line.trim()) return true;
  if (/^(```|~~~)/.test(line)) return true;
  if (/^#{1,6}\s+/.test(line)) return true;
  if (/^(\*{3,}|-{3,}|_{3,})\s*$/.test(line.trim())) return true;
  if (/^\s*>\s?/.test(line)) return true;
  if (/^\s*[-*+]\s+/.test(line)) return true;
  if (/^\s*\d+\.\s+/.test(line)) return true;
  if (line.includes("|") && index + 1 < lines.length && isTableSeparator(lines[index + 1])) return true;
  return false;
}

export function renderMarkdown(source) {
  const article = document.createElement("article");
  article.className = "markdown-body";
  const lines = source.replace(/\r\n?/g, "\n").split("\n");
  let index = 0;

  while (index < lines.length) {
    const line = lines[index];
    if (!line.trim()) {
      index++;
      continue;
    }

    const fence = line.match(/^(```|~~~)\s*([^\s`~]*)/);
    if (fence) {
      const marker = fence[1];
      const lang = fence[2];
      index++;
      const codeLines = [];
      while (index < lines.length && !lines[index].startsWith(marker)) {
        codeLines.push(lines[index]);
        index++;
      }
      if (index < lines.length) index++;
      const pre = document.createElement("pre");
      const code = document.createElement("code");
      if (lang) code.dataset.lang = lang;
      code.textContent = codeLines.join("\n");
      pre.append(code);
      article.append(pre);
      continue;
    }

    const heading = line.match(/^(#{1,6})\s+(.*)$/);
    if (heading) {
      const tag = document.createElement(`h${heading[1].length}`);
      appendInline(tag, heading[2].replace(/\s+#+\s*$/, ""));
      article.append(tag);
      index++;
      continue;
    }

    if (/^(\*{3,}|-{3,}|_{3,})\s*$/.test(line.trim())) {
      article.append(document.createElement("hr"));
      index++;
      continue;
    }

    if (/^\s*>\s?/.test(line)) {
      const quoteLines = [];
      while (index < lines.length && /^\s*>\s?/.test(lines[index])) {
        quoteLines.push(lines[index].replace(/^\s*>\s?/, ""));
        index++;
      }
      const quote = document.createElement("blockquote");
      const p = document.createElement("p");
      quoteLines.forEach((entry, i) => {
        if (i > 0) p.append(document.createElement("br"));
        appendInline(p, entry);
      });
      quote.append(p);
      article.append(quote);
      continue;
    }

    if (line.includes("|") && index + 1 < lines.length && isTableSeparator(lines[index + 1])) {
      const headers = splitTableRow(line);
      index += 2;
      const wrapper = document.createElement("div");
      wrapper.className = "markdown-table-wrap";
      const table = document.createElement("table");
      const thead = document.createElement("thead");
      const headRow = document.createElement("tr");
      for (const cellText of headers) {
        const th = document.createElement("th");
        appendInline(th, cellText);
        headRow.append(th);
      }
      thead.append(headRow);
      table.append(thead);
      const tbody = document.createElement("tbody");
      while (index < lines.length && lines[index].trim() && lines[index].includes("|")) {
        const cells = splitTableRow(lines[index]);
        const tr = document.createElement("tr");
        for (let col = 0; col < Math.max(headers.length, cells.length); col++) {
          const td = document.createElement("td");
          appendInline(td, cells[col] ?? "");
          tr.append(td);
        }
        tbody.append(tr);
        index++;
      }
      table.append(tbody);
      wrapper.append(table);
      article.append(wrapper);
      continue;
    }

    if (/^\s*[-*+]\s+/.test(line) || /^\s*\d+\.\s+/.test(line)) {
      const ordered = /^\s*\d+\.\s+/.test(line);
      const listPattern = ordered ? /^\s*\d+\.\s+(.*)$/ : /^\s*[-*+]\s+(.*)$/;
      const list = document.createElement(ordered ? "ol" : "ul");
      while (index < lines.length) {
        const itemMatch = lines[index].match(listPattern);
        if (!itemMatch) break;
        const li = document.createElement("li");
        appendInline(li, itemMatch[1]);
        list.append(li);
        index++;
      }
      article.append(list);
      continue;
    }

    const paragraphLines = [line];
    index++;
    while (index < lines.length && !isBlockStarter(lines, index)) {
      paragraphLines.push(lines[index]);
      index++;
    }
    const p = document.createElement("p");
    paragraphLines.forEach((entry, i) => {
      if (i > 0) p.append(document.createElement("br"));
      appendInline(p, entry);
    });
    article.append(p);
  }
  return article;
}
