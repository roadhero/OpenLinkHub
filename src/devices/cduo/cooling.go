package cduo

import (
	"OpenLinkHub/src/common"
	"OpenLinkHub/src/temperatures"
	"math"
	"time"
)

const (
	// coolingResendInterval is how long an unchanged duty is left alone before
	// it is sent again, so a hub that lost its state is brought back in line.
	coolingResendInterval = 30 * time.Second

	// coolingRecoverAfter is how long probe samples must stay valid before a
	// channel leaves the probe fault.
	coolingRecoverAfter = 15 * time.Second

	// coolingLegacyFallbackTemp is the temperature the speed loop has always
	// assumed when no reading is available.
	coolingLegacyFallbackTemp = 50

	coolingStateOk               = "ok"
	coolingStateProbeUnavailable = "probe_unavailable"
	coolingStateManual           = "manual"
)

// coolingChannel is the in-memory cooling state of one fan channel. The zero
// value is a channel that has not seen a sample or a write yet.
type coolingChannel struct {
	eff        float32
	seeded     bool
	fault      bool
	validSince time.Time
	lastWrite  time.Time
	lastDuty   byte
	written    bool
	attempted  bool // a write was asked for since the channel started
}

// coolingDecision is the outcome of one speed loop tick for one fan channel.
type coolingDecision struct {
	duty     byte    // duty to request, in percent
	state    string  // coolingStateOk or coolingStateProbeUnavailable
	temp     float32 // effective temperature of the sample, 0 without a valid one
	fallback bool    // probe fault: duty is at least the fallback duty
	write    bool    // duty has to be sent to the device on this tick
}

// applyHysteresis will return the effective temperature for a new sample. A
// rise is followed at once, a fall is followed h degrees behind. A value that
// is not a number on either side is not held: the new sample is returned.
func applyHysteresis(eff, temp, h float32) float32 {
	if h <= 0 || !(temp < eff) {
		return temp
	}
	if temp+h < eff {
		return temp + h
	}
	return eff
}

// coolingSampleValid will report whether a probe reading can drive a curve:
// read no longer than maxAge ago and above zero. A reading of 100 degrees or
// more is rejected only when the profile has a fallback speed to go to.
// Without one it is used as it is, since the alternative is the speed for an
// assumed temperature, which cools less.
func coolingSampleValid(now, lastValid time.Time, temp float32, maxAge time.Duration, hasFallback bool) bool {
	if lastValid.IsZero() || now.Sub(lastValid) > maxAge {
		return false
	}
	if temp <= 0 {
		return false
	}
	return !hasFallback || temp < 100
}

// resolve will take one temperature sample and return the effective
// temperature and whether the channel is in probe fault. An invalid sample
// enters the fault at once, the fault is left only after coolingRecoverAfter
// of continuously valid samples. Hysteresis starts over from the first valid
// sample after an invalid one, so the effective temperature is live again
// while the fault is still held.
func (c *coolingChannel) resolve(now time.Time, temp float32, valid bool, h float32) (float32, bool) {
	if !valid {
		c.fault = true
		c.seeded = false
		c.validSince = time.Time{}
		return 0, true
	}

	if c.seeded {
		c.eff = applyHysteresis(c.eff, temp, h)
	} else {
		c.eff = temp
		c.seeded = true
	}

	if c.fault {
		if c.validSince.IsZero() {
			c.validSince = now
		}
		if now.Sub(c.validSince) < coolingRecoverAfter {
			return c.eff, true
		}
		c.fault = false
		c.validSince = time.Time{}
	}
	return c.eff, false
}

// curveDuty will return the duty for given temperature from a graph or step
// profile. When no step matches the temperature, prev is returned and matched
// is false. A graph always matches.
func curveDuty(p *temperatures.TemperatureProfileData, graph, pump bool, temp float32, prev byte) (duty byte, matched bool) {
	if graph {
		if pump {
			value := int(math.Round(float64(temperatures.Interpolate(p.Points[0], temp))))
			if value < 50 {
				value = 70
			}
			if value > 100 {
				value = 100
			}
			return byte(value), true
		}

		value := int(math.Round(float64(temperatures.Interpolate(p.Points[1], temp))))
		// Failsafe
		if value < 20 && !p.ZeroRpm {
			value = 20
		}
		if value > 100 {
			value = 100
		}
		return byte(value), true
	}

	duty = prev
	for i := 0; i < len(p.Profiles); i++ {
		profile := p.Profiles[i]
		minimum := profile.Min + 0.1
		if common.InBetween(temp, minimum, profile.Max) {
			matched = true
			if pump {
				if profile.Pump < 50 {
					profile.Pump = 50
				}
				if profile.Pump > 100 {
					profile.Pump = 100
				}
				duty = byte(profile.Pump)
			} else {
				if profile.Fans < 20 && !p.ZeroRpm {
					profile.Fans = 20
				}
				duty = byte(profile.Fans)
			}
		}
	}
	return duty, matched
}

