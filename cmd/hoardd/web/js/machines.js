"use strict";
(function () {
  route("/machines", v => placeholder(v, "Machines"));
  route("/machines/~new", v => placeholder(v, "Add a machine"));
  route("/machines/:host", v => placeholder(v, v.params.host));
})();
