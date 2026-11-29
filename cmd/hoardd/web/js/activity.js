"use strict";
(function () {
  route("/activity", v => placeholder(v, "Activity"));
  route("/activity/:key", v => placeholder(v, "Activity"));
})();
