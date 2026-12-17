(function () {
	"use strict";
	var input = document.querySelector("[data-catalog-search]");
	if (!input) {
		return;
	}
	var entries = document.querySelectorAll("[data-catalog-entry]");
	var groups = document.querySelectorAll("[data-catalog-group]");
	var status = document.querySelector("[data-catalog-status]");

	function apply() {
		var query = input.value.trim().toLowerCase();
		var shown = 0;
		for (var i = 0; i < entries.length; i++) {
			var haystack = (entries[i].getAttribute("data-search") || entries[i].textContent || "").toLowerCase();
			var match = query === "" || haystack.indexOf(query) !== -1;
			entries[i].hidden = !match;
			if (match) {
				shown++;
			}
		}
		for (var g = 0; g < groups.length; g++) {
			var any = groups[g].querySelector("[data-catalog-entry]:not([hidden])");
			groups[g].hidden = !any;
		}
		if (status) {
			status.textContent = shown === 0 ? "No portals match." : "";
			status.hidden = shown !== 0;
		}
	}

	input.addEventListener("input", apply);
	apply();
})();
