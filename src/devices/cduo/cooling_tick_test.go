package cduo

import (
	"OpenLinkHub/src/temperatures"
	"encoding/json"
	"sync"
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

// coolingHotProbeProfile is bound to the first probe like coolingProbeProfile,
// with a curve that keeps rising past the assumed 50 degrees
func coolingHotProbeProfile() temperatures.TemperatureProfileData {
	profile := *coolingHotGraphProfile()
	profile.Profiles = coolingHotStepProfile().Profiles
	profile.Device = testSerial
	profile.ChannelId = coolingTestProbeChannel
	return profile
}

// newCoolingHotFaultedDevice returns a one-fan device on the hot curve whose
// probe read 70 degrees and then went stale
func newCoolingHotFaultedDevice(t *testing.T, profile temperatures.TemperatureProfileData, graph bool) (*Device, *fakeHID, *fakeClock, *coolingTickState) {
	t.Helper()
	coolingUseProfile(t, "CoolHot", profile)
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	hub.probes[0].tenths = 700
	coolingTickAfter(d, clock, state, graph, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)

	hub.probes[0].status = probeMissing
	coolingTickAfter(d, clock, state, graph, 3*time.Second)
	coolingTickAfter(d, clock, state, graph, 3*time.Second)
	return d, hub, clock, state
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
	state := newCoolingTickState()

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
	state := newCoolingTickState()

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
	state := newCoolingTickState()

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
	state := newCoolingTickState()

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
	state := newCoolingTickState()

	coolingTickAfter(d, clock, state, true, 3*time.Second)

	if got := d.Devices[0].Duty; got != 30 {
		t.Fatalf("fan 0 duty = %d, want 30 (its own sensor at 30 degrees)", got)
	}
	if got := d.Devices[1].Duty; got != 100 {
		t.Fatalf("fan 1 duty = %d, want 100 (no reading, assumed 50 degrees)", got)
	}
}

// coolingExpectChannel checks what Snapshot reports for one fan channel
func coolingExpectChannel(t *testing.T, d *Device, channelId int, duty int, state string, fallbackDuty int) {
	t.Helper()
	channel := channelOf(t, d.Snapshot(), channelId)
	if channel.Duty != duty || channel.CoolingState != state || channel.FallbackDuty != fallbackDuty {
		t.Fatalf("channel %d: duty %d state %q fallback duty %d, want duty %d state %q fallback duty %d",
			channelId, channel.Duty, channel.CoolingState, channel.FallbackDuty, duty, state, fallbackDuty)
	}
}

// newCoolingFaultedDevice returns a one-fan device on the hot curve whose
// probe read 34 degrees and was then pulled long enough ago for the fan to be
// at the profile's fallback duty
func newCoolingFaultedDevice(t *testing.T, profile temperatures.TemperatureProfileData) (*Device, *fakeHID, *fakeClock, *coolingTickState) {
	t.Helper()
	coolingUseProfile(t, "CoolFallback", profile)
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolFallback"
	state := newCoolingTickState()

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 37, coolingStateOk, 0)

	hub.probes[0].status = probeMissing
	// The last valid reading is 3 s old: still inside the stale interval
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 37, coolingStateOk, 0)
	// 6 s old: stale
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	return d, hub, clock, state
}

func TestCoolingTick_ProbePulledGoesToFallback(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 90
	d, hub, _, _ := newCoolingFaultedDevice(t, profile)

	if got := coolingLastSpeed(t, hub, 0); got != 90 {
		t.Fatalf("fan duty written after the probe went stale = %d, want 90", got)
	}
	coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)
	if channel := channelOf(t, d.Snapshot(), 0); !channel.DutyConfirmed {
		t.Fatal("fallback duty not confirmed")
	}
	if len(hub.speedWrites) != 2 {
		t.Fatalf("speed writes = %d, want 2 (curve, then fallback)", len(hub.speedWrites))
	}
}

func TestCoolingTick_ProbeReturnsAfter15s(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 90
	d, hub, clock, state := newCoolingFaultedDevice(t, profile)

	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 340}
	// First valid tick, then 12 more seconds: not yet 15 s of valid samples
	for i := 0; i < 5; i++ {
		coolingTickAfter(d, clock, state, true, 3*time.Second)
		coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)
	}
	if len(hub.speedWrites) != 2 {
		t.Fatalf("speed writes while recovering = %d, want 2", len(hub.speedWrites))
	}

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 37, coolingStateOk, 0)
	if got := coolingLastSpeed(t, hub, 0); got != 37 {
		t.Fatalf("fan duty written after recovery = %d, want 37", got)
	}
}

