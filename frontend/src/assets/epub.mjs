import { createBlobURLStore, renderRichNodes } from "./rich-dom.mjs";

export function openEPUB(container, book, options) {
  const { pageParam, highlightText } = options;
  const chapters = Array.isArray(book?.chapters) ? book.chapters : [];
  if (chapters.length === 0) {
    const p = document.createElement("p");
    p.className = "page-error";
    p.textContent = "电子书无可阅读的章节内容。";
    container.replaceChildren(p);
    return;
  }

  const blobStore = createBlobURLStore();
  let chapterIndex = 0;
  const reqPage = Number(pageParam || 1);
  if (Number.isSafeInteger(reqPage)) {
    chapterIndex = Math.min(chapters.length - 1, Math.max(0, reqPage - 1));
  }
  let fontSize = 16;
  let sidebarCollapsed = false;

  // Header controls
  document.querySelector("#epub-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "epub-controls";
  nav.className = "image-controls";
  nav.setAttribute("aria-label", "电子书阅读控制");

  const makeBtn = (label, onClick) => {
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    b.addEventListener("click", onClick);
    return b;
  };
  const toggleTocBtn = makeBtn("隐藏目录", () => setSidebarCollapsed(!sidebarCollapsed));
  toggleTocBtn.className = "view-toggle";
  const prevBtn = makeBtn("‹ 上一章", () => selectChapter(chapterIndex - 1));
  const chapterOutput = document.createElement("output");
  chapterOutput.setAttribute("aria-live", "polite");
  const nextBtn = makeBtn("下一章 ›", () => selectChapter(chapterIndex + 1));
  const fontDecBtn = makeBtn("A−", () => setFontSize(fontSize - 2));
  const fontIncBtn = makeBtn("A+", () => setFontSize(fontSize + 2));

  nav.append(toggleTocBtn, prevBtn, chapterOutput, nextBtn, fontDecBtn, fontIncBtn);
  document.querySelector("header").append(nav);

  const root = document.createElement("div");
  root.className = "archive-view epub-view";

  // TOC sidebar
  const sidebar = document.createElement("aside");
  sidebar.className = "archive-sidebar epub-sidebar";
  sidebar.setAttribute("aria-label", "电子书目录");

  const bookCard = document.createElement("div");
  bookCard.className = "epub-book-meta";
  if (book.cover_image) {
    const coverURL = blobStore.get(book.cover_image, book.images);
    if (coverURL) {
      const img = document.createElement("img");
      img.className = "epub-cover";
      img.src = coverURL;
      img.alt = book.title || "封面";
      bookCard.append(img);
    }
  }
  const metaText = document.createElement("div");
  metaText.className = "epub-meta-text";
  const bookTitle = document.createElement("strong");
  bookTitle.textContent = book.title || "未命名电子书";
  metaText.append(bookTitle);
  if (book.author) {
    const author = document.createElement("span");
    author.textContent = book.author;
    metaText.append(author);
  }
  if (book.publisher) {
    const pub = document.createElement("span");
    pub.textContent = book.publisher;
    metaText.append(pub);
  }
  bookCard.append(metaText);

  const tocRegion = document.createElement("nav");
  tocRegion.className = "archive-tree epub-toc";
  tocRegion.setAttribute("aria-label", "章节目录");

  sidebar.append(bookCard, tocRegion);

  // Reading pane
  const readerPane = document.createElement("div");
  readerPane.className = "epub-reader-pane";
  const articleWrap = document.createElement("article");
  articleWrap.className = "epub-chapter rich-content";

  const chapterFooter = document.createElement("div");
  chapterFooter.className = "epub-chapter-nav";
  const footPrev = makeBtn("← 上一章", () => selectChapter(chapterIndex - 1));
  const footNext = makeBtn("下一章 →", () => selectChapter(chapterIndex + 1));
  chapterFooter.append(footPrev, footNext);

  readerPane.append(articleWrap, chapterFooter);
  root.append(sidebar, readerPane);
  container.replaceChildren(root);

  function setSidebarCollapsed(value) {
    sidebarCollapsed = value;
    root.classList.toggle("sidebar-collapsed", value);
    toggleTocBtn.textContent = value ? "显示目录" : "隐藏目录";
    toggleTocBtn.setAttribute("aria-pressed", String(value));
  }

  function setFontSize(next) {
    fontSize = Math.min(26, Math.max(12, next));
    articleWrap.style.fontSize = `${fontSize}px`;
  }

  const tocButtons = [];
  function buildTOC(items, depth, parentEl) {
    for (const item of items || []) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "archive-row epub-toc-item";
      btn.style.paddingLeft = `${0.75 + depth * 1.0}rem`;
      btn.textContent = item.title;
      btn.title = item.title;
      btn.dataset.chapter = String(item.chapter_index);
      btn.addEventListener("click", () => selectChapter(item.chapter_index));
      tocButtons.push(btn);
      parentEl.append(btn);
      if (Array.isArray(item.children) && item.children.length > 0) {
        buildTOC(item.children, depth + 1, parentEl);
      }
    }
  }
  buildTOC(book.toc || [], 0, tocRegion);

  function selectChapter(idx) {
    if (idx < 0 || idx >= chapters.length) return;
    chapterIndex = idx;
    const ch = chapters[idx];
    const body = renderRichNodes(ch.content, book.images, blobStore, {
      onChapterLink: targetIdx => selectChapter(targetIdx),
    });
    articleWrap.replaceChildren(body);
    if (typeof highlightText === "function") highlightText(articleWrap);

    readerPane.scrollTop = 0;
    chapterOutput.textContent = `${idx + 1} / ${chapters.length}`;
    prevBtn.disabled = footPrev.disabled = idx === 0;
    nextBtn.disabled = footNext.disabled = idx === chapters.length - 1;
    for (const btn of tocButtons) {
      const active = Number(btn.dataset.chapter) === idx;
      btn.classList.toggle("is-selected", active);
      if (active) btn.setAttribute("aria-current", "true");
      else btn.removeAttribute("aria-current");
    }
  }

  document.addEventListener("keydown", event => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (event.key === "ArrowLeft") selectChapter(chapterIndex - 1);
    else if (event.key === "ArrowRight") selectChapter(chapterIndex + 1);
  });

  setFontSize(fontSize);
  selectChapter(chapterIndex);
}
