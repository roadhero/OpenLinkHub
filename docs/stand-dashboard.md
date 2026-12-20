# Stand dashboard

A page for a small mounted display, 1024 pixels wide and 600 to 768 high. It
shows the stand
temperature (Commander DUO probe), the measured fan speed, the requested PWM
duty and whether automatic cooling is working. A smaller band along the bottom
shows the Raspberry Pi's own CPU temperature, fan speed and fan PWM. The
stand figures are titled with the probe's label, "MacBook fan speed" and
"PWM request"; every Pi label carries the word "Pi". It needs no touch, mouse or
keyboard, and it only reads: closing or reloading it cannot affect cooling.

## Size

The page is laid out for 1024 × 600 and fills any viewport height from 600 to
768 at that width (1024 × 768 is the other common mode of such panels). Nothing
is scaled and nothing scrolls:

- The header, the three stand figures and the footer keep their sizes. The
  Raspberry Pi band and the footer stay at the bottom.
- The Raspberry Pi band loosens up in step with the extra height, taking 36
  of the 168 pixels at 768: 9 more under its rule, 6 more between labels and
  figures, 12 more above the footer, labels from 18 to 20 pixels, figures
  from 40 to 46 with their units from 20 to 23, the title from 20 to 22. Its
  status line keeps its size.
- The rest (132 pixels at 768) goes to the lower stand area. The trend plot
  grows from 100 to up to 232 pixels, so a degree takes more pixels, and its
  gridlines are chosen for the height: 2.5° apart with a label on every
  second one at 600, 1° apart with a label every 2° at 768 (for a 10° range).
- A fault panel, and the full-panel states (service unreachable, starting,
  controller offline), keep their text size; the text moves down by half of
  what the area gains and so stays in the middle of it.

Below 600 the page is the 600 layout, cut off at the bottom. Above 768 it is
the 768 layout with empty background below. The positions given in this
document are those at 600.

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

A status request never waits long for the driver. Reading it takes the device
registry's lock, which a device action from the web UI holds for as long as
that action lasts. If the read has not returned within 100 ms, the response
is built from the sampler's last reading instead, with ages that keep
growing: a busy service shows values getting old and then stale, not
"Service unreachable". Only one such read is ever in flight, however many
requests arrive. The stall timer does not advance during that time.

