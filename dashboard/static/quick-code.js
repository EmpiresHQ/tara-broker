// Stored Smart-ID push from the services list: the button shows the
// comparison code in place of its placeholder and the page reloads once the
// owner confirms on the phone.
(function () {
	"use strict";

	for (const form of document.querySelectorAll(".quick-code")) {
		const button = form.querySelector("button");
		let running = false;

		function done(state, title) {
			running = false;
			form.classList.remove("pending");
			form.classList.toggle("failed", state === "failed");
			button.title = title;
		}

		form.addEventListener("submit", async event => {
			event.preventDefault();
			if (running) {
				return;
			}
			running = true;
			form.classList.remove("failed");
			form.classList.add("pending");
			button.title = "Waiting for the Smart-ID push…";
			const started = Date.now();
			try {
				const response = await fetch(form.action, {
					method: "POST",
					body: new URLSearchParams(new FormData(form)),
					headers: { Accept: "application/json" },
					redirect: "error",
					signal: AbortSignal.timeout(15000)
				});
				if (!response.ok) {
					throw new Error("login");
				}
				const attempt = await response.json();
				form.dataset.statusUrl = attempt.status_url;
				form.dataset.attemptId = attempt.attempt_id;
				form.dataset.deadlineRemainingMs = Math.max(1, attempt.deadline_remaining_ms - (Date.now() - started));
				button.title = "Check that the phone shows this code, then enter PIN1";
				watchLogin(form, () => window.location.reload(), timedOut =>
					done("failed", timedOut ? "Login timed out. Click to try again." : "Login failed. Click to try again."));
			} catch (error) {
				done("failed", "Login failed. Click to try again.");
			}
		});
		form.hidden = false;
	}
})();
