"use strict";
(function () {
  route("/folders", v => placeholder(v, "Server folders"));
  route("/folders/~new", v => placeholder(v, "New folder set"));
  route("/folders/:name", v => placeholder(v, v.params.name));
})();
