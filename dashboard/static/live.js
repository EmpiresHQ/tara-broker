/* live.js polls the scoped status of one live login view. It shows only the
   fresh QR picture or comparison code, clears the prompt when the answer has
   none, and stops on expiry, failure or 404. It never navigates, stores or
   reads cookies. */
(function () {
	"use strict";

	var POLL_MS = 1000;
	var ENDED_TEXT = "The login is not available";

	var box = document.querySelector("[data-status-url]");
	if (!box) {
		return;
	}

	var statusURL = box.getAttribute("data-status-url");
	var state = box.querySelector(".state");
	var image = box.querySelector("img.qr");
	var codeBox = box.querySelector(".control-code");
	var code = box.querySelector(".control-code .code");

	var timer = null;
	var stopped = false;

	function clearPrompt() {
		if (image) {
			image.removeAttribute("src");
		}
		if (code) {
			code.textContent = "";
		}
		if (codeBox) {
			codeBox.hidden = true;
		}
	}

	function stop(text) {
		stopped = true;
		if (timer !== null) {
			clearTimeout(timer);
			timer = null;
		}
		clearPrompt();
		if (state) {
			state.textContent = text || ENDED_TEXT;
		}
	}

	function later() {
		if (!stopped) {
			timer = setTimeout(poll, POLL_MS);
		}
	}

	function show(data) {
		if (stopped) {
			return;
		}
		if (!data || !data.state || data.state === "done" || data.state === "failed") {
			stop(ENDED_TEXT);
			return;
		}
		clearPrompt();
		if (state) {
			if (data.state === "pending") {
				state.textContent = "Waiting for approval";
			} else if (data.state === "verifying") {
				state.textContent = "Checking your approval";
			} else {
				state.textContent = "Waiting for the login";
			}
		}
		if (image && data.qr) {
			image.setAttribute("src", data.qr);
		}
		if (code && codeBox && data.control_code) {
			code.textContent = data.control_code;
			codeBox.hidden = false;
		}
		later();
	}

	function poll() {
		timer = null;
		if (stopped) {
			return;
		}
		fetch(statusURL, {
			credentials: "same-origin",
			headers: { "Accept": "application/json" }
		}).then(function (response) {
			if (response.status === 404 || !response.ok) {
				stop(ENDED_TEXT);
				return null;
			}
			return response.json();
		}).then(function (data) {
			if (data) {
				show(data);
			}
		}).catch(function () {
			stop(ENDED_TEXT);
		});
	}

	poll();
})();
