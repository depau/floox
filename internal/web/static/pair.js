// Pairing pages: WebUSB check, time left on the code, and progress polling.
(function () {
  var main = document.getElementById("main");

  function setup() {
    if (!navigator.usb) {
      main.querySelectorAll("[data-usb]").forEach(function (el) { el.dataset.usb = "missing"; });
    }
    main.querySelectorAll("[data-left]").forEach(function (el) {
      el.deadline = Date.now() + el.dataset.left * 1000;
    });
  }

  function refresh() {
    return fetch(location.href).then(function (response) {
      if (response.redirected) return location.assign(response.url);
      return response.text().then(function (html) {
        var page = new DOMParser().parseFromString(html, "text/html").getElementById("main");
        if (!page) return;
        main.replaceChildren.apply(main, Array.from(page.childNodes));
        setup();
      });
    });
  }

  // The tablet's page counts minutes: every change repaints an e-ink screen.
  function tick() {
    var expired = false;
    main.querySelectorAll("[data-left]").forEach(function (el) {
      var left = Math.max(0, Math.ceil((el.deadline - Date.now()) / 1000));
      var text = "minutes" in el.dataset
        ? Math.ceil(left / 60) + " min"
        : Math.floor(left / 60) + " min " + String(left % 60).padStart(2, "0") + " s";
      if (el.textContent !== text) el.textContent = text;
      if (left === 0) expired = true;
    });
    (expired ? refresh().catch(function () {}) : Promise.resolve()).then(function () { setTimeout(tick, 1000); });
  }

  function poll() {
    var root = main.querySelector("[data-status-url]");
    if (!root) return;
    fetch(root.dataset.statusUrl)
      .then(function (response) {
        if (response.redirected) return location.reload();
        return response.json().then(function (status) {
          if (status.state !== root.dataset.state || String(status.opened) !== root.dataset.opened) return refresh();
        });
      })
      .catch(function () {})
      .then(function () { setTimeout(poll, 3000); });
  }

  setup();
  tick();
  poll();
})();
