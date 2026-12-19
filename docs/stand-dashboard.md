# Stand dashboard

A fixed 1024 × 600 page for a small mounted display. It shows the stand
temperature (Commander DUO probe), the measured fan speed, the requested PWM
duty and whether automatic cooling is working. It needs no touch, mouse or
keyboard, and it only reads: closing or reloading it cannot affect cooling.

## URL

```
http://127.0.0.1:27003/static/stand/
```

The page is plain HTML, CSS and JavaScript under `static/stand/`. It loads no
fonts, scripts or styles from anywhere else and works offline. It is served
with or without the web UI (`frontend` in `config.json`).

Live data comes from one endpoint, polled every 2 seconds:

```
GET /api/stand/status
```

The service keeps the state and the last ten minutes of probe history (120
buckets of 5 seconds, in memory only), so a page reload shows the same trend.
The current values in each response are read from the driver when the request
arrives; only the history and the 10 s fan stall timer are fed by a
one-second sampler.
After a service restart the history starts empty and the plot says so.

Query parameters:

| Parameter | Effect |
|---|---|
| `?fixture=<name>` | Render a file from `static/stand/fixtures/` instead of live data. The footer shows **SAMPLE DATA**. |
| `?fixture=unreachable` | Render the "Service unreachable" state. |
| `?debug=1` | Show the browser viewport and pixel ratio in the footer, e.g. `1024 × 600 @ 1`. |

## Status document

`data` in the response of `GET /api/stand/status`. Unknown numbers are `null`,
never `0`; ages are milliseconds since the last valid read.

