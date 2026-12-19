// Small behaviours for the whole site. There are no inline onclick or
// onsubmit attributes in the pages: the Content-Security-Policy refuses
// inline scripts, so everything that reacts to a click lives here.
(function () {
  "use strict";

  // ---- Toasts: a short message in the corner that closes by itself ----
  function setupToasts(root) {
    root.querySelectorAll(".toast:not([data-ready])").forEach(function (t) {
      t.dataset.ready = "1";
      var close = function () {
        t.classList.add("leaving");
        setTimeout(function () { t.remove(); }, 250);
      };
      t.querySelector(".toast-close").addEventListener("click", close);
      setTimeout(close, 5000);
    });
    // The message came in ?msg=...; take it off the address so reloading
    // or sharing the link does not show it again.
    var url = new URL(location.href);
    if (url.searchParams.has("msg")) {
      url.searchParams.delete("msg");
      history.replaceState(history.state, "", url.pathname + url.search + url.hash);
    }
  }

  // ---- Confirm: buttons or forms with data-confirm ask first, in a
  // dialog that matches the site instead of the browser's grey box ----
  var dialog;
  document.addEventListener("submit", function (e) {
    var form = e.target;
    var button = e.submitter;
    var message = (button && button.dataset.confirm) || form.dataset.confirm;
    if (!message || form.dataset.confirmed === "1") {
      delete form.dataset.confirmed;
      return;
    }
    dialog = dialog || document.getElementById("confirm-dialog");
    if (!dialog || typeof dialog.showModal !== "function") {
      if (!window.confirm(message)) { e.preventDefault(); e.stopImmediatePropagation(); }
      return;
    }
    // Stop here, before htmx sees the submit; send it again after "yes".
    e.preventDefault();
    e.stopImmediatePropagation();
    dialog.querySelector(".confirm-text").textContent = message;
    dialog.returnValue = "";
    dialog.onclose = function () {
      if (dialog.returnValue !== "yes") return;
      form.dataset.confirmed = "1";
      if (button) form.requestSubmit(button); else form.requestSubmit();
    };
    dialog.showModal();
  }, true);

  // ---- Forms that send themselves when a choice changes ----
  document.addEventListener("change", function (e) {
    if (e.target.matches("[data-autosubmit]") && e.target.form) e.target.form.requestSubmit();
  });

  // ---- Game picker: at most data-max games ----
  document.addEventListener("change", function (e) {
    var box = e.target.closest(".game-picker");
    if (!box || e.target.type !== "checkbox") return;
    var max = parseInt(box.dataset.max, 10) || 3;
    var picked = box.querySelectorAll("input[type=checkbox]:checked");
    var note = box.querySelector(".picker-note");
    if (picked.length > max) {
      e.target.checked = false;
      e.stopImmediatePropagation(); // do not search again for a choice we undid
      if (note) note.textContent = "เลือกได้ไม่เกิน " + max + " เกม เอาเกมที่เลือกไว้ออกก่อนถ้าอยากเปลี่ยน";
      return;
    }
    if (note) note.textContent = "เลือกแล้ว " + picked.length + " จาก " + max + " เกม";
  }, true);

  // ---- Countdown buttons: "send a new code" stays off until it may be
  // pressed again, and shows the seconds left so nobody has to count ----
  function setupCountdowns(root) {
    root.querySelectorAll("button[data-countdown]:not([data-ready])").forEach(function (b) {
      b.dataset.ready = "1";
      var left = parseInt(b.dataset.countdown, 10) || 0;
      if (left <= 0) return;
      var minutes = function (s) {
        return s >= 60 ? Math.floor(s / 60) + " นาที " + (s % 60) + " วินาที" : s + " วินาที";
      };
      b.disabled = true;
      var tick = function () {
        if (left <= 0) {
          b.disabled = false;
          b.textContent = b.dataset.label;
          return;
        }
        b.textContent = b.dataset.label + "ได้ในอีก " + minutes(left);
        left--;
        setTimeout(tick, 1000);
      };
      tick();
    });
  }

  function init(root) { setupToasts(root || document); setupCountdowns(root || document); }
  document.addEventListener("DOMContentLoaded", function () { init(document); });
  document.addEventListener("htmx:afterSettle", function (e) { init(e.target); });

  // The staff board reloads itself every minute. Skip a reload while staff
  // have a walk-in form open or are typing in the board, so nothing they
  // typed is wiped; the next minute tries again.
  document.addEventListener("htmx:beforeRequest", function (e) {
    var board = e.target;
    if (board.id !== "board") return;
    var active = document.activeElement;
    if (board.querySelector("details[open]") || (active && active !== document.body && board.contains(active) && active.matches("input, select, textarea"))) {
      e.preventDefault();
    }
  });
})();
