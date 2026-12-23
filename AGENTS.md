# Rules for agents

Start with [docs/HANDOFF.md](docs/HANDOFF.md) and [docs/plan/README.md](docs/plan/README.md).

## No personal data in the repository

**This repository is public.** Real personal data has reached it before, through `LOG.md`. It must not happen again, and deleting a line later does not remove it from the git history.

Never put any of this in a commit, a commit message, a branch name, a tag, an issue or a pull request:

- personal codes (isikukood), names, birth dates, phone numbers, e-mail or home addresses of the owner, the family or any other real person;
- health and tax data, appointments, referrals, doctors of a real person, document numbers and balances;
- ids the portal gave to a real record: bookings, referrals, slots, prescriptions, sessions;
- tokens, cookies, passwords, PINs and raw portal answers.

Write instead:

- **In `LOG.md` and `docs/`:** what was measured, not whose data it was: "the owner", "a child", `<personal code>`, key names, types, statuses. Never paste a live answer.
- **In fixtures and tests:** invented values, such as `MARI MAASIKAS` and `00000000000`. Build them by hand from the shape; do not edit a real answer.
- **Raw recordings of live traffic:** only outside the repository, in `~/.local/state/`, mode `0600`.

Before every commit read `git diff --cached` with this list in mind. If real data is already committed, stop, do not push, and tell the owner. If it is already pushed, tell the owner at once: do not quietly fix it in the next commit.
