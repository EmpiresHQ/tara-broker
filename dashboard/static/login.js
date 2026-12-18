/* login.js polls the status of the login identified by data-status-url.
   It stops when the attempt ends, clears expired frames on their own timer,
   and stops at the attempt deadline even when a poll stalls or fails. */
function watchLogin(box, onDone, onFailure) {
	"use strict";

	var POLL_MS = 1000;
	var DEADLINE_TEXT = "The login timed out. Start it again.";

	var statusURL = box.getAttribute("data-status-url");
	var attemptID = box.getAttribute("data-attempt-id");
	var image = box.querySelector("img.qr");
	var code = box.querySelector(".control-code .code");
	var failure = box.querySelector(".login-error");

	var timer = null;
	var frameTimer = null;
	var deadlineTimer = null;
	var frameGeneration = 0;
	var deadlineAt = 0;
	var stopped = false;

	// remaining reads a lifetime in milliseconds from a data attribute.
	function remaining(name) {
		var raw = box.getAttribute(name);
		if (!raw) {
			return 0;
		}
		var value = parseInt(raw, 10);
		if (!isFinite(value) || value <= 0) {
			return 0;
		}
		return value;
	}

	function stop() {
		stopped = true;
		clearFrame();
		if (timer !== null) {
			clearTimeout(timer);
			timer = null;
		}
		if (frameTimer !== null) {
			clearTimeout(frameTimer);
			frameTimer = null;
		}
		if (deadlineTimer !== null) {
			clearTimeout(deadlineTimer);
			deadlineTimer = null;
		}
		deadlineAt = 0;
	}

	function later() {
		if (!stopped) {
			timer = setTimeout(poll, POLL_MS);
		}
	}

	// clearFrame empties the picture and comparison code of one frame. A frame
	// timer calls it even when polling has stalled or keeps failing, so an old
	// QR code or comparison code cannot stay on the screen indefinitely.
	function clearFrame() {
		if (image) {
			image.removeAttribute("src");
		}
		if (code) {
			code.textContent = "";
		}
	}

	// clear empties the whole progress area, failure text included. Every
	// update starts from it, because a value the portal no longer reports is
	// the previous attempt's.
	function clear() {
		clearFrame();
		if (failure) {
			failure.textContent = "";
			failure.hidden = true;
		}
	}

	function expireFrame() {
		frameTimer = null;
		frameGeneration++;
		clearFrame();
	}

	function scheduleFrame(ms) {
		if (frameTimer !== null) {
			clearTimeout(frameTimer);
			frameTimer = null;
		}
		if (ms > 0) {
			frameTimer = setTimeout(expireFrame, ms);
		}
	}

	function expireDeadline() {
		deadlineTimer = null;
		deadlineAt = 0;
		stop();
		clear();
		fail(DEADLINE_TEXT);
	}

	function scheduleDeadlineAt(at) {
		if (deadlineTimer !== null) {
			clearTimeout(deadlineTimer);
			deadlineTimer = null;
		}
		if (at > 0) {
			deadlineAt = at;
			deadlineTimer = setTimeout(expireDeadline, Math.max(0, at - Date.now()));
		} else {
			deadlineAt = 0;
		}
	}

	function fail(text) {
		stop();
		if (onFailure) {
			onFailure(text === DEADLINE_TEXT);
			return;
		}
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

	function show(data, generation, requestStarted) {
		// A poll that was already in flight when the attempt deadline passed
		// must not restore credentials or restart polling.
		if (stopped) {
			return;
		}
		if (deadlineAt !== 0 && Date.now() >= deadlineAt) {
			expireDeadline();
			return;
		}
		clear();

		// A cancelled or replaced attempt must never display another tab's
		// credentials. The dialog offers retry in place.
		if (!data.state || (attemptID && data.attempt_id !== attemptID)) {
			if (onFailure) {
				fail();
				return;
			}
			stop();
			if (data.state) {
				window.location.reload();
			} else {
				window.location.assign("/");
			}
			return;
		}

		// The attempt is over. Nothing of it is shown and nothing of it is
		// updated: an answer that arrives late must not paint credentials over a
		// login that already ended, so the two terminal states are decided before
		// the method is looked at and before any value is set.
		if (data.state === "done") {
			stop();
			onDone();
			return;
		}
		if (data.state === "failed") {
			fail(data.error);
			return;
		}

		// Only a login still in flight can be replaced by one of the other
		// method under this page.
		if (otherMethod(data)) {
			if (onFailure) {
				fail();
				return;
			}
			stop();
			window.location.reload();
			return;
		}

		// Subtract the time this request spent in transit from the lifetimes
		// the server returned: a frame or attempt that expired while the
		// answer was on its way must not be displayed or kept alive.
		var elapsed = Math.max(0, Date.now() - requestStarted);
		var deadlineRemaining = typeof data.deadline_remaining_ms === "number" ? data.deadline_remaining_ms : 0;
		if (deadlineRemaining > 0) {
			var adjustedDeadline = deadlineRemaining - elapsed;
			if (adjustedDeadline <= 0) {
				expireDeadline();
				return;
			}
			var candidateDeadline = Date.now() + adjustedDeadline;
			if (deadlineAt === 0 || candidateDeadline < deadlineAt) {
				scheduleDeadlineAt(candidateDeadline);
			} else {
				// Keep the existing attempt deadline: a later response can
				// never extend it.
				scheduleDeadlineAt(deadlineAt);
			}
		} else if (deadlineAt !== 0) {
			// An unset lifetime field cannot remove an existing deadline.
			scheduleDeadlineAt(deadlineAt);
		}

		// A response that was in flight when the frame timer fired, or whose
		// frame expired in transit, belongs to an expired frame: clear it and
		// keep waiting for a fresh frame, but never restore its picture or
		// comparison code.
		var frameRemaining = typeof data.frame_remaining_ms === "number" ? data.frame_remaining_ms : 0;
		var expiredInTransit = false;
		if (frameRemaining > 0) {
			frameRemaining -= elapsed;
			if (frameRemaining <= 0) {
				frameRemaining = 0;
				expiredInTransit = true;
			}
		}
		var staleFrame = generation !== frameGeneration || expiredInTransit;
		if (!staleFrame) {
			scheduleFrame(frameRemaining);
			if (data.qr && image) {
				image.setAttribute("src", data.qr);
			}
			if (data.control_code && code) {
				code.textContent = data.control_code;
			}
		} else {
			if (expiredInTransit) {
				frameGeneration++;
			}
			clearFrame();
		}

		later();
	}

	function poll() {
		timer = null;
		if (stopped) {
			return;
		}
		var generation = frameGeneration;
		var requestStarted = Date.now();
		fetch(statusURL, {
			credentials: "same-origin",
			headers: { "Accept": "application/json" }
		}).then(function (response) {
			if (stopped) {
				return null;
			}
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
				fail();
				return null;
			}
			if (!response.ok) {
				throw new Error("status");
			}
			return response.json();
		}).then(function (data) {
			if (data && !stopped) {
				show(data, generation, requestStarted);
			}
		}).catch(function () {
			// One failed poll is not the end of the attempt: the daemon may be
			// busy. Try again unless something already stopped the loop. The
			// frame and deadline timers keep running independently.
			later();
		});
	}

	scheduleFrame(remaining("data-frame-remaining-ms"));
	var initialDeadline = remaining("data-deadline-remaining-ms");
	if (initialDeadline > 0) {
		scheduleDeadlineAt(Date.now() + initialDeadline);
	}
	poll();
	return stop;
}

const progress = document.querySelector("[data-status-url]");
if (progress) {
	watchLogin(progress, function () { window.location.assign("/"); });
}
