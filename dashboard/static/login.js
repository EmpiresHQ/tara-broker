/* login.js is the only script of the dashboard. It polls the status of the
   login whose progress area carries a data-status-url attribute, shows what
   came back, and stops as soon as the attempt is over. No framework, no build
   step, no inline code: the content security policy allows this file and
   nothing else. */
(function () {
	"use strict";

	var POLL_MS = 1000;

	var box = document.querySelector("[data-status-url]");
	if (!box) {
		return;
	}

	var statusURL = box.getAttribute("data-status-url");
	var image = box.querySelector("img.qr");
	var code = box.querySelector(".control-code .code");
	var failure = box.querySelector(".login-error");

	var timer = null;
	var stopped = false;

	function stop() {
		stopped = true;
		if (timer !== null) {
			clearTimeout(timer);
			timer = null;
		}
	}

	function later() {
		if (!stopped) {
			timer = setTimeout(poll, POLL_MS);
		}
	}

	// clear empties the progress area. Every update starts from it, because a
	// value the portal no longer reports is the previous attempt's: a stale QR
	// code on the screen invites the owner to scan an attempt that is gone.
	function clear() {
		if (image) {
			image.removeAttribute("src");
		}
		if (code) {
			code.textContent = "";
		}
		if (failure) {
			failure.textContent = "";
			failure.hidden = true;
		}
	}

	function fail(text) {
		stop();
		if (!failure) {
			return;
		}
		failure.textContent = text || "The login stopped. Open the page again.";
		failure.hidden = false;
	}

	// otherMethod reports whether the status belongs to an attempt of the other
	// method. The page was rendered for the method of the attempt it first
	// showed, so only that method's element is here, and the other method's
	// value has nowhere to go: the page has to be rendered again.
	function otherMethod(data) {
		if (data.qr && !image) {
			return true;
		}
		if (data.control_code && !code) {
			return true;
		}
		return false;
	}

	function show(data) {
		clear();

		// No state means no attempt any more: it was cancelled in another tab,
		// or the service was disabled there. Stop, so that a poll nobody is
		// waiting for stops renewing the admin session, and go back to the page
		// that can start a new attempt.
		if (!data.state) {
			stop();
			window.location.assign("/");
			return;
		}

		// The attempt is over. Nothing of it is shown and nothing of it is
		// updated: an answer that arrives late must not paint credentials over a
		// login that already ended, so the two terminal states are decided before
		// the method is looked at and before any value is set.
		if (data.state === "done") {
			stop();
			window.location.assign("/");
			return;
		}
		if (data.state === "failed") {
			fail(data.error);
			return;
		}

		// Only a login still in flight can be replaced by one of the other
		// method under this page.
		if (otherMethod(data)) {
			stop();
			window.location.reload();
			return;
		}

		if (data.qr && image) {
			image.setAttribute("src", data.qr);
		}
		if (data.control_code && code) {
			code.textContent = data.control_code;
		}

		later();
	}

	function poll() {
		timer = null;
		fetch(statusURL, {
			credentials: "same-origin",
			headers: { "Accept": "application/json" }
		}).then(function (response) {
			// fetch follows the 303 that the session guard answers with, so the
			// status request of a session that ended comes back as the login
			// page. That is not a status: parsing it as JSON throws, and a poll
			// that keeps retrying would leave the dead session's credentials on
			// the screen for ever.
			if (response.redirected) {
				stop();
				clear();
				window.location.assign("/login");
				return null;
			}
			if (response.status === 404) {
				// The service is gone from this daemon: polling again cannot help.
				stop();
				return null;
			}
			if (!response.ok) {
				throw new Error("status");
			}
			return response.json();
		}).then(function (data) {
			if (data) {
				show(data);
			}
		}).catch(function () {
			// One failed poll is not the end of the attempt: the daemon may be
			// busy. Try again unless something already stopped the loop.
			later();
		});
	}

	timer = setTimeout(poll, POLL_MS);
})();
