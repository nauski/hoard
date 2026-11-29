"use strict";
(function () {
  route("/storage", v => placeholder(v, "Storage"));
  route("/storage/new", v => placeholder(v, "Add a storage"));
  route("/storage/:id", v => placeholder(v, "Storage"));
})();