| Field | Meaning |
|---|---|
| `v` | Document version, `1`. |
| `serviceUptimeMs` | Time since the service started. |
| `mode` | `automatic` or `manual`. |
| `faults` | Applicable faults, highest priority first: `controllerOffline`, `starting`, `probeUnavailable`, `fanStalled`, `fanNoSignal`, `dataStale`. |
| `controller` | `present`, `online`, `lastReadAgeMs`. |
| `probe` | `channelId`, `label`, `present`, `valid`, `stale`, `tempC`, `ageMs`, `lastValidTempC`. |
| `fan` | `channelId`, `present`, `valid`, `stale`, `rpm`, `ageMs`. A valid `rpm` of `0` is a real reading. |
| `duty` | `known`, `percent`, `confirmed`, `source` (`curve`, `manual`, `fallback`, `startup`), `ageMs`. |
| `cooling` | `probeFault`, `fallbackActive`, `fallbackDuty`, `sensorChannelId` (the probe channel the fan's curve reads, `null` when it reads none), `profile`. |
| `history` | `stepMs`, `newestAgeMs`, `tempC`: 120 entries, oldest first, `null` where no valid sample exists. |

The fan is the lowest-numbered fan channel of the DUO.

The probe is the control input: in automatic mode, when the fan's temperature
profile reads one of the DUO's probes, `probe` describes that channel
(`cooling.sensorChannelId`), and nothing else. If no probe is fitted there,
`probe.present` is `false` and every probe number is `null`, even when another
probe of the DUO reads fine; the page then shows `—`, the "Probe unavailable"
panel and the channel the curve reads. In manual mode, and when the curve
reads another kind of sensor, there is no sensor channel and `probe` is the
lowest-numbered probe channel. The history belongs to the probe shown and
starts over when that changes. The first figure is titled with the probe's
saved label; a probe that still has the default `Set Label` is shown as
"Stand temperature".

Fault rules:

- `starting`: the service is younger than 15 s and has seen no valid reading.
- `controllerOffline`: no DUO found, or the DUO stopped answering.
- `probeUnavailable`: the cooling loop reports it has no valid probe reading, or
  the probe has never given a reading (this also applies in manual mode, where
  the cooling loop does not run).
- `fanStalled`: a valid 0 RPM while a duty above 0 % is requested, for 10 s.
- `fanNoSignal`: no valid speed reading from the fan port.
- `dataStale`: a fitted signal is older than the driver's 5 s limit and none of
  the above applies.

## States

Highest priority first. A fault replaces the trend with a panel; a warning
keeps the trend. Every state changes text, never colour alone.

| State | Header | Figures | Lower area |
|---|---|---|---|
| Service unreachable | `No data` / `Service unreachable` | all `—` | Panel: the page cannot reach OpenLinkHub; time since last contact. |
| Controller offline | `No control` / `Controller offline` | all `—` | Panel: the DUO is not answering over USB; time since last contact. |
| Starting up | `Starting` / `Looking for DUO` | all `—` | Panel: waiting for the first readings. |
| Probe unavailable | badge `Probe unavailable`, `Fallback` when a fallback duty is active | temperature `—` with the last valid value and its age, or the live value once the probe answers again; fan and PWM live | Panel: fallback duty in use, last valid reading. While the curve's own probe is reading again but the curve has not resumed (15 s of valid readings), the panel says so; a reading from any other probe does not count. |
| Fan not turning | badge `Fan not turning` | fan `0 RPM` with the requested duty | Panel: 0 RPM while a duty is requested. |
| No fan signal | badge `No fan signal` | fan `—`, `no tach reading` | Panel: speed is unknown. |
| Data stale | badge `Data stale` | old values dimmed with `held · N s old`; `—` after 60 s | Trend with a gap at the right, no latest dot. |
| Manual | `Manual` | PWM marked `manual` | Trend. |
| Normal | `Auto` / `DUO connected` | live | Trend. |

Other markers: `not confirmed by DUO` under the PWM figure when the hub did
not acknowledge the last duty write; `stopped by curve` under a valid 0 RPM at
0 % duty.

Freshness on the page:

- "Service unreachable" after three failed requests in a row or 6 s without a
  good response. Each request is aborted after 1.5 s. A non-200 answer counts
  as a failure, including 401 when authentication is enabled.
- A value older than 10 s is dimmed; older than 60 s it is replaced by `—`.
- A one-second ticker keeps ages moving even if a request hangs.

## Fixtures and screenshots

`static/stand/fixtures/*.json` are complete API response bodies, one per
state: `normal`, `manual`, `probe-unavailable`, `probe-recovering`, `probe-missing`,
`probe-unfitted` (curve bound to an empty probe port while another probe reads),
`controller-offline`, `stale`, `fan-stalled`, `fan-no-signal`, `starting`,
`restart-gap`, `max-width`.
`go test ./src/standview/` decodes each of them into the status type with
unknown fields disallowed, so fixtures and API cannot drift apart.

To look at a state without the service or the hardware:

```bash
python3 -m http.server 8765 --bind 127.0.0.1 --directory static/stand
# then open http://127.0.0.1:8765/?fixture=probe-unavailable
```

To capture and check every state at 1024 × 600 with headless Firefox:

```bash
tools/stand/shoot.sh "$HOME/olh-stand-shots"
```

The script serves `static/stand` on `127.0.0.1:8765`, takes one screenshot per
fixture plus `unreachable`, stops its server and runs `tools/stand/check.py`
(needs Pillow). The check fails when an image is not exactly 1024 × 600, when
it contains a `#ff00ff` pixel, or when the pixel at (5, 5) is not the page
background. In fixture mode the page paints a magenta bar across the top when
any text does not fit its box, which is what the second check looks for.

Firefox installed as a snap cannot see `/tmp` or hidden directories: the output
directory and the profile (`STAND_FF_PROFILE`, default
`$HOME/olh-stand-ff-profile`) must be visible paths under `$HOME`. The script
uses its own profile and `--no-remote`, so it does not disturb a Firefox that
is already open.

## Kiosk requirements

- Open the page from the service itself, at the URL above. The API sends no
  CORS headers, so a copy opened from `file://` or another port shows
  "Service unreachable".
- Keep authentication off and the listener on `127.0.0.1`. With authentication
  on, the API answers 401 and the page shows "Service unreachable".
- Start the browser only after the service answers:
  wait for HTTP 200 from `http://127.0.0.1:27003/static/stand/` first. A
  browser that starts earlier shows its own error page and does not recover.
- Fullscreen, landscape, 100 % zoom, 1024 × 600 CSS pixels. Check on the panel
  with `?debug=1`: the footer must read `1024 × 600 @ 1`.
- The Ubuntu Sans or Ubuntu font must be installed; the page ships no fonts.
- Restart the kiosk browser after upgrading OpenLinkHub, so that it does not
  keep cached copies of the page files.
- Cooling runs in the service. Closing the browser, losing the display or
  reloading the page leaves it running.
