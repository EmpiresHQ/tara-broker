"use strict";

const copy = document.getElementById("copy-token");
const token = document.querySelector(".token code");
const feedback = document.getElementById("copy-status");

copy.hidden = false;
copy.addEventListener("click", async () => {
	try {
		await navigator.clipboard.writeText(token.textContent);
		feedback.textContent = "Copied";
	} catch {
		// Plain HTTP may not provide the Clipboard API.
		window.getSelection().selectAllChildren(token);
		feedback.textContent = "Token selected. Use your device’s Copy command.";
	}
});
