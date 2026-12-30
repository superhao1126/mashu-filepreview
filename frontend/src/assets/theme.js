(() => {
  let savedTheme;
  try { savedTheme = localStorage.getItem("mashu-filepreview-theme"); } catch { /* Storage can be disabled. */ }
  const system = matchMedia("(prefers-color-scheme: dark)");
  const root = document.documentElement;
  root.dataset.theme = savedTheme === "light" || savedTheme === "dark" ? savedTheme : system.matches ? "dark" : "light";
  const syncLabel = () => {
    const button = document.querySelector("#theme");
    if (button) button.setAttribute("aria-label", root.dataset.theme === "dark" ? "切换到浅色主题" : "切换到深色主题");
  };
  document.addEventListener("DOMContentLoaded", () => {
    syncLabel();
    document.querySelector("#theme")?.addEventListener("click", () => {
      savedTheme = root.dataset.theme === "dark" ? "light" : "dark";
      root.dataset.theme = savedTheme;
      try { localStorage.setItem("mashu-filepreview-theme", savedTheme); } catch { /* Keep the session choice. */ }
      syncLabel();
    });
  });
  system.addEventListener("change", () => {
    if (savedTheme !== "light" && savedTheme !== "dark") {
      root.dataset.theme = system.matches ? "dark" : "light";
      syncLabel();
    }
  });
})();
