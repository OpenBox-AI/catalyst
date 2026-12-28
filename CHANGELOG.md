# Changelog

What changed for users in each OpenBox Catalyst release, newest first.

## 0.3.2

- When a rule you give in chat forbids a critical action, such as "do not publish anything", Catalyst now asks you before that action runs, even when its on-device check is off or unsure.
- On macOS, Catalyst confirms some explicit limits directly, such as "edit only this file" or a protected database, and asks you before an action breaks one. On Windows the on-device check still decides these.
- Catalyst checks your goal and the most relevant rules first, so they are less likely to be missed when time runs out.
- Publishing dry runs with npm, pnpm and cargo no longer count as publishing under a chat rule.
- Your coding agent gets a reminder when its edits drift from your goal.
- The standalone command line tool now reports the correct version. In 0.3.1 it reported 0.3.1-rc.1.
