(function () {
	"use strict";

	// Only the detailed controls have names. The header is a shortcut for
	// selecting the two ordinary read-only rules, never a separate grant.
	function defaultScope(pick) {
		return pick.dataset.selector === "self" || pick.dataset.selector === "all_represented";
	}

	function setup(service) {
		const header = service.querySelector(".grant-everyone input");
		const picks = service.querySelectorAll("[data-grant-pick]");

		function sync() {
			let any = false;
			let everyone = true;
			for (const pick of picks) {
				const on = pick.querySelector('[name="grant"]').checked;
				const fields = pick.querySelectorAll("input:not([name=grant])");
				const summary = pick.querySelector(".pick-tools summary");
				if (summary) {
					const all = pick.querySelector("[name=alltools]").checked;
					const count = pick.querySelectorAll("[name=tool]:checked").length;
					summary.textContent = all ? "All tools" : count + (count === 1 ? " tool" : " tools");
				}
				if (on) any = true;
				if (on !== defaultScope(pick)) everyone = false;
				for (let i = 0; i < fields.length; i++) {
					fields[i].disabled = !on;
					if (on && fields[i].checked !== (fields[i].name === "alltools")) {
						everyone = false;
					}
				}
			}
			header.checked = everyone;
			header.indeterminate = any && !everyone;
		}

		header.addEventListener("change", () => {
			for (const pick of picks) {
				for (const field of pick.querySelectorAll("input")) {
					field.checked = field.name === "alltools" ||
						(field.name === "grant" && header.checked && defaultScope(pick));
				}
			}
		});
		service.addEventListener("change", sync);
		sync();
		header.parentElement.hidden = false;
	}

	for (const service of document.querySelectorAll(".grant-service")) {
		setup(service);
	}

	const filter = document.querySelector(".grant-filter");
	if (!filter) return;
	const input = filter.querySelector("input");
	const catalog = document.querySelector(".grant-catalog");
	function search() {
		const query = input.value.trim().toLowerCase();
		let any = false;
		for (const group of catalog.querySelectorAll(".grant-category")) {
			let matches = false;
			for (const service of group.querySelectorAll(".grant-service")) {
				service.hidden = !service.dataset.search.toLowerCase().includes(query);
				if (!service.hidden) matches = true;
			}
			group.hidden = !matches;
			if (matches) any = true;
		}
		filter.querySelector("[role=status]").hidden = any;
		catalog.hidden = !any;
		catalog.scrollTop = 0;
	}
	input.addEventListener("input", search);
	filter.hidden = false;
	search();
})();