Both samplers (the stand's and the Raspberry Pi's) start with the service and
run whether or not a DUO is connected or the page is open. That is a choice
of this fork: the page is meant to be on a display all the time.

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
| `faults` | Applicable faults, highest priority first: `starting`, `controllerOffline`, `probeUnavailable`, `fanStalled`, `fanNoSignal`, `dataStale`. `starting` and `controllerOffline` are always reported alone. |
| `controller` | `present`, `online`, `lastReadAgeMs`. |
| `probe` | `channelId`, `label`, `present`, `valid`, `stale`, `tempC`, `ageMs`, `lastValidTempC`. |
| `fan` | `channelId`, `present`, `valid`, `stale`, `rpm`, `ageMs`. A valid `rpm` of `0` is a real reading. |
| `duty` | `known`, `percent`, `confirmed`, `source` (`curve`, `manual`, `fallback`, `startup`), `ageMs`. |
| `cooling` | `probeFault`, `fallbackActive`, `fallbackDuty`, `sensorChannelId` (the probe channel the fan's curve reads, `null` when it reads none), `profile`. |
| `history` | `stepMs`, `newestAgeMs`, `tempC`: 120 entries, oldest first, `null` where no valid sample exists. |
| `pi` | The Raspberry Pi's own readings, see [Raspberry Pi band](#raspberry-pi-band). Absent on a host without the Pi's sensors. |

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
"Stand temperature". The trend carries the same saved label as its title, or
"Stand probe" when there is none; it never names a port number.

When the curve reads another kind of sensor (`mode` is `automatic`,
`duty.source` is `curve` and `cooling.sensorChannelId` is `null`), the
temperature on the page is not what moves the fan. The mode then reads
`Auto · not on stand probe` in amber, shortened to an amber `Auto` next to a
fault badge, and the PWM figure is marked `following another sensor`. A
service that does not report `cooling.sensorChannelId` at all never shows
this.

Fault rules:

- `starting`: the service is younger than 15 s and has seen no valid reading.
  It is checked first, so a DUO that is missing at start is reported as
  `starting` for those 15 s and as `controllerOffline` after them.
- `controllerOffline`: no DUO found, or the DUO stopped answering.
- `probeUnavailable`: the cooling loop reports it has no valid probe reading, or
  the probe shown has never given a reading or is not fitted at all (this
  also applies in manual mode, where the cooling loop does not run).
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
| Waiting for the service | `Starting` / `Connecting` | all `—` | Panel "Starting up": the page has not had its first response yet. |
| Starting up | `Starting` / `Looking for DUO` | all `—` | Panel: waiting for the first readings from the DUO. |
| Controller offline | `No control` / `Controller offline` | all `—` | Panel: the DUO is not answering over USB; time since last contact. |
| Probe unavailable | badge `Probe unavailable`, `Fallback` when a fallback duty is active | temperature `—` with the last valid value and its age, or the live value once the probe answers again; fan and PWM live | Panel: fallback duty in use, last valid reading. While the curve's own probe is reading again but the curve has not resumed (15 s of valid readings), the panel says so; a reading from any other probe does not count. |
| Fan not turning | badge `Fan not turning` | fan `0 RPM` with the requested duty | Panel: 0 RPM while a duty is requested. |
| No fan signal | badge `No fan signal` | fan `—`, `no tach reading` | Panel: speed is unknown. |
| Data stale | badge `Data stale` | old values dimmed with `held · N s old`; `—` after 60 s | Trend with a gap at the right, no latest dot. |
| Manual | `Manual` | PWM marked `manual` | Trend. |
| Curve on another sensor | `Auto · not on stand probe` (amber) | PWM marked `following another sensor` | Trend. |
| Normal | `Auto` / `DUO connected` | live | Trend. |

Other markers under the PWM figure, first match only: `not confirmed by DUO`
when the hub did not acknowledge the last duty write, `fallback duty` while
the fallback sets the duty, `manual`, `following another sensor`. Under the
fan figure: `stopped by curve` for a valid 0 RPM at 0 % duty (`stopped` in
manual mode).

Freshness on the page:

- "Service unreachable" after three failed requests in a row or 6 s without a
  good response. Each request is aborted after 1.5 s. A non-200 answer counts
  as a failure, including 401 when authentication is enabled.
- A value older than 10 s is dimmed; older than 60 s it is replaced by `—`.
- A one-second ticker keeps ages moving even if a request hangs.
- A response the page cannot draw is dropped and shown as "Service
  unreachable"; polling goes on.

## Raspberry Pi band

The band at the bottom (y 476–560) shows the computer the service runs on:
**Pi CPU** (°C), **Pi fan** (RPM) and **Pi fan PWM** (%), with one status line
under the title "Raspberry Pi". It is display only. The Pi's firmware controls
that fan; the service only reads.

The band and the stand are independent. A Pi fault appears only in the band,
never in the header badge, the mode, the fault panel or the footer, and no
stand or DUO state changes the band: with the controller offline the Pi
figures stay live. The trend above it is the stand probe's, never the Pi's.

### Source

Read-only sysfs under `/sys/class/hwmon`, once per second on its own ticker.
Devices are found by the content of their `name` file, never by their
`hwmonN` number, which changes across boots and driver reloads; the name is
checked again on every pass.

| Value | Device (`name`) | File | Unit |
|---|---|---|---|
| CPU temperature | `cpu_thermal` | `temp1_input` | millidegrees Celsius, shown with one decimal |
| Fan speed | `pwmfan` | `fan1_input` | RPM |
| Fan PWM | `pwmfan` | `pwm1` | 0–255, shown as a rounded percentage (75 is 29 %) |

A value no Pi can produce counts as unreadable: a temperature outside
−40…150 °C, a fan speed above 30000 RPM, a PWM outside 0–255.

A slow or failing read cannot delay the stand part of the status: the reader
runs in its own goroutine, takes no driver lock, and a status request only
copies the last reading.

### Fields

`data.pi` in the response of `GET /api/stand/status` (the document version
stays 1):

```json
"pi": {
  "ageMs": 600,
  "faults": [],
  "cpu": { "tempC": 57.9 },
  "fan": { "rpm": 841 },
  "pwm": { "raw": 75, "percent": 29 }
}
```

| Field | Meaning |
|---|---|
| `pi` | Absent on a machine that has neither hwmon device: the page shows no band at all. A machine where `cpu_thermal` or `pwmfan` exists is a Pi from then on, even if nothing can be read: `pi` appears with the first value, or after 15 s without one as `piUnavailable`. |
| `pi.ageMs` | Age of the last pass that read at least one value; `null` when there has never been one. |
| `pi.faults` | Applicable Pi faults, highest priority first; `[]` when healthy. |
| `pi.cpu.tempC` | `null` when not readable in the last pass. |
| `pi.fan.rpm` | `null` when there is no tach reading. `0` is a real reading. |
| `pi.pwm.raw`, `pi.pwm.percent` | `null` together when not readable. |

### Faults and thresholds

The temperature thresholds follow this Pi's own thermal table: trip points at
50, 60, 67.5 and 75 °C with 5 °C hysteresis, the fan at full from 75 °C, and
CPU throttling from 80 °C. There is no throttled flag: reading it needs
`/dev/vcio`, which the service does not open.

| Fault | Rule | Status line | Colour |
|---|---|---|---|
| `piUnavailable` | No Pi value could be read for 60 s, or for 15 s on a Pi whose sensors have never answered. Values are `null`. | `Pi data unavailable` | amber |
| `piCpuHot` | CPU at 80.0 °C or above; clears below 78.0 °C. | `Pi CPU hot` | red |
| `piCpuNoReading` | The CPU temperature is unreadable while another Pi value reads. | `No Pi CPU reading` | red |
| `piFanStalled` | 0 RPM while PWM is above 0, across 10 s of readings. | `Pi fan not turning` | red |
| `piFanNoSignal` | No fan speed reading. | `No Pi fan signal` | red |
| `piCpuWarm` | CPU at 75.0 °C or above; clears below 70.0 °C. Not listed while `piCpuHot` is. | `Pi CPU warm` | amber |

Only a temperature reading clears `piCpuHot` and `piCpuWarm`. While the
temperature is unreadable they stay as they were, next to `piCpuNoReading`: a
CPU last seen hot is not cooler for being unreadable. The stall time counts
only up to the last reading; passes that read nothing do not add to it.

Without a fault the status line reads `Fan set by Pi firmware`, or
`Pi fan idle` for 0 RPM at 0 % PWM, which is healthy. The page adds two states
of its own: `Pi data stale` (amber, figures dimmed) when the Pi reading is
older than 10 s, and `No data` with dashes while the service is unreachable.
A reading 60 s old is shown as unavailable.

The status line shows the first fault; each figure still reflects its own
signal, so a hot CPU with a stopped fan shows `Pi CPU hot`, a red temperature
and a red `0 RPM`.

## Fixtures and screenshots

`static/stand/fixtures/*.json` are complete API response bodies, one per
state: `normal`, `manual`, `probe-unavailable`, `probe-recovering`, `probe-missing`,
`probe-unfitted` (curve bound to an empty probe port while another probe reads),
`curve-on-cpu` and `curve-on-cpu-fault` (the curve reads a sensor that is not
a hub probe, without and with a fault badge),
`pi-cpu-no-reading`, `pi-fan-idle`, `pi-fan-stalled`, `pi-hot`, `pi-warm`,
`pi-no-fan-signal`, `pi-stale`, `pi-unavailable`, `both-faults` (a stand fault and a Pi fault),
`no-pi` (a host without the Pi's sensors: no band),
`controller-offline`, `stale`, `fan-stalled`, `fan-no-signal`, `starting`,
`restart-gap`, `max-width`.
`go test ./src/standview/` decodes each of them into the status type with
unknown fields disallowed, so fixtures and API cannot drift apart.

To look at a state without the service or the hardware:

```bash
python3 -m http.server 8765 --bind 127.0.0.1 --directory static/stand
# then open http://127.0.0.1:8765/?fixture=probe-unavailable
```

To capture and check every state with headless Firefox, at 1024 × 600 and at
1024 × 768 (the optional second argument is the viewport height, 600 to 768;
use one directory per height):

```bash
tools/stand/shoot.sh "$HOME/olh-stand-shots"
tools/stand/shoot.sh "$HOME/olh-stand-shots-768" 768
```

The script serves `static/stand` on `127.0.0.1:8765`, takes one screenshot per
fixture plus `unreachable`, stops its server and runs `tools/stand/check.py`
(needs Pillow). The check fails when an image is not exactly 1024 pixels by
the height asked for, when it contains a `#ff00ff` pixel, when the pixel at
(5, 5) is not the page background, or when the rule that opens the Raspberry
Pi band is missing (for `no-pi`: when it is there). It also checks that the
two upper rules are where they are at any height, that the Pi band's rule
(132 pixels lower at 768) and the footer text (168 lower) are where the
height puts them, and that nothing but background lies under the footer. In fixture mode the page paints a magenta bar across the top when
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
- Fullscreen, landscape, 100 % zoom, 1024 CSS pixels wide and 600 to 768 high.
  Check on the panel with `?debug=1`: the footer must read `1024 × 600 @ 1`
  or `1024 × 768 @ 1`, matching the display mode.
- The Ubuntu Sans or Ubuntu font must be installed; the page ships no fonts.
- Restart the kiosk browser after upgrading OpenLinkHub, so that it does not
  keep cached copies of the page files.
- `index.html` refers to `stand.css?v=N` and `stand.js?v=N`. Raise `N` on both
  whenever either file changes, so a browser that kept the old ones fetches
  the new pair together.
- Cooling runs in the service. Closing the browser, losing the display or
  reloading the page leaves it running.
