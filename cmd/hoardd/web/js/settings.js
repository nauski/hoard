"use strict";
(function () {
  route("/settings", () => location.replace("#/settings/keep"));
  route("/settings/:section", v => placeholder(v, "Settings"));
})();