func TestCoolingTick_NoFallbackConfiguredAssumes50(t *testing.T) {
	d, hub, _, _ := newCoolingFaultedDevice(t, coolingHotProbeProfile())

	// The curve at the assumed 50 degrees gives 40 %
	if got := coolingLastSpeed(t, hub, 0); got != 40 {
		t.Fatalf("fan duty written after the probe went stale = %d, want 40", got)
	}
	coolingExpectChannel(t, d, 0, 40, coolingStateProbeUnavailable, 40)
}

func TestCoolingTick_MissingProbeChannelFallsBack(t *testing.T) {
	tests := []struct {
		name      string
		channelId int
	}{
		{name: "channel does not exist", channelId: 5},
		{name: "channel is a fan", channelId: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			profile := coolingHotProbeProfile()
			profile.ChannelId = tt.channelId
			profile.FallbackFans = 90
			coolingUseProfile(t, "CoolMissing", profile)
			d, hub, clock := newCoolingTickDevice(1)
			d.Devices[0].Profile = "CoolMissing"
			state := newCoolingTickState()

			coolingTickAfter(d, clock, state, true, 3*time.Second)

			if got := coolingLastSpeed(t, hub, 0); got != 90 {
				t.Fatalf("fan duty = %d, want the fallback duty 90", got)
			}
			coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)
		})
	}
}

func TestCoolingTick_UnacknowledgedWriteIsRetriedNextTick(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolGraph"
	state := newCoolingTickState()
	coolingTickAfter(d, clock, state, true, 3*time.Second)

	// The hub takes the next speed write but never answers it
	hub.probes[0].tenths = 440
	hub.onSpeedWrite = func() { hub.readErr = errUSB }
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 2 {
		t.Fatalf("speed writes in the failing tick = %d, want 2 (one attempt)", len(hub.speedWrites))
	}
	if channel := channelOf(t, d.Snapshot(), 0); channel.Duty != 75 || channel.DutyConfirmed {
		t.Fatalf("after the failed write: duty %d confirmed %v, want 75 unconfirmed", channel.Duty, channel.DutyConfirmed)
	}

	hub.onSpeedWrite = nil
	hub.readErr = nil
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 3 {
		t.Fatalf("speed writes after the retry tick = %d, want 3", len(hub.speedWrites))
	}
	if channel := channelOf(t, d.Snapshot(), 0); channel.Duty != 75 || !channel.DutyConfirmed {
		t.Fatalf("after the retry: duty %d confirmed %v, want 75 confirmed", channel.Duty, channel.DutyConfirmed)
	}

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 3 {
		t.Fatalf("speed writes after a confirmed retry = %d, want 3", len(hub.speedWrites))
	}
}

func TestCoolingTick_ResendsUnchangedDutyAfter30s(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolGraph"
	state := newCoolingTickState()

	// First write on the first tick, then nothing for the next 27 s
	for i := 0; i < 10; i++ {
		coolingTickAfter(d, clock, state, true, 3*time.Second)
	}
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes in the first 27 s = %d, want 1", len(hub.speedWrites))
	}

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 2 {
		t.Fatalf("speed writes 30 s after the first = %d, want 2", len(hub.speedWrites))
	}
	if got := coolingLastSpeed(t, hub, 0); got != 35 {
		t.Fatalf("re-sent duty = %d, want 35", got)
	}

	for i := 0; i < 10; i++ {
		coolingTickAfter(d, clock, state, true, 3*time.Second)
	}
	if len(hub.speedWrites) != 3 {
		t.Fatalf("speed writes after 60 s = %d, want 3", len(hub.speedWrites))
	}
}

