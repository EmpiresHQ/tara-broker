// Stored Smart-ID push from the services list: the button shows the
// comparison code in place of its placeholder and the page reloads once the
// owner confirms on the phone.
(function () {
	"use strict";

	for (const form of document.querySelectorAll(".quick-code")) {
		const button = form.querySelector("button");
		const code = form.querySelector(".code");
		const state = form.closest(".service").querySelector(".state");
		const status = form.querySelector("[role=status]");
		const service = form.dataset.title;

		// watchLogin clears and repaints the code on each poll. Announce it
		// only when it changes, and clear the announcement on frame expiry.
		function progress() {
			if (!form.classList.contains("pending")) return;
			const digits = code.textContent;
			const message = digits
				? "Smart-ID code for " + service + ": " + digits.split("").join(" ") + ". If it matches your phone, enter PIN1."
				: "Waiting for a Smart-ID push for " + service + ".";
			if (status.textContent === message) return;
			state.textContent = digits ? "Check phone" : "Sending push…";
			button.title = digits ? "If the code matches your phone, enter PIN1" : "Waiting for the Smart-ID push…";
			status.textContent = message;
		}
		const observer = new MutationObserver(progress);
		observer.observe(code, { childList: true });

		function failed(timedOut) {
			form.classList.remove("pending");
			form.classList.add("failed");
			button.removeAttribute("aria-disabled");
			state.textContent = timedOut ? "Login timed out" : "Login failed";
			button.title = state.textContent + ". Click to try again.";
			button.setAttribute("aria-label", "Retry Smart-ID push for " + service);
			status.textContent = state.textContent + " for " + service + ". Try again.";
		}

		form.addEventListener("submit", async event => {
			event.preventDefault();
			if (form.classList.contains("pending")) {
				return;
			}
			form.classList.remove("failed");
			form.classList.add("pending");
			button.setAttribute("aria-disabled", "true");
			button.setAttribute("aria-label", "Smart-ID push for " + service);
			progress();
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
				watchLogin(form, () => {
					observer.disconnect();
					status.textContent = service + " connected.";
					window.location.reload();
				}, failed);
			} catch (error) {
				failed(error.name === "TimeoutError");
			}
		});
		form.hidden = false;
	}
})();
