# Security notes

Open items from a high-level review of the code base as used on the cooling
stand. These are notes for follow-up, not a full audit. Each line names an
area that needs further work; none has been addressed in the application
code itself unless stated.

## Local HTTP API

- Authorization on API endpoints needs further work. Authentication is
  optional and off by default, so access control rests on the listen address.
- Request-origin validation for browser-initiated requests needs review.
- The backup and restore endpoints need stricter validation of what they
  accept.
- Temperature sources that refer to files or programs on disk need tighter
  rules on what may be referenced.
- Request body size limits and server timeouts are missing on most routes.
- A small number of routes change state on GET.
- Speed and temperature profile endpoints have no lower bound suited to
  safety-relevant cooling; any caller can lower a fan curve.

## Process privileges and installation

- The stock install gives the service account write access to its own
  program files.
- The stock systemd unit has no sandboxing.
- The stock udev rules grant the service account more input-device access
  than a cooling controller needs.
- The per-user remote installer is not suited to an unattended appliance.

## Supply chain and build

- Dependencies have not been checked against known advisories.
- Container base images and CI actions are pinned by tag, not by digest or
  commit.
- The container image runs as root.

## What this fork does about it

Mitigated at deployment level only, in the stand's install scripts (not in
this repository's application code):

- The API listens on the loopback address only.
- The service runs under a dedicated account with a restrictive systemd
  sandbox; program files are owned by root and the state directory cannot
  execute files.
- The backup and restore endpoints are unavailable under that sandbox.
- The service has no access to input-device creation.

## Not reviewed

- The web UI's JavaScript and templates.
- Device firmware-update paths.
- Drivers other than the Commander DUO beyond a surface read.
