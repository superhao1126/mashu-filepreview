export function createBlobURLStore() {
  const map = new Map();
  const revokeAll = () => {
    for (const url of map.values()) URL.revokeObjectURL(url);
    map.clear();
  };
  window.addEventListener("pagehide", revokeAll, { once: true });

  return {
    get(key, images) {
      if (!key || !images || !images[key]) return "";
      if (map.has(key)) return map.get(key);
      const entry = images[key];
      const binary = atob(entry.data || "");
      const bytes = new Uint8Array(binary.length);
      for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
      const blob = new Blob([bytes], { type: entry.mime || "image/png" });
      const url = URL.createObjectURL(blob);
      map.set(key, url);
      return url;
    },
    revokeAll,
  };
}

const allowedTags = new Set([
  "h1", "h2", "h3", "h4", "h5", "h6",
  "p", "div", "section", "article", "header", "footer", "main", "aside",
  "blockquote", "pre", "ul", "ol", "li", "dl", "dt", "dd",
  "table", "thead", "tbody", "tfoot", "tr", "th", "td",
  "figure", "figcaption", "hr", "details", "summary",
  "span", "strong", "b", "em", "i", "u", "s", "del", "ins",
  "code", "kbd", "samp", "sub", "sup", "small", "mark", "abbr", "q", "cite",
  "br", "a", "img",
]);

export function renderRichNodes(nodes, images, blobStore, options = {}) {
  const fragment = document.createDocumentFragment();
  if (!Array.isArray(nodes)) return fragment;
  const { onChapterLink } = options;

  function build(node) {
    if (!node) return null;
    if (!node.t) {
      return document.createTextNode(node.x || "");
    }
    const tag = String(node.t).toLowerCase();
    if (!allowedTags.has(tag)) return null;

    if (tag === "br" || tag === "hr") {
      return document.createElement(tag);
    }
    if (tag === "img") {
      const url = blobStore.get(node.s, images);
      if (!url) return null;
      const img = document.createElement("img");
      img.src = url;
      img.alt = node.a || "";
      img.loading = "lazy";
      return img;
    }

    const el = document.createElement(tag);
    if (node.al) {
      el.style.textAlign = node.al;
    }
    if (tag === "td" || tag === "th") {
      if (node.cs > 1) el.colSpan = node.cs;
      if (node.rs > 1) el.rowSpan = node.rs;
    }
    if (tag === "a") {
      const href = String(node.h || "");
      if (href.startsWith("#chapter:") && typeof onChapterLink === "function") {
        const targetIndex = Number(href.slice("#chapter:".length));
        el.href = href;
        el.addEventListener("click", event => {
          event.preventDefault();
          if (Number.isInteger(targetIndex) && targetIndex >= 0) {
            onChapterLink(targetIndex);
          }
        });
      } else if (/^(https?:|mailto:)/i.test(href)) {
        el.href = href;
        el.target = "_blank";
        el.rel = "noopener noreferrer";
      }
    }
    if (Array.isArray(node.c)) {
      for (const child of node.c) {
        const childEl = build(child);
        if (childEl) el.append(childEl);
      }
    }
    if (tag === "table") {
      const wrap = document.createElement("div");
      wrap.className = "rich-table-wrap";
      wrap.append(el);
      return wrap;
    }
    return el;
  }

  for (const node of nodes) {
    const el = build(node);
    if (el) fragment.append(el);
  }
  return fragment;
}
