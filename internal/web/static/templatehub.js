// Template Hub in the notes app: the WebView loads the page without
// credentials, so the list comes from the app's own bearer, and downloads go
// through the app's native bridge, which imports them as templates.
(function () {
  var root = document.getElementById("template-hub");
  var bridge = window.native;
  if (!root || !bridge || typeof bridge.getHeaders !== "function") return;
  var list = document.getElementById("template-hub-items");
  var buttons = {};

  function message(text) {
    var p = document.createElement("p");
    p.className = "error";
    p.setAttribute("role", "alert");
    p.textContent = text;
    list.prepend(p);
  }

  // Status values are the app's download states: 0 not started, 1 downloading,
  // 2 downloaded, 3 added to the templates, -1 failed.
  function show(button, status, percent) {
    button.dataset.status = status;
    button.disabled = status === 1 || status === 3;
    button.textContent =
      status === 3 ? "Added" : status === 2 ? "Add" : status === 1 ? (percent || 0) + "%" : status === -1 ? "Retry" : "Download";
  }

  // The app reports progress by calling window.refreshProgress({id, percent, status}).
  window.refreshProgress = function (event) {
    var button = event && buttons[event.id];
    if (button) show(button, event.status, event.percent);
  };

  function render(items) {
    if (!items.length) return;
    var grid = document.createElement("div");
    grid.className = "book-grid";
    items.forEach(function (item) {
      var card = document.createElement("article");
      card.className = "book-card";
      if (item.preview) {
        var img = document.createElement("img");
        img.className = "cover";
        img.src = item.preview;
        img.alt = "";
        card.appendChild(img);
      } else {
        var file = document.createElement("span");
        file.className = "asset asset-file";
        file.textContent = item.format;
        card.appendChild(file);
      }
      var name = document.createElement("h3");
      name.textContent = item.name;
      var meta = document.createElement("p");
      meta.className = "meta";
      meta.textContent = item.meta;
      var actions = document.createElement("div");
      actions.className = "actions";
      var button = document.createElement("button");
      button.className = "button";
      button.type = "button";
      button.addEventListener("click", function () {
        var payload = JSON.stringify(item.library);
        if (button.dataset.status === "2") bridge.addMaterials("[" + payload + "]");
        else bridge.downloadLibrary(payload);
        show(button, 1, 0);
      });
      buttons[item.library.id] = button;
      show(button, 0);
      actions.appendChild(button);
      card.append(name, meta, actions);
      grid.appendChild(card);
    });
    list.replaceChildren(grid);
    try {
      JSON.parse(bridge.checkLocalLibraries(JSON.stringify(items.map(function (item) { return item.library; })))).forEach(
        window.refreshProgress
      );
    } catch (e) {}
  }

  var headers;
  try {
    headers = JSON.parse(bridge.getHeaders());
  } catch (e) {
    return;
  }
  fetch(root.dataset.url, { headers: { Authorization: headers.authorization || "" }, cache: "no-store" })
    .then(function (response) {
      if (!response.ok) throw new Error("HTTP " + response.status);
      return response.json();
    })
    .then(function (body) {
      render(body.data || []);
      if (body.error) message(body.error);
    })
    .catch(function () {
      list.replaceChildren();
      message("Could not load your templates.");
    });
})();
