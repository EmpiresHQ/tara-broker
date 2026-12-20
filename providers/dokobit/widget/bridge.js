/* Bridge between an approved broker viewer and the Dokobit identity SDK.
   It runs only on the separately approved wrapper origin, keeps no cookies or
   storage, accepts one launch from the exact configured parent origin and
   source, and posts the one opaque return token once. */
(function () {
	"use strict";

	var VERSION = 1;
	var READY_TYPE = "tara-widget-ready";
	var LAUNCH_TYPE = "tara-widget-launch";
	var RESULT_TYPE = "tara-widget-result";
	var SUPPORTED_METHODS = ["smartid-code"];
	var MAX_TEXT = 4096;

	var meta = document.querySelector('meta[name="tara-widget-parent"]');
	var parentOrigin = meta ? exactOrigin(meta.getAttribute("content") || "") : "";
	var container = document.getElementById("dokobit-identity");
	if (!parentOrigin || !container) {
		return;
	}

	var launch = null;
	var launched = false;
	var resultPosted = false;
	var finished = false;
	var expiryTimer = null;

	function exactOrigin(raw) {
		if (typeof raw !== "string" || raw.length === 0 || raw.length > 512 || raw.trim() !== raw) {
			return "";
		}
		var parsed;
		try {
			parsed = new URL(raw);
		} catch (error) {
			return "";
		}
		if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
			return "";
		}
		if (!parsed.host || parsed.username || parsed.password || parsed.search || parsed.hash) {
			return "";
		}
		if (parsed.pathname !== "/" && parsed.pathname !== "") {
			return "";
		}
		return raw === parsed.origin ? raw : "";
	}

	function boundedText(value, allowEmpty) {
		return typeof value === "string" && (!allowEmpty ? value.length > 0 : true) &&
			value.length <= MAX_TEXT;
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

	function clearExpiry() {
		if (expiryTimer !== null) {
			clearTimeout(expiryTimer);
			expiryTimer = null;
		}
	}

	function teardown() {
		if (finished) {
			return;
		}
		finished = true;
		clearExpiry();
		window.removeEventListener("message", onMessage);
		if (container) {
			container.textContent = "";
		}
		launch = null;
	}

	function expired() {
		return !launch || Date.now() >= launch.until * 1000;
	}

	function validLaunch(data) {
		if (!exactSchema(data, [
			"type", "version", "session_token", "state", "challenge", "method", "until"
		])) {
			return false;
		}
		if (data.type !== LAUNCH_TYPE || data.version !== VERSION) {
			return false;
		}
		if (SUPPORTED_METHODS.indexOf(data.method) === -1) {
			return false;
		}
		if (!boundedText(data.session_token, false) || !boundedText(data.challenge, false)) {
			return false;
		}
		if (!boundedText(data.state, true)) {
			return false;
		}
		return typeof data.until === "number" && isFinite(data.until) && data.until > 0;
	}

	function postResult(returnToken) {
		if (finished || resultPosted || expired()) {
			teardown();
			return;
		}
		if (!boundedText(returnToken, false)) {
			return;
		}
		resultPosted = true;
		window.parent.postMessage({
			type: RESULT_TYPE,
			version: VERSION,
			challenge: launch.challenge,
			return_token: returnToken,
			state: launch.state
		}, parentOrigin);
		teardown();
	}

	function start(data) {
		if (launched) {
			return;
		}
		launched = true;
		launch = data;
		var remaining = launch.until * 1000 - Date.now();
		if (remaining <= 0) {
			teardown();
			return;
		}
		expiryTimer = setTimeout(function () {
			expiryTimer = null;
			teardown();
		}, remaining);
		if (typeof window.DokobitIdentity !== "function") {
			teardown();
			return;
		}
		try {
			new window.DokobitIdentity({
				sessionToken: data.session_token,
				container: container,
				callback: function (token) {
					if (typeof token === "string") {
						postResult(token);
					}
				}
			});
		} catch (error) {
			teardown();
		}
	}

	function onMessage(event) {
		if (finished || event.origin !== parentOrigin || event.source !== window.parent) {
			return;
		}
		var data = event.data;
		if (!data || data.type !== LAUNCH_TYPE) {
			return;
		}
		if (!validLaunch(data)) {
			return;
		}
		if (Date.now() >= data.until * 1000) {
			teardown();
			return;
		}
		start(data);
	}

	window.addEventListener("message", onMessage);
	window.parent.postMessage({ type: READY_TYPE, version: VERSION }, parentOrigin);
})();