func TestCoolingTick_FirstTickWritesEveryFanThenOnlyChanges(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	coolingUseProfile(t, "CoolMemory", coolingMemoryProfile(t))
	temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 44)
	d, hub, clock := newCoolingTickDevice(2)
	d.Devices[0].Profile = "CoolGraph"
	d.Devices[1].Profile = "CoolMemory"
	state := newCoolingTickState()

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes on the first tick = %d, want 1", len(hub.speedWrites))
	}
	speeds := speedsOf(t, hub.speedWrites[0])
	if len(speeds) != 2 || speeds[0] != 35 || speeds[1] != 75 {
		t.Fatalf("first tick wrote %v, want fan 0 at 35 and fan 1 at 75", speeds)
	}

	// Only fan 1's sensor moves: only fan 1 is written
	temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 34)
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 2 {
		t.Fatalf("speed writes after one sensor moved = %d, want 2", len(hub.speedWrites))
	}
	speeds = speedsOf(t, hub.speedWrites[1])
	if len(speeds) != 1 || speeds[1] != 35 {
		t.Fatalf("second tick wrote %v, want only fan 1 at 35", speeds)
	}
}

func TestCoolingTick_HysteresisHoldsDutyOnSmallFall(t *testing.T) {
	profile := coolingProbeProfile()
	profile.Hysteresis = 2
	coolingUseProfile(t, "CoolHysteresis", profile)
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHysteresis"
	state := newCoolingTickState()

	hub.probes[0].tenths = 440
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 75, coolingStateOk, 0)

	// One degree down is inside the band: no change, no write
	hub.probes[0].tenths = 430
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 75, coolingStateOk, 0)
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes after a fall inside the band = %d, want 1", len(hub.speedWrites))
	}

	// Four degrees down: the curve is followed two degrees behind, at 42
	hub.probes[0].tenths = 400
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 65, coolingStateOk, 0)
}

func TestCoolingTick_OtherSensorNeverFaults(t *testing.T) {
	profile := coolingMemoryProfile(t)
	profile.FallbackFans = 90
	coolingUseProfile(t, "CoolMemory", profile)
	d, _, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolMemory"
	state := newCoolingTickState()

	// No reading from a sensor without validity information keeps the old
	// behaviour: the curve at 50 degrees, not the fallback duty
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

func TestCoolingTick_StateInDeviceJSON(t *testing.T) {
	coolingUseProfile(t, "CoolGraph", coolingProbeProfile())
	d, _, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolGraph"
	state := newCoolingTickState()
	coolingTickAfter(d, clock, state, true, 3*time.Second)

	encoded, err := json.Marshal(d.Devices[0])
	if err != nil {
		t.Fatalf("encode fan channel: %v", err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode fan channel: %v", err)
	}
	if string(fields["coolingState"]) != `"ok"` || string(fields["coolingTemp"]) != "34" {
		t.Fatalf("coolingState = %s coolingTemp = %s, want \"ok\" and 34", fields["coolingState"], fields["coolingTemp"])
	}
}

func TestSetCoolingManual_MarksFansIncludingLateOnes(t *testing.T) {
	d, hub, clock := newCoolingTickDevice(1)

	d.setCoolingManual()

	snapshot := d.Snapshot()
	if got := channelOf(t, snapshot, 0).CoolingState; got != coolingStateManual {
		t.Fatalf("fan state = %q, want manual", got)
	}
	if got := channelOf(t, snapshot, coolingTestProbeChannel).CoolingState; got != "" {
		t.Fatalf("probe state = %q, want it empty", got)
	}

	hub.fans[1] = fakeFan{status: fanConnected, rpm: 800}
	pollAfter(d, clock, time.Second)
	pollAfter(d, clock, time.Second)
	if got := channelOf(t, d.Snapshot(), 1).CoolingState; got != coolingStateManual {
		t.Fatalf("late fan state = %q, want manual", got)
	}
}

// Run with -race: the speed loop, the poller and Snapshot share the channels.
func TestCoolingTick_ConcurrentWithPollAndSnapshot(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 90
	coolingUseProfile(t, "CoolGraph", profile)

	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.Devices[0].Profile = "CoolGraph"
	state := newCoolingTickState()

	// The profile's probe is not there yet: the fan starts on the fallback speed
	d.coolingTick(state, true)
	coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if i == 100 {
				// The probe the profile points at appears while the loop runs
				hub.probes[0] = fakeProbe{status: probeConnected, tenths: 340}
			}
			d.getDeviceData()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.coolingTick(state, true)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.Snapshot()
		}
	}()
	wg.Wait()

	// The clock did not move, so the probe has not been valid for 15 s yet
	d.coolingTick(state, true)
	coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)
	if _, ok := d.Devices[coolingTestProbeChannel]; !ok {
		t.Fatal("probe was not registered while the loop ran")
	}
}

