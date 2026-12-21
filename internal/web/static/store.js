(function () {
  var root = document.getElementById("store-results");
  if (!root || !root.dataset.fragmentUrl) return;

  function showError() {
    root.removeAttribute("aria-busy");
    var section = document.createElement("section");
    section.className = "page stack";
    var message = document.createElement("p");
    message.className = "error";
    message.setAttribute("role", "alert");
    message.textContent = "Could not load the Store. Try again.";
    section.appendChild(message);
    if (root.dataset.fullUrl) {
      var actions = document.createElement("div");
      actions.className = "actions";
      var link = document.createElement("a");
      link.className = "button button-secondary";
      link.href = root.dataset.fullUrl;
      link.textContent = "Load results";
      actions.appendChild(link);
      section.appendChild(actions);
    }
    root.replaceChildren(section);
  }

  function load(url) {
    return fetch(url, { headers: { Accept: "text/html" } }).then(function (response) {
      if (!response.ok) throw new Error("HTTP " + response.status);
      return response.text();
    });
  }

  // Cards come first; when some still lack their details, a second fragment
  // with the complete cards replaces them.
  load(root.dataset.fragmentUrl)
    .then(function (html) {
      root.innerHTML = html;
      var pending = root.querySelector("[data-details-url]");
      if (!pending) {
        root.removeAttribute("aria-busy");
        return;
      }
      return load(pending.dataset.detailsUrl).then(
        function (html) {
          root.innerHTML = html;
          root.removeAttribute("aria-busy");
        },
        function () {
          root.querySelectorAll(".book-card > .skeleton-line").forEach(function (line) {
            line.remove();
          });
          root.removeAttribute("aria-busy");
        }
      );
    })
    .catch(showError);
})();
