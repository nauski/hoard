"use strict";
(function () {
  route("/restore", v => placeholder(v, "Restore files"));
  route("/restore/:host", v => placeholder(v, "Restore files"));
  route("/restore/:host/:id", v => placeholder(v, "Restore files"));
})();
