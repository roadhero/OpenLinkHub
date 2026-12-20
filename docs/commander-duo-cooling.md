# Commander DUO cooling

What this fork changes in the Commander DUO driver (`src/devices/cduo`) and
in temperature profiles, and why. The aim is a fan that is driven from one of
the hub's own temperature probes and keeps cooling, visibly, when a reading,
a write or the probe itself fails.

The mounted display that shows the result is described in
[stand-dashboard.md](stand-dashboard.md).

## Example

A profile that follows the hub's first probe (channel 2), ignores falls of
less than 2 °C and runs the fan at 100 % when the probe gives no reading:

```bash
$ curl -X POST http://127.0.0.1:27003/api/temperatures/new -d '{"profile":"StandProbe", "sensor":4, "deviceId":"<hub serial>", "channelId":2, "hysteresis":2, "fallbackFans":100}' --silent | jq
$ curl -X POST http://127.0.0.1:27003/api/speed -d '{"deviceId":"<hub serial>", "channelId":0, "profile":"StandProbe"}' --silent | jq
```

The fan channel then reports what the speed loop is doing:

```bash
$ curl -X GET http://127.0.0.1:27003/api/devices/<hub serial> --silent | jq '.device.devices."0" | {rpm, updatedAt, duty, dutyConfirmed, coolingState, coolingTemp}'
```

## Timing

| What | Value |
|---|---|
| Poll of fan speeds and probe temperatures | every 1 s |
| Speed loop (one pass over every fan channel) | every 3 s |
| A reading is stale | more than 5 s after the last valid one |
| An unchanged speed is sent again | 30 s after the last confirmed write |
| Probe fault is held after the probe returns | 15 s of valid readings, only with a fallback speed configured |
| Speed sent to a fan at start, and to a fan found later | 50 % |

## Reading freshness

Every fan and probe channel records when it was last read validly.

- A fan reading is valid when the hub reports the port connected (status
  `0x03`). A connected fan reporting 0 RPM is a valid reading of a stopped fan.
- A probe reading is valid when the hub reports the probe present (status
  `0x00`) and the temperature is above 0.
- A reading older than 5 s is cleared: `rpm` and `temperature` go to 0 and the
  temperature string to empty. `updatedAt` is kept, so the age of the last
  valid reading stays visible.
- The device as a whole records the last poll in which all three reads
  (channel status, speeds, temperatures) succeeded.

Why: upstream keeps the last value indefinitely, so a stalled fan, a pulled
probe and a silent hub all look like a steady reading.

## Late discovery

A fan or probe that is not present at start is registered when two complete
polls in a row report it connected. A failed poll starts the count over, so
one bad frame cannot add a channel. A fan found this way is sent 50 % before
it is registered; from then on the speed loop drives it.

Why: upstream looks for channels once, at start. A fan whose tach signal comes
up late, or a probe plugged in afterwards, never appears until a restart.

A channel is not removed when it disappears. It stays registered and its
reading goes stale.

## Kept settings for undetected channels

When the device profile is saved, the speed profile and label of a channel
that is not detected at that moment are carried over from the saved file.

Why: without this, saving anything while the probe or fan is unplugged drops
that channel's label and profile assignment, and they are gone when it comes
back.

## Confirmed writes

A speed write is confirmed only when the hub acknowledges it. A write is not
confirmed when the device is stopped, the answer is too short, or the hub
keeps refusing after 20 retries. Each fan channel records the last requested
speed, whether it was confirmed, and when.

- The speed loop marks a speed as written only when it was confirmed. After
  an unconfirmed write the speed is sent again on the next pass, whatever it
  is by then.
- A manual speed request (`POST /api/speed/manual`) reports failure when the
  write was not confirmed.

Why: upstream reports success for a write the hub never took.

## When a speed is written

The loop compares the speed it computed with the last confirmed one. It
writes when the speed changed, when nothing has been confirmed yet, or when
the last confirmed write is 30 s old. All speeds due in one pass go out in a
single write.

Why: upstream decides on the measured temperature, not on the computed
speed. An edited curve is therefore not applied until the temperature next
moves, and every 0.1 °C of jitter causes a write of the same speed. The 30 s
re-send brings a hub that lost its state (a power cycle, say) back in line
without a restart.

A newly assigned profile starts over: no hysteresis or probe fault is carried
from the old one and its speed is written on the next pass.

A step profile (`graphProfiles` off) none of whose steps has matched since
the channel started writes nothing; the hub keeps the speed it has.

## Hysteresis

`hysteresis` on a temperature profile, in °C. The curve is evaluated at an
effective temperature that follows a rise at once and a fall only from
`hysteresis` degrees behind. With 2 °C, a reading that goes 40.0 → 41.0 →
39.5 → 38.9 gives 40.0, 41.0, 41.0, 40.9.

`0` (the default) turns it off. It applies to every sensor type the DUO speed
loop reads, not only probes. It starts over from the first valid reading
after an invalid one and when another profile is assigned.

Why: a probe that hovers around a curve point otherwise changes the fan speed
on every pass.

## Probe fault and fallback

