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

  fetch(root.dataset.fragmentUrl, { headers: { Accept: "text/html" } })
    .then(function (response) {
      if (!response.ok) throw new Error("HTTP " + response.status);
      return response.text();
    })
    .then(function (html) {
      root.innerHTML = html;
      root.removeAttribute("aria-busy");
    })
    .catch(showError);
})();
