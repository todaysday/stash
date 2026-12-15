# Restricted profile operation socket

The profile socket gives the PinProfit controller one Stash profile operation
per connection. Install `stash-profile.socket` and
`stash-profile@.service` under `/etc/systemd/system`. The service template is
fixed for the PinProfit `demo` installation: it reads
`/etc/pinprofit/demo/env-manager.json`, authorizes the `text_generator` group,
and writes `/etc/pinprofit/demo/content_profiles`. The manifest's `text_generator`
group must use that profile root. For another installation, update all three
service values together. Clients cannot provide or override them.

The manifest lock must be under `/run/pinprofit-env`, which the unit grants as
writable so profile operations serialize with Stash environment operations.
Create the lock through the existing PinProfit env-manager tmpfiles setup before
starting the socket. The profile root and lock path must match the unit's
`ReadWritePaths` entries whenever installation paths change.

Create the `pinprofit-controller` group and add only the controller service
account. Install `stash-profile.conf` under `/etc/tmpfiles.d`, then run
`systemd-tmpfiles --create /etc/tmpfiles.d/stash-profile.conf`. Enable the
socket with `systemctl enable --now stash-profile.socket`.
The socket is owned by root and grants that group connect access. The activated
helper runs as root, matching the `env-helper` privilege boundary. The
controller needs no sudo rule and receives no browser, session, or shell
capability through this interface.

Each connection sends one UTF-8 JSON request on stdin and closes its write side
to signal EOF. The helper reads at most 42 MiB, calls the fixed-group profile
operation, and writes one JSON response to stdout. The systemd service stops
connections that do not finish within 40 seconds. It returns a generic JSON
failure on malformed or oversized input; operation failures return their
operation response.

Example client flow:

```python
import json
import socket

request = json.dumps(operation, separators=(",", ":")).encode()
with socket.socket(socket.AF_UNIX) as conn:
    conn.connect("/run/stash/profile.sock")
    conn.sendall(request)
    conn.shutdown(socket.SHUT_WR)
    response = b""
    while chunk := conn.recv(65536):
        response += chunk
result = json.loads(response)
```

Do not put profile paths, manifest names, group names, shell commands, or
privilege options in client requests. The JSON operation contract is defined by
the Stash profile operation; the socket transport does not broaden it.

## Profile restore

Deploy this Stash version before the PinProfit version that restores extra profile files. Restore accepts the complete required profile bundle plus nested files, at most 256 files and 30 MiB total. Each PNG is limited to 8 MiB and other files to 1 MiB. Paths are limited to 1024 UTF-8 bytes, eight components and 255 bytes per component; `.stash*`, browser/session components and temporary suffixes are excluded. Existing publication conflicts are not overwritten. Stash creates a new operation marker; old markers are not restore payload. PinProfit marks an inventory incomplete when files exceed these limits and offers isolated emergency export.

The installed socket, root-owned manifest and privileged helper still require a live smoke test on a prepared host.