This applies to a fan whose profile reads one of the hub's own probes
(`sensor` 4 with the hub's serial as device). Other sensor types cannot be
told apart from a missing reading and behave as upstream: a reading of 0 is
taken as 50 °C.

The probe reading cannot drive the curve when:

- the probe channel does not exist (never detected), or
- its last valid reading is older than 5 s, or
- the temperature is 0 or below, or
- the temperature is 100 °C or above and the profile has a fallback speed.
  Without a fallback speed such a reading is used as it is, because the
  alternative would cool less.

The channel then enters the probe fault on that pass: `coolingState` becomes
`probe_unavailable` and the fan is set to the fallback speed.

| `fallbackFans` | Fallback speed | Leaving the fault |
|---|---|---|
| `0` (default) | The speed the curve gives at an assumed 50 °C, as upstream assumes. | On the first valid reading. |
| `20`–`100` | That percentage, but never less than the speed at an assumed 50 °C. | After 15 s of continuously valid readings. |

The floor means that configuring a fallback can never cool less than leaving
it out. During the 15 s hold a valid reading can raise the speed above the
fallback when the curve asks for more; it never lowers it. Any invalid
reading during the hold starts the 15 s again.

Entering and leaving the fault is logged once each:

```
Temperature probe unavailable. Fan is set to the fallback speed
Temperature probe is available again. Fan follows its profile
```

Why: upstream indexes the probe without checking it exists, and the service
exits about 3 s after every start when the profile's probe is missing. A
probe that fails while running keeps its last value forever.

## Profile fields and validation

Two optional fields on a temperature profile, accepted by
`POST /api/temperatures/new` and returned by `GET /api/temperatures/<name>`:

| Field | Type | Range | Default |
|---|---|---|---|
| `hysteresis` | number, °C | 0–10 | 0 |
| `fallbackFans` | integer, % | 0, or 20–100. Anything but 0 only with `sensor` 4 (temperature probe). | 0 |

A request outside these ranges is refused with `"status": 0` and creates
nothing. Both fields are set when the profile is created and there is no
request that changes them afterwards: to change one, delete the profile,
create it again and assign it to the fan again. Deleting it puts the fan on
`Normal` in between. The web UI has no input for either field.

A saved profile without the fields reads as 0 for both, which is the
upstream behaviour.

## API fields

Added to each channel under `devices` in `GET /api/devices/` and
`GET /api/devices/<serial>`. They are always present; none is `null`.

| Field | Type | Meaning | When unknown |
|---|---|---|---|
| `updatedAt` | integer, Unix ms | Time of the last valid reading of this channel. | `0`: never read. |
| `duty` | integer, % | Last speed requested for this fan. | `-1`: none requested yet, and always on a probe. |
| `dutyConfirmed` | boolean | The hub acknowledged that request. | `false`. |
| `coolingState` | string | `ok`, `probe_unavailable` or `manual`. | `""` on a probe and before the first pass of the speed loop. |
| `coolingTemp` | number, °C | Effective temperature (after hysteresis) the speed was derived from. | `0` without a valid reading. |

Changed meaning of existing fields: `rpm` and `temperature` are `0` when the
reading is stale. Use `updatedAt` to tell a stopped fan (`rpm` 0, recent
`updatedAt`) from a missing reading.

Added to the device itself:

| Field | Type | Meaning | When unknown |
|---|---|---|---|
| `updatedAt` | integer, Unix ms | Time of the last poll in which every read succeeded. | `0`: never. |

`GET /api/stand/status` gives the same state for one fan and one probe with
ages and proper `null`s; see [stand-dashboard.md](stand-dashboard.md).

## Snapshot accessor

`(*cduo.Device).Snapshot()` returns a copy of the device state taken under
the driver's lock, for code inside the service that must not hold that lock
or read the live maps. The stand status is built from it.

| Field | Meaning |
|---|---|
| `Serial` | Hub serial. |
| `Online` | Not stopped, and a complete poll within the last 5 s. |
| `LastReadAt` | Time of that poll; zero when there has been none. |
| `Now` | The driver's clock at snapshot time, for computing ages. |
| `Channels` | One entry per registered channel, sorted by channel id. |

Per channel:

| Field | Meaning |
|---|---|
| `ChannelId`, `IsFan`, `IsProbe`, `Label`, `Profile` | Identity. |
| `Valid` | A valid reading within the last 5 s. Computed from the reading's age, so it is right even when polling has stopped. |
| `LastValidAt` | Zero when never read. |
| `Rpm`, `TempC` | `0` unless `Valid`. `Valid` with `Rpm` 0 is a stopped fan. |
| `Duty`, `DutyConfirmed`, `DutyAt` | Last requested speed (`-1` unknown), whether the hub acknowledged it, and when (zero: never). |
| `CoolingState` | As `coolingState` above. |
| `FallbackDuty` | The speed requested while the probe is unavailable, `0` otherwise. |
| `SensorChannelId` | The probe channel of this hub that the fan's curve reads. `-1` when the curve reads any other sensor, in manual mode, on a probe, and before the first pass of the speed loop. |

`SensorChannelId` is what lets the dashboard show the probe that actually
controls the fan, and say so when the curve follows something else.

## Differences from upstream behaviour

- The service no longer exits at start when a fan's profile points at a probe
  that is not connected; the fan runs at the fallback speed and the state is
  reported.
- A curve edit is applied on the next pass of the speed loop (within 3 s),
  whether or not the temperature changed.
- Temperature jitter that does not change the computed speed causes no write.
- An unchanged speed is written again every 30 s.
- `rpm` and `temperature` drop to 0 five seconds after the last valid
  reading instead of holding the last value.
- A fan or probe connected after start appears without a restart.
- A write the hub did not acknowledge is reported as not confirmed and is
  repeated; a manual speed request then reports failure.
- Label and profile of a channel that is unplugged at the time of a save are
  kept.
- A step profile whose steps have never matched leaves the hub's speed alone.
- Profiles accept `hysteresis` and `fallbackFans`.

Not changed: a manual speed request without `value` is still taken as 0 and
raised to 20 %.
