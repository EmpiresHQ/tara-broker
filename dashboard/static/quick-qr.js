(function () {
	"use strict";

	const dialog = document.querySelector(".qr-dialog");
	if (!dialog || !dialog.showModal) {
		return;
	}
	const prompt = dialog.querySelector(".qr-prompt");
	const retry = dialog.querySelector(".qr-retry");
	const close = dialog.querySelector(".qr-close");
	let current;

	function cancel(form, id) {
		// Dismiss only this attempt, even if the owner has already retried.
		const body = new URLSearchParams({ csrf: form.elements.csrf.value, attempt_id: id });
		fetch(form.action + "/cancel", { method: "POST", body, redirect: "manual" }).catch(() => {});
	}

	function failed(timedOut) {
		prompt.hidden = true;
		retry.hidden = false;
		retry.querySelector("[role=alert]").textContent = timedOut ? "Login timed out." : "Login failed.";
		retry.querySelector("button").focus();
	}

	async function start(form) {
		const run = { form };
		current = run;
		dialog.querySelector("#qr-service").textContent = form.dataset.title;
		prompt.hidden = false;
		retry.hidden = true;
		if (!dialog.open) {
			dialog.showModal();
		}
		close.focus();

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
			if (current !== run || !dialog.open) {
				cancel(form, attempt.attempt_id);
				return;
			}
			dialog.dataset.statusUrl = attempt.status_url;
			dialog.dataset.attemptId = attempt.attempt_id;
			dialog.dataset.deadlineRemainingMs = Math.max(1, attempt.deadline_remaining_ms - (Date.now() - started));
			run.stop = watchLogin(dialog, () => {
				current = null;
				dialog.close();
				window.location.reload();
			}, failed);
		} catch (error) {
			if (current === run && dialog.open) {
				failed(error.name === "TimeoutError");
			}
		}
	}

	close.addEventListener("click", () => dialog.close());
	dialog.addEventListener("close", () => {
		if (current && current.stop) {
			current.stop();
			cancel(current.form, dialog.dataset.attemptId);
		}
		current = null;
	});
	retry.querySelector("button").addEventListener("click", () => start(current.form));
	for (const form of document.querySelectorAll(".quick-qr")) {
		form.addEventListener("submit", event => {
			event.preventDefault();
			start(form);
		});
		form.hidden = false;
	}
})();
