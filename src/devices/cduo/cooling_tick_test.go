package cduo

import (
	"OpenLinkHub/src/temperatures"
	"testing"
	"time"
)

const (
	coolingTestProbeChannel  = 2 // first probe, after the two fan ports
	coolingTestMemoryChannel = 7 // memory sensor slot used as a settable non-probe source
)

// coolingUseProfile stores a temperature profile under name for one test
func coolingUseProfile(t *testing.T, name string, profile temperatures.TemperatureProfileData) {
	t.Helper()
	if temperatures.UpdateTemperatureProfileGraph(name, profile) != 1 {
		t.Fatalf("unable to store temperature profile %s", name)
	}
	t.Cleanup(func() { temperatures.DeleteTemperatureProfile(name) })
}

// coolingProbeProfile is the graph and step test curve bound to the first probe
func coolingProbeProfile() temperatures.TemperatureProfileData {
	profile := *coolingGraphProfile()
	profile.Profiles = coolingStepProfile().Profiles
	profile.Device = testSerial
	profile.ChannelId = coolingTestProbeChannel
	return profile
}

// coolingMemoryProfile is the same curve bound to a memory sensor, which the
// speed loop reads without any validity information
func coolingMemoryProfile(t *testing.T) temperatures.TemperatureProfileData {
	t.Helper()
	t.Cleanup(func() { temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 0) })

	profile := coolingProbeProfile()
	profile.Device = i2cPrefix + "-1"
	profile.ChannelId = coolingTestMemoryChannel
	return profile
}

// newCoolingTickDevice builds a device with the given number of fans and one
// probe reading 34.0 degrees, all freshly polled
func newCoolingTickDevice(fans int) (*Device, *fakeHID, *fakeClock) {
	d, hub, clock := newTestDevice()
	for i := 0; i < fans; i++ {
		hub.fans[i] = fakeFan{status: fanConnected, rpm: 900}
	}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 340}
	d.getDevices()
	d.getDeviceData()
	return d, hub, clock
}

// coolingTickAfter moves the clock forward, polls and runs one speed loop tick
func coolingTickAfter(d *Device, clock *fakeClock, state *coolingTickState, graph bool, step time.Duration) {
	pollAfter(d, clock, step)
	d.coolingTick(state, graph)
}

// coolingLastSpeed returns the duty most recently written for a channel
func coolingLastSpeed(t *testing.T, hub *fakeHID, channelId int) byte {
	t.Helper()
	for i := len(hub.speedWrites) - 1; i >= 0; i-- {
		if speed, ok := speedsOf(t, hub.speedWrites[i])[channelId]; ok {
			return speed
		}
	}
	t.Fatalf("no speed was written for channel %d", channelId)
	return 0
}

// Characterisation: profiles without hysteresis and fallback follow the probe
// the way the speed loop always did.
func TestCoolingTick_GraphProfileFollowsProbe(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolGraph"
	state := d.newCoolingTickState()

	steps := []struct {
		tenths int16
		want   byte
	}{
		{tenths: 340, want: 35},
		{tenths: 440, want: 75},
		{tenths: 200, want: 30},
		{tenths: 700, want: 100},
	}
	for i, step := range steps {
		hub.probes[0].tenths = step.tenths
		coolingTickAfter(d, clock, state, true, 3*time.Second)
		if len(hub.speedWrites) != i+1 {
			t.Fatalf("probe %d: speed writes = %d, want %d", step.tenths, len(hub.speedWrites), i+1)
		}
		if got := coolingLastSpeed(t, hub, 0); got != step.want {
			t.Fatalf("probe %d: fan duty = %d, want %d", step.tenths, got, step.want)
		}
	}
}

func TestCoolingTick_StepProfileFollowsProbe(t *testing.T) {
	coolingUseProfile(t, "CoolStep", coolingProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolStep"
	state := d.newCoolingTickState()

	steps := []struct {
		tenths int16
		want   byte
	}{
		{tenths: 100, want: 30},
		{tenths: 300, want: 45},
		{tenths: 500, want: 80},
	}
	for i, step := range steps {
		hub.probes[0].tenths = step.tenths
		coolingTickAfter(d, clock, state, false, 3*time.Second)
		if len(hub.speedWrites) != i+1 {
			t.Fatalf("probe %d: speed writes = %d, want %d", step.tenths, len(hub.speedWrites), i+1)
		}
		if got := coolingLastSpeed(t, hub, 0); got != step.want {
			t.Fatalf("probe %d: fan duty = %d, want %d", step.tenths, got, step.want)
		}
	}

	// A temperature outside every step holds the previous duty without a write
	hub.probes[0].tenths = 750
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	if len(hub.speedWrites) != 3 {
		t.Fatalf("speed writes after an out-of-range temperature = %d, want 3", len(hub.speedWrites))
	}
	if got := d.Devices[0].Duty; got != 80 {
		t.Fatalf("fan duty after an out-of-range temperature = %d, want 80", got)
	}
}

func TestCoolingTick_UnchangedTemperatureIsNotRewritten(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolGraph"
	state := d.newCoolingTickState()

	for i := 0; i < 3; i++ {
		coolingTickAfter(d, clock, state, true, 3*time.Second)
	}
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes = %d, want 1", len(hub.speedWrites))
	}
	if got := coolingLastSpeed(t, hub, 0); got != 35 {
		t.Fatalf("fan duty = %d, want 35", got)
	}
}

func TestCoolingTick_OtherSensorWithoutReadingAssumes50(t *testing.T) {
	coolingUseProfile(t, "CoolMemory", coolingMemoryProfile(t))
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolMemory"
	state := d.newCoolingTickState()

	// No reading: the curve is evaluated at 50 degrees, its top point
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if got := coolingLastSpeed(t, hub, 0); got != 100 {
		t.Fatalf("fan duty without a reading = %d, want 100", got)
	}

	temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 34)
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if got := coolingLastSpeed(t, hub, 0); got != 35 {
		t.Fatalf("fan duty at 34 degrees = %d, want 35", got)
	}
}

func TestCoolingTick_FansDoNotShareTemperature(t *testing.T) {
	coolingUseProfile(t, "CoolMemory", coolingMemoryProfile(t))

	// A sensor type this driver has no source for: the fan must run at the
	// assumed 50 degrees, not at whatever another fan's sensor read.
	unsourced := coolingProbeProfile()
	unsourced.Sensor = temperatures.SensorTypeLiquidTemperature
	coolingUseProfile(t, "CoolUnsourced", unsourced)

	d, _, clock := newCoolingTickDevice(2)
	d.Devices[0].Profile = "CoolMemory"
	d.Devices[1].Profile = "CoolUnsourced"
	temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 30)
	state := d.newCoolingTickState()

	coolingTickAfter(d, clock, state, true, 3*time.Second)

	if got := d.Devices[0].Duty; got != 30 {
		t.Fatalf("fan 0 duty = %d, want 30 (its own sensor at 30 degrees)", got)
	}
	if got := d.Devices[1].Duty; got != 100 {
		t.Fatalf("fan 1 duty = %d, want 100 (no reading, assumed 50 degrees)", got)
	}
}
