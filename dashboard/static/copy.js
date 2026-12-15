"use strict";

function copyTarget(button) {
	const sourceId = button.dataset.copySource;
	if (sourceId) {
		const source = document.getElementById(sourceId);
		if (source) {
			return source.querySelector("code") || source;
		}
	}
	return document.querySelector(".token code");
}

function copyFeedback(button) {
	const statusId = button.dataset.copyStatus;
	if (statusId) {
		return document.getElementById(statusId);
	}
	return document.getElementById("copy-status");
}

for (const button of document.querySelectorAll("button[data-copy-source], #copy-token")) {
	const target = copyTarget(button);
	const feedback = copyFeedback(button);
	if (!target || !feedback) {
		continue;
	}
	button.hidden = false;
	button.addEventListener("click", async () => {
		try {
			await navigator.clipboard.writeText(target.textContent);
			feedback.textContent = "Copied";
		} catch {
			// Plain HTTP may not provide the Clipboard API.
			window.getSelection().selectAllChildren(target);
			feedback.textContent = "Token selected. Use your device’s Copy command.";
		}
	});
}
