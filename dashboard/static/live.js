/* live.js polls the scoped status of one live login view. It shows only the
   fresh QR picture or comparison code, clears the prompt when the answer has
   none, and stops on expiry, failure or 404. For an approved widget surface
   it claims the one controller, waits for a ready message from the exact
   approved frame, sends the launch once, and posts the one opaque result to
   the same-origin handler. It never navigates, stores or reads cookies. */
(function () {
	"use strict";

	var POLL_MS = 1000;
	var ENDED_TEXT = "The login is not available";
	var READY_TYPE = "tara-widget-ready";
	var LAUNCH_TYPE = "tara-widget-launch";
	var RESULT_TYPE = "tara-widget-result";
	var WIDGET_VERSION = 1;

	var box = document.querySelector("[data-status-url]");
	if (!box) {
		return;
	}

	var statusURL = box.getAttribute("data-status-url");
	var state = box.querySelector(".state");
	var image = box.querySelector("img.qr");
	var codeBox = box.querySelector(".control-code");
	var code = box.querySelector(".control-code .code");
	var frame = box.querySelector("iframe.widget-frame");
	var frameOrigin = frame ? (frame.getAttribute("data-frame-origin") || "") : "";
	var framePath = frame ? (frame.getAttribute("data-frame-path") || "") : "";
	var claimURL = frame ? (frame.getAttribute("data-claim-url") || "") : "";
	var resultURL = frame ? (frame.getAttribute("data-result-url") || "") : "";
	var nonce = frame ? (frame.getAttribute("data-nonce") || "") : "";
	var integration = !!(frame && frameOrigin && framePath && claimURL && resultURL && nonce);

	var timer = null;
	var expiryTimer = null;
	var stopped = false;
	var claimed = false;
	var phase = "idle";
	var launch = null;
	var resultPosted = false;

	function expired() {
		return !!(launch && typeof launch.until === "number" && launch.until * 1000 <= Date.now());
	}

	function clearExpiry() {
		if (expiryTimer !== null) {
			clearTimeout(expiryTimer);
			expiryTimer = null;
		}
	}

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

	function clearFrame() {
		clearExpiry();
		if (frame) {
			frame.hidden = true;
			frame.removeAttribute("src");
			if (frame.parentNode) {
				frame.parentNode.removeChild(frame);
			}
			frame = null;
		}
		frameOrigin = "";
		framePath = "";
		claimURL = "";
		resultURL = "";
		nonce = "";
		integration = false;
		launch = null;
		if (phase !== "result") {
			phase = "idle";
		}
	}

	function stop(text) {
		stopped = true;
		if (timer !== null) {
			clearTimeout(timer);
			timer = null;
		}
		clearPrompt();
		clearFrame();
		if (state) {
			state.textContent = text || ENDED_TEXT;
		}
	}

	function later() {
		if (!stopped) {
			timer = setTimeout(poll, POLL_MS);
		}
	}

	function exactSchema(value, keys) {
		if (!value || typeof value !== "object" || Array.isArray(value)) {
			return false;
		}
		var own = Object.keys(value);
		if (own.length !== keys.length) {
			return false;
		}
		for (var i = 0; i < keys.length; i++) {
			if (!Object.prototype.hasOwnProperty.call(value, keys[i])) {
				return false;
			}
		}
		return true;
	}

	function safePath(value) {
		return typeof value === "string" && value.length > 0 && value.length <= 2048 &&
			value.charAt(0) === "/" && value.charAt(1) !== "/" &&
			value.indexOf("?") === -1 && value.indexOf("#") === -1 &&
			value.indexOf("\\") === -1;
	}

	function boundedText(value, allowEmpty) {
		return typeof value === "string" && (!allowEmpty ? value.length > 0 : true) &&
			value.length <= 4096;
	}

	function validLaunch(value) {
		if (!exactSchema(value, [
			"origin", "path", "session_token", "state", "challenge", "method", "until"
		])) {
			return false;
		}
		if (value.origin !== frameOrigin || value.path !== framePath || !safePath(value.path)) {
			return false;
		}
		if (!boundedText(value.session_token, false) || !boundedText(value.state, true) ||
			!boundedText(value.challenge, false) || !boundedText(value.method, false)) {
			return false;
		}
		return typeof value.until === "number" && value.until > 0;
	}

	function armExpiry() {
		clearExpiry();
		if (!launch || typeof launch.until !== "number") {
			return false;
		}
		var remaining = launch.until * 1000 - Date.now();
		if (remaining <= 0) {
			stop(ENDED_TEXT);
			return false;
		}
		expiryTimer = setTimeout(function () {
			expiryTimer = null;
			stop(ENDED_TEXT);
		}, remaining);
		return true;
	}

	function postResult(data) {
		if (expired()) {
			stop(ENDED_TEXT);
			return;
		}
		var payload = {
			nonce: nonce,
			challenge: data.challenge,
			return_token: data.return_token,
			state: data.state
		};
		fetch(resultURL, {
			method: "POST",
			credentials: "same-origin",
			headers: {
				"Accept": "application/json",
				"Content-Type": "application/json"
			},
			body: JSON.stringify(payload)
		}).then(function (response) {
			if (stopped) {
				return;
			}
			if (response.status !== 204) {
				stop(ENDED_TEXT);
				return;
			}
			clearPrompt();
			clearFrame();
			phase = "result";
		}).catch(function () {
			stop(ENDED_TEXT);
		});
	}

	function onMessage(event) {
		if (stopped || !frame || !launch) {
			return;
		}
		if (event.origin !== frameOrigin) {
			return;
		}
		if (event.source !== frame.contentWindow) {
			return;
		}
		var data = event.data;
		if (!data || typeof data !== "object" || Array.isArray(data)) {
			return;
		}
		if (data.type === READY_TYPE) {
			if (phase !== "loading") {
				return;
			}
			if (!exactSchema(data, ["type", "version"]) || data.version !== WIDGET_VERSION) {
				return;
			}
			if (expired()) {
				stop(ENDED_TEXT);
				return;
			}
			phase = "launch";
			frame.hidden = false;
			frame.contentWindow.postMessage({
				type: LAUNCH_TYPE,
				version: WIDGET_VERSION,
				session_token: launch.session_token,
				state: launch.state,
				challenge: launch.challenge,
				method: launch.method,
				until: launch.until
			}, frameOrigin);
			return;
		}
		if (data.type === RESULT_TYPE) {
			if (phase !== "launch" || resultPosted) {
				return;
			}
			if (expired()) {
				stop(ENDED_TEXT);
				return;
			}
			if (!exactSchema(data, [
				"type", "version", "challenge", "return_token", "state"
			]) || data.version !== WIDGET_VERSION) {
				return;
			}
			if (typeof data.challenge !== "string" || data.challenge !== launch.challenge) {
				return;
			}
			if (!boundedText(data.return_token, false) || typeof data.state !== "string" ||
				data.state !== launch.state) {
				return;
			}
			resultPosted = true;
			phase = "result";
			postResult(data);
		}
	}

	function startClaim() {
		if (!integration || claimed || stopped) {
			return;
		}
		claimed = true;
		phase = "claim";
		fetch(claimURL, {
			method: "POST",
			credentials: "same-origin",
			headers: {
				"Accept": "application/json",
				"Content-Type": "application/json"
			},
			body: JSON.stringify({ nonce: nonce })
		}).then(function (response) {
			if (stopped) {
				return null;
			}
			if (!response.ok) {
				phase = "waiting";
				return null;
			}
			return response.json();
		}).then(function (data) {
			if (!data || stopped) {
				return;
			}
			if (!validLaunch(data)) {
				phase = "waiting";
				return;
			}
			launch = data;
			if (expired()) {
				stop(ENDED_TEXT);
				return;
			}
			if (!armExpiry()) {
				return;
			}
			phase = "loading";
			frame.hidden = true;
			frame.setAttribute("src", frameOrigin + launch.path);
		}).catch(function () {
			phase = "waiting";
		});
	}

	function show(data) {
		if (stopped) {
			return;
		}
		if (!data || !data.state || data.state === "done" || data.state === "failed") {
			stop(ENDED_TEXT);
			return;
		}
		if (expired()) {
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
		if (integration && !claimed && data.state === "pending") {
			startClaim();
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

	window.addEventListener("message", onMessage);
	poll();
})();
