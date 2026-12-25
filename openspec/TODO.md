# Follow-up

- [ ] After deploying the timezone editor with PinProfit's scheduler, verify an authenticated Stash user can save each GMT offset, the selected offset persists after reload, and PinProfit schedules against it. Offline UI and save tests do not verify live deployment or scheduler behavior.

- [ ] Deploy matching Stash and PinProfit changes together, then verify authenticated file-path saves, hidden content statuses, helper access to root-owned Google directories, Compose bind mounts, recreation, and stale-version handling on a prepared host. Offline tests do not verify installed helper permissions or live service behavior.

- [ ] After deploying secret field status, verify “Set · Hidden” and “Unset” summaries with an authorized account; check file-path editors still describe paths without implying file contents.

- [ ] After deploying the Fal key placement, verify with authorized accounts that FAL_KEY appears beside PIN_FAL_MODEL, remains masked, saves to pin_generator, and respects mixed group permissions and Apply.

- [x] Deploy the content-profile navigation section on Datalix in binary `5d283b9`; service is active and the private login gate is verified below.
- [ ] With an authorized account, confirm the section appears once above service groups and the management link only appears for users who can write `text_generator` settings.

- [x] Deploy updated profile settings UI and top-level content profile navigation on Datalix. Binary `5d283b9` is active; private Tailscale `/` redirects to login (HTTP 303), `/login` loads (HTTP 200), with no auth bypass. Rollback copy is root-only at `/root/pinprofit-stash-env-rollback-5d283b9`.
- [ ] With an authorized account, smoke-test rendered profile-specific fields on Datalix. No authenticated session was used during deployment validation.
- [ ] Verify the privileged profile helper and Stash UI on a prepared test installation: create a profile, save JSON/TXT/PNG, reject stale versions and unauthorized or symlink paths, and confirm files are visible to PinProfit consumers without recreation. Requires separate live acceptance authorization.
- [ ] Install the restricted Stash profile socket and verify Unix group access and denial, fixed `/etc/pinprofit/demo/env-manager.json` and `text_generator` arguments, writable `/run/pinprofit-env` lock plus profile root, bounded request handling, and controller-to-Stash receipt recovery on a prepared test host. Linux Go package tests and two Python-to-Stash bridge tests passed on Voyar, but no installed socket or host-permission acceptance has run.
- [x] Track pending file generations for groups configured with `recreate_on_file_change`; the single global Apply recreates mapped running services. Rollback restores env only; file contents remain current.
- [ ] Verify the installed privileged helper and actual Compose recreation for saved files, including failure/retry and pending-state persistence across a host restart. Offline Go tests and the PinProfit Compose model check do not establish live acceptance.
- [x] Fix the stale `app/server/env_test.go` expectation and rerun `go test ./...` with the PostgreSQL Testcontainers fixture available.

- [ ] After deploying Stash first and PinProfit second, smoke-test the installed profile socket, root-owned manifest and privileged helper on a prepared host, including nested restore of extra files, lost-reply recovery and conflict handling. Offline Unix-socket bridge uses a test overlay and isolated Docker uses a synthetic manifest; neither verifies installed service permissions.
- [ ] After deploying the Google credential editor and shared AI profile settings with the matching PinProfit configuration, use an authorized account to verify the two Google credential editors, hidden legacy credential path, editable folder ID, OpenRouter/Fal and OpenAI field groups, shared Text Generator and Uniqualizer model controls with defaults, effective unsaved defaults, and shared Pin Generator image size. Confirm the empty Text Generator group stays hidden while pending/error state remains visible. No server or live authenticated UI changes were made in this task.
- [ ] After deploying the profile-enabled Stash UI, use an authorized account to confirm `PINTEREST_UI_LANG` is absent from all group rows and filtered results even when stale env/example entries exist, forged saves are rejected, and unrelated settings remain editable. No deployment or authenticated acceptance was performed.

## PinProfit — add-openai-generation-modes

- [ ] OAI-STASH-01 — По единому пакету PinProfit/openspec/changes/add-openai-generation-modes (CFG-01–04, задачи 1.3 и 4.1) обновить Shared AI → OpenAI, app/server/web/env.go и env_ui_test.go. Проверить 12 полей, произвольные модели, режимы, числа, PIN_OPENAI_QUALITY=low и PIN_OPENAI_COMPLEXITY=high с независимым «По умолчанию API», сохранение ключей и настроек PicoClaw.
- [ ] OAI-STASH-02 — После успешной Linux amd64 сборки и Go race suite на Voyar выполнить авторизованную проверку Save/Apply на тестовой установке с согласованным manifest. Проверить pending при сбое, сохранение активных заказов и автоматическое продолжение после успешной проверки устранения причины. Production не обновлять.
- [x] OAI-STASH-03 — Полный `go test -race ./...` прошёл на Voyar с изолированной сетью и временным localhost-пробросом PostgreSQL; локальный запуск не смог запустить Docker daemon.
- [ ] OAI-STASH-04 — Настроить `apply_signal_dir` и общий UID/доступ Stash и workers к batch-shared (0700, marker 0600); проверить успешный и неуспешный Apply, отказ записи marker, совпадение результата Apply с persistent history, pending retry и возобновление на реальной тестовой установке. Сборка и локальные тесты не проверяют Docker mount, production permissions и восстановление worker.

- [ ] OR-STASH-01 — Проверить пользовательский Save/Apply с произвольными совместимыми ID Fal и OpenRouter и отдельным качеством на тестовой установке.