func TestCoolingTick_ProfileChangeStartsOver(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 90
	d, hub, clock, state := newCoolingFaultedDevice(t, profile)
	coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)

	// A profile on another sensor owes nothing to the old profile's probe fault
	coolingUseProfile(t, "CoolMemory", coolingMemoryProfile(t))
	temperatures.SetMemoryTemperature(coolingTestMemoryChannel, 34)
	d.Devices[0].Profile = "CoolMemory"
	coolingTickAfter(d, clock, state, true, 3*time.Second)

	coolingExpectChannel(t, d, 0, 35, coolingStateOk, 0)
	if got := coolingLastSpeed(t, hub, 0); got != 35 {
		t.Fatalf("fan duty after the profile change = %d, want 35", got)
	}
}

// Without a fallback speed the loop behaves as it always did: a reading of
// 100 degrees or more is used as it is and runs the top of the curve.
func TestCoolingTick_HighReadingWithoutFallbackFollowsCurve(t *testing.T) {
	profile := coolingProbeProfile()
	profile.Points[1] = []temperatures.Point{{X: 0, Y: 30}, {X: 50, Y: 40}, {X: 100, Y: 100}}
	coolingUseProfile(t, "CoolHot", profile)
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	hub.probes[0].tenths = 1050
	coolingTickAfter(d, clock, state, true, 3*time.Second)

	if got := coolingLastSpeed(t, hub, 0); got != 100 {
		t.Fatalf("fan duty at 105 degrees = %d, want the top of the curve 100", got)
	}
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

// With a fallback speed configured the same reading is not trusted
func TestCoolingTick_HighReadingWithFallbackGoesToFallback(t *testing.T) {
	profile := coolingProbeProfile()
	profile.Points[1] = []temperatures.Point{{X: 0, Y: 30}, {X: 50, Y: 40}, {X: 100, Y: 100}}
	profile.FallbackFans = 90
	coolingUseProfile(t, "CoolHot", profile)
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	hub.probes[0].tenths = 1050
	coolingTickAfter(d, clock, state, true, 3*time.Second)

	if got := coolingLastSpeed(t, hub, 0); got != 90 {
		t.Fatalf("fan duty at 105 degrees = %d, want the fallback speed 90", got)
	}
	coolingExpectChannel(t, d, 0, 90, coolingStateProbeUnavailable, 90)
}

func TestCoolingTick_RecoveryHoldFollowsHotProbe(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 40
	d, hub, clock, state := newCoolingHotFaultedDevice(t, profile, true)
	coolingExpectChannel(t, d, 0, 40, coolingStateProbeUnavailable, 40)

	// The probe is back at 70 degrees: the fan must not sit at 40 % for 15 s
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 700}
	for i := 0; i < 5; i++ {
		coolingTickAfter(d, clock, state, true, 3*time.Second)
		coolingExpectChannel(t, d, 0, 100, coolingStateProbeUnavailable, 100)
	}
	if got := coolingLastSpeed(t, hub, 0); got != 100 {
		t.Fatalf("fan duty written during the hold = %d, want 100", got)
	}

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

func TestCoolingTick_NoFallbackRecoversOnFirstValidSample(t *testing.T) {
	d, hub, clock, state := newCoolingHotFaultedDevice(t, coolingHotProbeProfile(), true)
	coolingExpectChannel(t, d, 0, 40, coolingStateProbeUnavailable, 40)

	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 700}
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

func TestCoolingTick_UnacknowledgedWriteThenRevertIsWritten(t *testing.T) {
	coolingUseProfile(t, "CoolHot", coolingHotProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	hub.probes[0].tenths = 700
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)

	// 40 % goes out and the hub never answers
	hub.probes[0].tenths = 500
	hub.onSpeedWrite = func() { hub.readErr = errUSB }
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	hub.onSpeedWrite = nil
	hub.readErr = nil
	if got := coolingLastSpeed(t, hub, 0); got != 40 || len(hub.speedWrites) != 2 {
		t.Fatalf("failing tick: last speed %d in %d writes, want 40 in 2", got, len(hub.speedWrites))
	}

	// The probe is hot again before the next tick: 100 % must be sent
	hub.probes[0].tenths = 700
	coolingTickAfter(d, clock, state, true, 3*time.Second)
	if len(hub.speedWrites) != 3 {
		t.Fatalf("speed writes after reverting to the confirmed duty = %d, want 3", len(hub.speedWrites))
	}
	if got := coolingLastSpeed(t, hub, 0); got != 100 {
		t.Fatalf("fan duty written after reverting = %d, want 100", got)
	}
	if channel := channelOf(t, d.Snapshot(), 0); channel.Duty != 100 || !channel.DutyConfirmed {
		t.Fatalf("after reverting: duty %d confirmed %v, want 100 confirmed", channel.Duty, channel.DutyConfirmed)
	}
}

func TestCoolingTick_StepFallbackDoesNotBecomeHeldDuty(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 60
	d, hub, clock, state := newCoolingHotFaultedDevice(t, profile, false)
	coolingExpectChannel(t, d, 0, 60, coolingStateProbeUnavailable, 60)

	// The probe comes back at a temperature above every step
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 950}
	for i := 0; i < 5; i++ {
		coolingTickAfter(d, clock, state, false, 3*time.Second)
		coolingExpectChannel(t, d, 0, 60, coolingStateProbeUnavailable, 60)
	}

	// Recovered with no matching step: the duty held is the last one a step
	// gave (100), not the fallback duty
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

func TestCoolingTick_StepWithoutMatchWritesNothingAtStart(t *testing.T) {
	coolingUseProfile(t, "CoolHot", coolingHotProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	// 95 degrees is above every step: the hub keeps whatever it is set to
	hub.probes[0].tenths = 950
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	if len(hub.speedWrites) != 0 {
		t.Fatalf("speed writes with no matching step = %d (%v), want 0", len(hub.speedWrites), speedsOf(t, hub.speedWrites[0]))
	}
	if got := channelOf(t, d.Snapshot(), 0).CoolingState; got != coolingStateOk {
		t.Fatalf("state = %q, want ok", got)
	}

	hub.probes[0].tenths = 700
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	if len(hub.speedWrites) != 1 || coolingLastSpeed(t, hub, 0) != 100 {
		t.Fatalf("speed writes once a step matches = %d, want one write of 100", len(hub.speedWrites))
	}
}

func TestCoolingTick_StepWithoutMatchWritesNothingAfterProfileChange(t *testing.T) {
	coolingUseProfile(t, "CoolHot", coolingHotProbeProfile())
	coolingUseProfile(t, "CoolHotOther", coolingHotProbeProfile())
	d, hub, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	state := newCoolingTickState()

	hub.probes[0].tenths = 700
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	if len(hub.speedWrites) != 1 || coolingLastSpeed(t, hub, 0) != 100 {
		t.Fatalf("speed writes = %d, want one write of 100", len(hub.speedWrites))
	}

	// New profile, temperature above every step: nothing is written
	hub.probes[0].tenths = 950
	d.Devices[0].Profile = "CoolHotOther"
	coolingTickAfter(d, clock, state, false, 3*time.Second)
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes after a profile change with no matching step = %d, want 1", len(hub.speedWrites))
	}
	coolingExpectChannel(t, d, 0, 100, coolingStateOk, 0)
}

func TestCoolingTick_FallbackNeverBelowAssumed50(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.FallbackFans = 25
	d, hub, _, _ := newCoolingHotFaultedDevice(t, profile, true)

	// Without a fallback the fan would get the curve at 50 degrees (40 %); a
	// configured fallback must not cool less than that
	if got := coolingLastSpeed(t, hub, 0); got != 40 {
		t.Fatalf("fan duty written after the probe went stale = %d, want 40", got)
	}
	coolingExpectChannel(t, d, 0, 40, coolingStateProbeUnavailable, 40)
}

// Run with -race: the API changes a channel's profile and label while the
// speed loop and Snapshot read them.
func TestCoolingTick_ConcurrentWithProfileAndLabelChanges(t *testing.T) {
	useProfileDirectory(t)
	coolingUseProfile(t, "CoolHot", coolingHotProbeProfile())
	coolingUseProfile(t, "CoolHotOther", coolingHotProbeProfile())
	d, _, _ := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolHot"
	d.saveDeviceProfile()
	state := newCoolingTickState()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			if got := d.UpdateSpeedProfile(0, "CoolHotOther"); got != 1 {
				t.Errorf("UpdateSpeedProfile() = %d, want 1", got)
				return
			}
			d.UpdateDeviceLabel(0, "Stand fan")
			d.ResetSpeedProfiles("CoolHotOther")
			d.UpdateSpeedProfileBulk([]int{0}, "CoolHot")
			d.UpdateDeviceLabel(0, "Fan")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.coolingTick(state, true)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.Snapshot()
		}
	}()
	wg.Wait()

	channel := channelOf(t, d.Snapshot(), 0)
	if channel.Profile != "CoolHot" || channel.Label != "Fan" {
		t.Fatalf("channel profile %q label %q, want CoolHot and Fan", channel.Profile, channel.Label)
	}
}

