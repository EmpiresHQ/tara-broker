"use strict";

for (const toggle of document.querySelectorAll(".service .summary[aria-controls]")) {
	const panel = document.getElementById(toggle.getAttribute("aria-controls"));
	toggle.addEventListener("click", () => {
		panel.hidden = !panel.hidden;
		toggle.setAttribute("aria-expanded", String(!panel.hidden));
	});
}

const search = document.querySelector("[data-service-search]");
const groups = document.querySelectorAll("[data-service-group]");
function filterServices() {
	const query = search.value.trim().toLowerCase();
	let total = 0;
	for (const group of groups) {
		let count = 0;
		for (const row of group.querySelectorAll("[data-service-entry]")) {
			row.hidden = !row.dataset.search.toLowerCase().includes(query);
			if (!row.hidden) count++;
		}
		group.hidden = count === 0;
		group.querySelector("h2 span").textContent = count;
		total += count;
	}
	document.querySelector("[data-service-empty]").hidden = total !== 0;
}
search.addEventListener("input", filterServices);
filterServices();
