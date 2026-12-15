# Follow-up

- [ ] Verify the privileged profile helper and Stash UI on a prepared test installation: create a profile, save JSON/TXT/PNG, reject stale versions and unauthorized or symlink paths, and confirm files are visible to PinProfit consumers without recreation. Requires separate live acceptance authorization.
- [ ] Install the restricted Stash profile socket and verify Unix group access, fixed `/etc/pinprofit/demo/env-manager.json` and `text_generator` arguments, writable `/run/pinprofit-env` lock plus profile root, bounded request handling, and controller-to-Stash receipt recovery on a prepared test host. No live socket acceptance has run.
- [x] Track pending file generations for groups configured with `recreate_on_file_change`; the single global Apply recreates mapped running services. Rollback restores env only; file contents remain current.
- [ ] Verify the installed privileged helper and actual Compose recreation for saved files, including failure/retry and pending-state persistence across a host restart. Offline Go tests and the PinProfit Compose model check do not establish live acceptance.
- [ ] Fix the stale `app/server/env_test.go` expectation (`Pending services: text` vs current `Services to recreate: text`) and rerun `go test ./...` with the PostgreSQL Testcontainers fixture available; current full-suite run also stalled starting that fixture.