// coolingExpectSensor checks which probe channel Snapshot reports as the
// input of a fan's curve
func coolingExpectSensor(t *testing.T, d *Device, channelId int, want int) {
	t.Helper()
	if got := channelOf(t, d.Snapshot(), channelId).SensorChannelId; got != want {
		t.Fatalf("channel %d: sensor channel = %d, want %d", channelId, got, want)
	}
}

func TestSnapshot_SensorChannelFollowsProbeProfile(t *testing.T) {
	coolingUseProfile(t, "CoolSensor", coolingProbeProfile())
	d, _, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolSensor"
	state := newCoolingTickState()

	// Nothing is known before the speed loop has run once
	coolingExpectSensor(t, d, 0, -1)

	coolingTickAfter(d, clock, state, true, 3*time.Second)
	coolingExpectSensor(t, d, 0, coolingTestProbeChannel)
	// Only fans have a curve
	coolingExpectSensor(t, d, coolingTestProbeChannel, -1)
}

// The curve is bound to a probe port with nothing on it while another probe
// reads fine: the snapshot must name the channel the curve reads, not the
// healthy one.
func TestSnapshot_SensorChannelOfUnfittedProbe(t *testing.T) {
	profile := coolingHotProbeProfile()
	profile.ChannelId = coolingTestProbeChannel + 1 // second probe port, not fitted
	profile.FallbackFans = 100
	coolingUseProfile(t, "CoolUnfitted", profile)
	d, _, clock := newCoolingTickDevice(1)
	d.Devices[0].Profile = "CoolUnfitted"
	state := newCoolingTickState()

	coolingTickAfter(d, clock, state, true, 3*time.Second)

	coolingExpectChannel(t, d, 0, 100, coolingStateProbeUnavailable, 100)
	coolingExpectSensor(t, d, 0, coolingTestProbeChannel+1)
	if !channelOf(t, d.Snapshot(), coolingTestProbeChannel).Valid {
		t.Fatal("the fitted probe must still read fine")
	}
}

