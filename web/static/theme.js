// Runs in <head> before the page is drawn, so there is no flash of the
// wrong theme. The shop's look is the night theme; a visitor who picks the
// day theme keeps it, remembered in localStorage.
(function () {
  var saved = null;
  try { saved = localStorage.getItem("theme"); } catch (e) {}
  document.documentElement.dataset.theme = saved === "day" ? "day" : "night";
})();

// The button's words follow the theme through CSS (.if-day, .if-night), so
// they stay right after htmx swaps the page.
function toggleTheme() {
  var root = document.documentElement;
  var next = root.dataset.theme === "night" ? "day" : "night";
  root.dataset.theme = next;
  try { localStorage.setItem("theme", next); } catch (e) {}
}
