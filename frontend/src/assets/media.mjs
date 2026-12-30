const SVG_NS = "http://www.w3.org/2000/svg";
const SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 2];

function formatDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds < 0) return "--:--";
  const total = Math.floor(seconds);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const mm = String(m).padStart(2, "0");
  const ss = String(s).padStart(2, "0");
  return h > 0 ? `${h}:${mm}:${ss}` : `${mm}:${ss}`;
}

function formatBytes(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10240 ? 1 : 0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function createAudioArtwork() {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 88 64");
  svg.setAttribute("class", "audio-artwork");
  svg.setAttribute("aria-hidden", "true");

  const bars = [
    { x: 14, y: 24, h: 16 },
    { x: 28, y: 14, h: 36 },
    { x: 42, y: 8, h: 48 },
    { x: 56, y: 18, h: 28 },
    { x: 70, y: 26, h: 12 },
  ];
  bars.forEach((bar, index) => {
    const rect = document.createElementNS(SVG_NS, "rect");
    rect.setAttribute("x", String(bar.x));
    rect.setAttribute("y", String(bar.y));
    rect.setAttribute("width", "6");
    rect.setAttribute("height", String(bar.h));
    rect.setAttribute("rx", "3");
    rect.setAttribute("class", `audio-bar audio-bar-${index + 1}`);
    svg.append(rect);
  });
  return svg;
}

export function openMedia(container, task, options) {
  const { grant, headers } = options || {};
  const isVideo = task.kind === "video";
  const streamURL = new URL(task.artifact_url, location.origin);
  if (grant) streamURL.searchParams.set("grant", grant);

  const mediaEl = document.createElement(isVideo ? "video" : "audio");
  mediaEl.className = isVideo ? "media-video" : "media-audio";
  mediaEl.controls = true;
  mediaEl.preload = "metadata";
  mediaEl.setAttribute("controlsList", "nodownload");
  if (isVideo) {
    mediaEl.playsInline = true;
  }
  mediaEl.src = streamURL.href;

  // Header controls
  document.querySelector("#media-controls")?.remove();
  const nav = document.createElement("nav");
  nav.id = "media-controls";
  nav.className = "image-controls";
  nav.setAttribute("aria-label", isVideo ? "视频播放控制" : "音频播放控制");

  const makeBtn = (label, title, onClick) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.textContent = label;
    if (title) {
      btn.title = title;
      btn.setAttribute("aria-label", title);
    }
    btn.addEventListener("click", onClick);
    return btn;
  };

  let speedIdx = SPEEDS.indexOf(1);
  const seekBy = delta => {
    if (!Number.isFinite(mediaEl.currentTime)) return;
    const max = Number.isFinite(mediaEl.duration) ? mediaEl.duration : Infinity;
    mediaEl.currentTime = Math.min(max, Math.max(0, mediaEl.currentTime + delta));
  };

  const backBtn = makeBtn("−10s", "后退 10 秒", () => seekBy(-10));
  const fwdBtn = makeBtn("+10s", "前进 10 秒", () => seekBy(10));
  const speedBtn = makeBtn("1×", "切换播放倍速", () => {
    speedIdx = (speedIdx + 1) % SPEEDS.length;
    mediaEl.playbackRate = SPEEDS[speedIdx];
  });
  const loopBtn = makeBtn("循环", "切换循环播放", () => {
    mediaEl.loop = !mediaEl.loop;
    loopBtn.setAttribute("aria-pressed", String(mediaEl.loop));
  });
  loopBtn.setAttribute("aria-pressed", "false");

  nav.append(backBtn, fwdBtn, speedBtn, loopBtn);

  if (isVideo && document.pictureInPictureEnabled && typeof mediaEl.requestPictureInPicture === "function") {
    const pipBtn = makeBtn("画中画", "切换画中画模式", async () => {
      try {
        if (document.pictureInPictureElement === mediaEl) {
          await document.exitPictureInPicture();
        } else {
          await mediaEl.requestPictureInPicture();
        }
      } catch {
        // Ignore PiP rejection (e.g. before metadata loads or blocked by user agent).
      }
    });
    nav.append(pipBtn);
  }
  document.querySelector("header").append(nav);

  // Stage layout
  const stage = document.createElement("div");
  stage.className = isVideo ? "media-stage is-video" : "media-stage is-audio";

  const formatPill = document.createElement("span");
  formatPill.className = "media-badge";
  formatPill.textContent = String(task.format || task.kind || "media").toUpperCase();

  const durationPill = document.createElement("span");
  durationPill.className = "media-meta-item";
  durationPill.textContent = "时长 --:--";

  const resolutionPill = document.createElement("span");
  resolutionPill.className = "media-meta-item";
  resolutionPill.hidden = true;

  const sizePill = document.createElement("span");
  sizePill.className = "media-meta-item";
  sizePill.hidden = true;

  const statePill = document.createElement("span");
  statePill.className = "media-meta-item";
  statePill.textContent = "就绪";

  const errorBanner = document.createElement("div");
  errorBanner.className = "media-error";
  errorBanner.setAttribute("role", "alert");
  errorBanner.hidden = true;

  const metaRow = document.createElement("div");
  metaRow.className = "media-meta-row";
  metaRow.append(formatPill, durationPill, resolutionPill, sizePill, statePill);

  if (isVideo) {
    const shell = document.createElement("section");
    shell.className = "video-shell";
    shell.setAttribute("aria-label", "视频播放器");

    const frame = document.createElement("div");
    frame.className = "video-frame";
    frame.append(mediaEl);

    const footer = document.createElement("div");
    footer.className = "video-footer";
    const hint = document.createElement("span");
    hint.className = "media-hint";
    hint.textContent = "空格播放/暂停 · ←/→ 快退快进 · M 静音";
    footer.append(metaRow, hint);

    shell.append(frame, errorBanner, footer);
    stage.append(shell);
  } else {
    const card = document.createElement("section");
    card.className = "audio-card";
    card.setAttribute("aria-label", "音频播放器");

    const visual = document.createElement("div");
    visual.className = "audio-visual";
    visual.append(createAudioArtwork());

    const title = document.createElement("h2");
    title.className = "audio-title";
    title.textContent = task.name || "音频文件";

    const hint = document.createElement("p");
    hint.className = "media-hint";
    hint.textContent = "支持 HTTP Range 分段缓冲与拖动定位 · 空格播放/暂停 · ←/→ 快退快进 · M 静音";

    card.append(visual, title, metaRow, mediaEl, errorBanner, hint);
    stage.append(card);
  }

  container.replaceChildren(stage);

  // Fetch Content-Length via HEAD so file size is shown without downloading the body.
  fetch(task.artifact_url, { method: "HEAD", headers, credentials: "omit" })
    .then(res => {
      if (!res.ok) return;
      const len = Number(res.headers.get("content-length"));
      const formatted = formatBytes(len);
      if (formatted) {
        sizePill.textContent = formatted;
        sizePill.hidden = false;
      }
    })
    .catch(() => {});

  function showMediaError(text) {
    errorBanner.textContent = text;
    errorBanner.hidden = false;
    statePill.textContent = "播放失败";
    stage.classList.remove("is-playing");
  }

  mediaEl.addEventListener("loadedmetadata", () => {
    errorBanner.hidden = true;
    durationPill.textContent = `时长 ${formatDuration(mediaEl.duration)}`;
    if (isVideo && mediaEl.videoWidth > 0 && mediaEl.videoHeight > 0) {
      resolutionPill.textContent = `${mediaEl.videoWidth} × ${mediaEl.videoHeight}`;
      resolutionPill.hidden = false;
    }
  });
  mediaEl.addEventListener("play", () => {
    stage.classList.add("is-playing");
    statePill.textContent = "播放中";
  });
  mediaEl.addEventListener("pause", () => {
    stage.classList.remove("is-playing");
    statePill.textContent = mediaEl.ended ? "已播放完" : "已暂停";
  });
  mediaEl.addEventListener("ended", () => {
    stage.classList.remove("is-playing");
    statePill.textContent = "已播放完";
  });
  mediaEl.addEventListener("ratechange", () => {
    speedBtn.textContent = `${mediaEl.playbackRate}×`;
  });
  mediaEl.addEventListener("error", async () => {
    const code = mediaEl.error?.code;
    if (code === 1) return; // MEDIA_ERR_ABORTED
    try {
      const probe = await fetch(task.artifact_url, { method: "HEAD", headers, credentials: "omit" });
      if (probe.status === 401 || probe.status === 404) {
        showMediaError("预览链接已过期或当前无权访问，请从业务系统重新打开文件。");
        return;
      }
    } catch {
      if (code === 2) {
        showMediaError("网络中断，无法继续加载音视频流，请检查网络后重试。");
        return;
      }
    }
    if (code === 2) {
      showMediaError("音视频流加载中断，请刷新页面重试。");
      return;
    }
    showMediaError(
      isVideo
        ? "当前浏览器不支持此视频编码格式或文件已损坏（MP4 建议使用 H.264/AAC，WebM 建议使用 VP8/VP9/Opus）。"
        : "当前浏览器不支持此音频编码格式或文件已损坏（建议使用标准 MP3、WAV 或 AAC M4A）。",
    );
  });

  document.addEventListener("keydown", event => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    const tag = event.target?.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || tag === "BUTTON" || event.target === mediaEl) {
      return;
    }
    if (event.key === " " || event.code === "Space") {
      event.preventDefault();
      if (mediaEl.paused) void mediaEl.play().catch(() => {});
      else mediaEl.pause();
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      seekBy(-5);
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      seekBy(5);
    } else if (event.key === "m" || event.key === "M") {
      mediaEl.muted = !mediaEl.muted;
    }
  });

  window.addEventListener("pagehide", () => {
    mediaEl.pause();
    mediaEl.removeAttribute("src");
    mediaEl.load();
  }, { once: true });
}