func TestSnapshot_SensorChannelOnlyForHubProbes(t *testing.T) {
	t.Run("memory sensor", func(t *testing.T) {
		coolingUseProfile(t, "CoolMemory", coolingMemoryProfile(t))
		d, _, clock := newCoolingTickDevice(1)
		d.Devices[0].Profile = "CoolMemory"
		state := newCoolingTickState()

		coolingTickAfter(d, clock, state, true, 3*time.Second)
		coolingExpectSensor(t, d, 0, -1)
	})

	t.Run("profile moved from a probe to the CPU", func(t *testing.T) {
		coolingUseProfile(t, "CoolSensor", coolingProbeProfile())
		cpu := coolingProbeProfile()
		cpu.Sensor = temperatures.SensorTypeCPU
		coolingUseProfile(t, "CoolCpu", cpu)
		d, _, clock := newCoolingTickDevice(1)
		d.Devices[0].Profile = "CoolSensor"
		state := newCoolingTickState()

		coolingTickAfter(d, clock, state, true, 3*time.Second)
		coolingExpectSensor(t, d, 0, coolingTestProbeChannel)

		d.Devices[0].Profile = "CoolCpu"
		coolingTickAfter(d, clock, state, true, 3*time.Second)
		coolingExpectSensor(t, d, 0, -1)
	})

	t.Run("manual mode", func(t *testing.T) {
		coolingUseProfile(t, "CoolSensor", coolingProbeProfile())
		d, _, clock := newCoolingTickDevice(1)
		d.Devices[0].Profile = "CoolSensor"
		state := newCoolingTickState()
		coolingTickAfter(d, clock, state, true, 3*time.Second)

		d.setCoolingManual()
		coolingExpectSensor(t, d, 0, -1)
	})
}