// coolingFallbackDuty will return the duty for a channel whose probe is
// unavailable. Without a configured fallback the profile is evaluated at the
// assumed temperature, as it always was; matched is false when that
// temperature is outside every step. A configured fallback is never lower
// than that duty, so configuring one cannot cool less than leaving it out.
func coolingFallbackDuty(p *temperatures.TemperatureProfileData, graph, pump bool, prev byte) (duty byte, matched bool) {
	assumed, assumedMatched := curveDuty(p, graph, pump, coolingLegacyFallbackTemp, prev)
	if p.FallbackFans == 0 {
		return assumed, assumedMatched
	}

	value := p.FallbackFans
	if value < 20 {
		value = 20
	}
	if pump && value < 50 {
		value = 50
	}
	if value > 100 {
		value = 100
	}
	if assumedMatched && uint16(assumed) > value {
		return assumed, true
	}
	return byte(value), true
}

// shouldWrite will report whether duty has to be sent: it was never confirmed,
// it changed, or the last confirmed write is coolingResendInterval old.
func (c *coolingChannel) shouldWrite(duty byte, now time.Time) bool {
	if !c.written || duty != c.lastDuty {
		return true
	}
	return now.Sub(c.lastWrite) >= coolingResendInterval
}

// wrote will record a write the device confirmed.
func (c *coolingChannel) wrote(duty byte, now time.Time) {
	c.lastDuty = duty
	c.lastWrite = now
	c.written = true
}

// failed will record a write the device did not confirm. What the device is
// set to is unknown from here on, so the next duty is sent even when it
// equals the last confirmed one.
func (c *coolingChannel) failed() {
	c.written = false
}

// decide will run one tick for a channel. prev is the duty requested on the
// previous tick. The caller sends the duty when write is set, then calls
// wrote when the device confirmed it and failed when it did not.
//
// A step profile whose steps have not matched since the channel started asks
// for no write: prev is reported and the device is left as it is.
//
// A profile with a fallback speed holds the probe fault for
// coolingRecoverAfter after the probe returns. During that hold a valid
// sample can only raise the duty above the fallback, never lower it. A
// profile without a fallback speed does not hold: it follows the curve again
// on the first valid sample, as the speed loop always did.
func (c *coolingChannel) decide(now time.Time, p *temperatures.TemperatureProfileData, graph, pump bool, temp float32, valid bool, prev byte) coolingDecision {
	if p.FallbackFans == 0 {
		c.fault = false
	}
	eff, fault := c.resolve(now, temp, valid, p.Hysteresis)

	decision := coolingDecision{state: coolingStateOk, temp: eff}
	matched := true
	if fault {
		decision.state = coolingStateProbeUnavailable
		decision.fallback = true
		decision.duty, matched = coolingFallbackDuty(p, graph, pump, prev)
		if valid {
			if live, ok := curveDuty(p, graph, pump, eff, decision.duty); ok && live > decision.duty {
				decision.duty = live
				matched = true
			}
		}
	} else {
		decision.duty, matched = curveDuty(p, graph, pump, eff, prev)
	}

	decision.write = c.shouldWrite(decision.duty, now)
	if !matched && !c.attempted {
		// No step has matched since the channel started: there is no duty to
		// ask for yet, so the device keeps what it is set to
		decision.write = false
	}
	if decision.write {
		c.attempted = true
	}
	return decision
}

// coolingProbeSample will return the temperature of a probe channel of this
// hub and whether it can drive a curve. A channel that does not exist or is
// not a probe is not valid. hasFallback tells whether the profile reading the
// probe has a fallback speed configured.
func (d *Device) coolingProbeSample(channelId int, now time.Time, hasFallback bool) (float32, bool) {
	d.stateMu.RLock()
	defer d.stateMu.RUnlock()

	probe, ok := d.Devices[channelId]
	if !ok || !probe.IsTemperatureProbe {
		return 0, false
	}
	maxAge := time.Duration(deviceStaleInterval) * time.Millisecond
	return probe.Temperature, coolingSampleValid(now, probe.lastValid, probe.Temperature, maxAge, hasFallback)
}

// setCoolingManual will mark every fan channel, and any fan found later, as
// not driven by the speed loop
func (d *Device) setCoolingManual() {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()

	d.coolingManual = true
	for _, device := range d.Devices {
		if device.HasSpeed {
			device.CoolingState = coolingStateManual
		}
	}
}
