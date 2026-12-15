# Follow-up

- [ ] Verify the privileged profile helper and Stash UI on a prepared test installation: create a profile, save JSON/TXT/PNG, reject stale versions and unauthorized or symlink paths, and confirm files are visible to PinProfit consumers without recreation. Requires separate live acceptance authorization.
- [x] Track pending file generations for groups configured with `recreate_on_file_change`; the single global Apply recreates mapped running services. Rollback restores env only; file contents remain current.
- [ ] Verify the installed privileged helper and actual Compose recreation for saved files, including failure/retry and pending-state persistence across a host restart. Offline Go tests and the PinProfit Compose model check do not establish live acceptance.
