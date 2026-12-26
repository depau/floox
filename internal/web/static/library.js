// The Library and book pages: dialogs, uploads and the Library's select mode.
document.querySelectorAll("[data-dialog]").forEach(function (button) {
  button.addEventListener("click", function () { document.getElementById(button.dataset.dialog).showModal(); });
});
document.querySelectorAll("[data-close]").forEach(function (button) {
  button.addEventListener("click", function () { button.closest("dialog").close(); });
});

// One request per file, so each can be as large as the server allows.
document.querySelectorAll("form[data-upload]").forEach(function (form) {
  var input = form.querySelector("input[type=file]"), bar = form.querySelector("progress");
  input.multiple = form.dataset.upload === "many";
  input.addEventListener("change", function () {
    var files = Array.from(input.files), total = files.length, done = 0, count = {};
    if (!total) return;
    bar.hidden = false;
    (function next() {
      var data = new FormData(form), x = new XMLHttpRequest();
      data.set(input.name, files[done]);
      function finish(result) {
        count[result] = (count[result] || 0) + 1;
        if (++done < total) return next();
        location.href = "/library?" + new URLSearchParams(Object.assign({ notice: "uploaded" }, count));
      }
      x.upload.onprogress = function (p) { if (p.lengthComputable) bar.value = 100 * (done + p.loaded / p.total) / total; };
      x.onload = function () {
        if (total === 1) { location.href = x.responseURL; return; }
        var at = new URL(x.responseURL), notice = at.searchParams.get("notice");
        finish(x.status !== 200 ? "failed" : at.pathname !== "/library" ? "n" : notice === "conflict" || notice === "invalid" ? notice : "failed");
      };
      x.onerror = function () { if (total === 1) form.submit(); else finish("failed"); };
      x.open("POST", form.action);
      x.send(data);
    })();
  });
});

(function () {
  var form = document.getElementById("pick");
  if (!form) return;
  var start = document.getElementById("pick-start"), boxes = Array.from(form.querySelectorAll("input[name=book]"));
  var all = form.querySelector("input[name=all]"), skip = form.querySelector("[data-skip]"), number = form.querySelector("[data-count]");
  function update() {
    var picked = boxes.filter(function (b) { return b.checked; });
    var n = all.checked ? +all.dataset.total : picked.length;
    var without = all.checked ? +all.dataset.nofile : picked.filter(function (b) { return "nofile" in b.dataset; }).length;
    number.textContent = n + " selected";
    skip.textContent = !without ? "" : without === 1 ? "1 has no source file, so Download books and Send to… will skip it."
      : without + " have no source file, so Download books and Send to… will skip them.";
    form.querySelectorAll("[data-needs]").forEach(function (b) { b.disabled = !n || b.dataset.needs === "file" && n === without; });
  }
  function mode(on) {
    form.classList.toggle("picking", on);
    start.hidden = on;
    form.querySelectorAll("a.book-card").forEach(function (a) { a.inert = on; });
    if (!on) form.reset();
    update();
  }
  function pick(everything) {
    boxes.forEach(function (b) { b.checked = true; });
    all.checked = everything;
    update();
  }
  start.hidden = false;
  start.addEventListener("click", function () {
    mode(true);
    if (form.getBoundingClientRect().top > innerHeight / 2) form.scrollIntoView(); // phones: past the filters
  });
  form.querySelector("[data-actions]").addEventListener("click", function () {
    this.setAttribute("aria-expanded", this.getAttribute("aria-expanded") !== "true");
  });
  form.querySelector("[data-cancel]").addEventListener("click", function () { mode(false); });
  form.querySelector("[data-page]").addEventListener("click", function () { pick(false); });
  form.querySelector("[data-all]").addEventListener("click", function () { pick(true); });
  boxes.forEach(function (b) { b.addEventListener("change", function () { all.checked = false; update(); }); });
  // Back from a book page: browsers restore the ticks, not the mode.
  addEventListener("pageshow", function () { mode(boxes.some(function (b) { return b.checked; })); });
})();
