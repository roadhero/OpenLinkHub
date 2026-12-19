package standview

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock.
type fakeClock struct {
	t time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// fakeSource is a controller with real state: tests change the fields and the
// view reads a fresh copy on every sample.
type fakeSource struct {
	clock *fakeClock

	present bool
	online  bool
	manual  bool

	hasFan       bool
	fanReads     bool // the tach read succeeds on each sample
	rpm          int
	duty         int
	confirmed    bool
	coolingState string
	fallbackDuty int
	sensor       int // probe channel the curve is bound to

	hasProbe   bool
	probeReads bool
	tempC      float32

	lastRead  time.Time
	fanAt     time.Time
	probeAt   time.Time
	dutyAt    time.Time
	fanStale  bool // the driver's stale interval has passed for the fan
	probeGone bool // same, for the probe
}

// newHealthySource is a connected DUO with one fan and one probe, running the
// curve at 58 %.
func newHealthySource(clock *fakeClock) *fakeSource {
	return &fakeSource{
		clock:        clock,
		present:      true,
		online:       true,
		hasFan:       true,
		fanReads:     true,
		rpm:          1240,
		duty:         58,
		confirmed:    true,
		coolingState: "ok",
		sensor:       2,
		hasProbe:     true,
		probeReads:   true,
		tempC:        35.8,
		dutyAt:       clock.Now(),
	}
}

func (s *fakeSource) Input() Input {
	now := s.clock.Now()
	in := Input{Present: s.present, Online: s.online, Manual: s.manual, Now: now}
	if !s.present {
		return in
	}
	if s.online {
		s.lastRead = now
	}
	in.LastReadAt = s.lastRead

	// Probe first, and extra channels around, so that picking by lowest
	// channel id is exercised rather than slice order.
	if s.hasProbe {
		if s.online && s.probeReads {
			s.probeAt = now
		}
		probe := Channel{ChannelId: 2, IsProbe: true, Label: "Stand temperature", LastValidAt: s.probeAt, SensorChannelId: -1}
		if s.online && s.probeReads && !s.probeGone {
			probe.Valid = true
			probe.TempC = s.tempC
		}
		in.Channels = append(in.Channels,
			Channel{ChannelId: 3, IsProbe: true, Valid: true, TempC: 99, LastValidAt: now, SensorChannelId: -1},
			probe,
		)
	}
	if s.hasFan {
		if s.online && s.fanReads {
			s.fanAt = now
		}
		fan := Channel{
			ChannelId:     0,
			IsFan:         true,
			Profile:       "Stand",
			LastValidAt:   s.fanAt,
			Duty:          s.duty,
			DutyConfirmed: s.confirmed,
			DutyAt:        s.dutyAt,
			CoolingState:  s.coolingState,
			FallbackDuty:  s.fallbackDuty,

			SensorChannelId: -1,
		}
		// As the driver does: known only while the speed loop drives the fan.
		if s.coolingState == "ok" || s.coolingState == "probe_unavailable" {
			fan.SensorChannelId = s.sensor
		}
		if s.online && s.fanReads && !s.fanStale {
			fan.Valid = true
			fan.Rpm = s.rpm
		}
		in.Channels = append(in.Channels,
			Channel{ChannelId: 1, IsFan: true, Valid: true, Rpm: 7777, Duty: 11, LastValidAt: now, SensorChannelId: -1},
			fan,
		)
	}
	return in
}

// waitForever never gives up on the source: a status is always built from a
// fresh reading, without any real timer.
func waitForever() <-chan time.Time { return nil }

// waitNotAtAll gives up on the source at once when it does not answer.
func waitNotAtAll() <-chan time.Time {
	fired := make(chan time.Time)
	close(fired)
	return fired
}

func newView(clock *fakeClock, source *fakeSource) *View {
	view := New(clock.Now, source.Input)
	view.SetFreshWait(waitForever)
	return view
}

// run samples once per second for d, advancing the clock before each sample.
func run(view *View, clock *fakeClock, d time.Duration) {
	for elapsed := time.Duration(0); elapsed < d; elapsed += time.Second {
		clock.Advance(time.Second)
		view.Sample()
	}
}

func wantFaults(t *testing.T, status Status, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(status.Faults, want) {
		t.Fatalf("faults = %v, want %v", status.Faults, want)
	}
}

func wantMs(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = null, want %d", name, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", name, *got, want)
	}
}

func TestNormalStatus(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 20*time.Second)
	clock.Advance(400 * time.Millisecond)
	status := view.Status()

	wantFaults(t, status)
	if status.V != 1 || status.Mode != ModeAutomatic {
		t.Fatalf("v = %d, mode = %q", status.V, status.Mode)
	}
	if status.ServiceUptimeMs != 20400 {
		t.Fatalf("serviceUptimeMs = %d, want 20400", status.ServiceUptimeMs)
	}
	if !status.Controller.Present || !status.Controller.Online {
		t.Fatalf("controller = %+v", status.Controller)
	}
	// Read at request time, 400 ms after the last sample.
	wantMs(t, "controller.lastReadAgeMs", status.Controller.LastReadAgeMs, 0)

	// The lowest channel of each kind wins, whatever the slice order.
	if status.Probe.ChannelId == nil || *status.Probe.ChannelId != 2 {
		t.Fatalf("probe.channelId = %v, want 2", status.Probe.ChannelId)
	}
	if status.Fan.ChannelId == nil || *status.Fan.ChannelId != 0 {
		t.Fatalf("fan.channelId = %v, want 0", status.Fan.ChannelId)
	}
	if !status.Probe.Valid || status.Probe.Stale || status.Probe.TempC == nil || *status.Probe.TempC != 35.8 {
		t.Fatalf("probe = %+v", status.Probe)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 35.8 {
		t.Fatalf("probe.lastValidTempC = %v, want 35.8", status.Probe.LastValidTempC)
	}
	if status.Probe.Label != "Stand temperature" {
		t.Fatalf("probe.label = %q", status.Probe.Label)
	}
	wantMs(t, "probe.ageMs", status.Probe.AgeMs, 0)
	if !status.Fan.Valid || status.Fan.Rpm == nil || *status.Fan.Rpm != 1240 {
		t.Fatalf("fan = %+v", status.Fan)
	}
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 0)
	if !status.Duty.Known || status.Duty.Percent == nil || *status.Duty.Percent != 58 ||
		!status.Duty.Confirmed || status.Duty.Source != SourceCurve {
		t.Fatalf("duty = %+v", status.Duty)
	}
	wantMs(t, "duty.ageMs", status.Duty.AgeMs, 20400)
	if status.Cooling.ProbeFault || status.Cooling.FallbackActive || status.Cooling.FallbackDuty != nil ||
		status.Cooling.Profile != "Stand" {
		t.Fatalf("cooling = %+v", status.Cooling)
	}
	if status.History.StepMs != 5000 || len(status.History.TempC) != HistoryBuckets {
		t.Fatalf("history step %d, len %d", status.History.StepMs, len(status.History.TempC))
	}
	wantMs(t, "history.newestAgeMs", status.History.NewestAgeMs, 400)
}

// The current values come from the source when the status is asked for, not
// from the last one-second sample: the page must not lag the driver.
func TestStatusReadsTheSourceAtRequestTime(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	// The speed loop publishes a fault between two samples.
	clock.Advance(300 * time.Millisecond)
	source.coolingState = "probe_unavailable"
	source.fallbackDuty = 100
	source.duty = 100
	source.rpm = 2186
	source.dutyAt = clock.Now()
	status := view.Status()

	wantFaults(t, status, FaultProbeUnavailable)
	if status.Duty.Source != SourceFallback || status.Duty.Percent == nil || *status.Duty.Percent != 100 {
		t.Fatalf("duty = %+v, want the fallback duty just published", status.Duty)
	}
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 2186 {
		t.Fatalf("fan = %+v, want the reading at request time", status.Fan)
	}
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 0)
	wantMs(t, "controller.lastReadAgeMs", status.Controller.LastReadAgeMs, 0)
	wantMs(t, "duty.ageMs", status.Duty.AgeMs, 0)
}

// The first status after start must not wait for a sample to stop saying
// "starting" once the controller reads.
func TestStatusBeforeFirstSampleSeesTheController(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	status := view.Status()
	wantFaults(t, status)
	if status.Probe.TempC == nil || *status.Probe.TempC != 35.8 {
		t.Fatalf("probe = %+v", status.Probe)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 35.8 {
		t.Fatalf("probe.lastValidTempC = %v, want the live value", status.Probe.LastValidTempC)
	}
}

// Only the sampler fills the history. When it stops, the history ages while
// the current values stay as fresh as the source.
func TestHistoryAgesWhenSamplerStops(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 20*time.Second)
	clock.Advance(30 * time.Second) // no Sample in between
	status := view.Status()

	wantMs(t, "history.newestAgeMs", status.History.NewestAgeMs, 30000)
	if status.History.TempC[HistoryBuckets-1] != nil {
		t.Fatal("the current bucket must stay empty without a sample")
	}
	wantMs(t, "probe.ageMs", status.Probe.AgeMs, 0)
}

// A stall still needs ten seconds of samples; a status request in between
// neither starts nor shortens the timer, and a turning fan clears it at once.
func TestFanStallUsesSampledTimerAndFreshReading(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.rpm = 0
	clock.Advance(30 * time.Second) // no samples: the timer never started
	wantFaults(t, view.Status())

	run(view, clock, 11*time.Second)
	wantFaults(t, view.Status(), FaultFanStalled)

	source.rpm = 700 // turning again, not sampled yet
	clock.Advance(200 * time.Millisecond)
	wantFaults(t, view.Status())
}

func TestHistoryBucketRollOver(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	// Samples at 1..4 s fall in bucket 0; the last one in a bucket wins.
	source.tempC = 30.0
	run(view, clock, 3*time.Second)
	source.tempC = 30.44
	run(view, clock, 1*time.Second)
	// Samples at 5..9 s fall in bucket 1.
	source.tempC = 31.26
	run(view, clock, 5*time.Second)

	history := view.Status().History.TempC
	last := HistoryBuckets - 1
	if history[last] == nil || *history[last] != 31.3 {
		t.Fatalf("current bucket = %v, want 31.3", history[last])
	}
	if history[last-1] == nil || *history[last-1] != 30.4 {
		t.Fatalf("previous bucket = %v, want 30.4", history[last-1])
	}
	for i := 0; i < last-1; i++ {
		if history[i] != nil {
			t.Fatalf("bucket %d = %v, want null before service start", i, *history[i])
		}
	}
}

func TestHistoryLeavesGapsForMissingData(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 9*time.Second) // buckets 0 and 1
	source.probeReads = false
	run(view, clock, 10*time.Second) // buckets 2 and 3: nothing valid
	source.probeReads = true
	run(view, clock, 5*time.Second) // bucket 4

	history := view.Status().History.TempC
	last := HistoryBuckets - 1
	want := []bool{true, true, false, false, true} // buckets 0..4
	for i, set := range want {
		got := history[last-4+i] != nil
		if got != set {
			t.Fatalf("bucket %d set = %v, want %v", i, got, set)
		}
	}
}

func TestHistoryGapWhenSamplerSkipsBuckets(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 4*time.Second) // bucket 0
	clock.Advance(16 * time.Second) // t = 20 s, bucket 4, no samples on the way
	view.Sample()

	history := view.Status().History.TempC
	last := HistoryBuckets - 1
	for offset := 1; offset <= 3; offset++ {
		if history[last-offset] != nil {
			t.Fatalf("skipped bucket at -%d = %v, want null", offset, *history[last-offset])
		}
	}
	if history[last] == nil || history[last-4] == nil {
		t.Fatalf("buckets around the gap must be set: %v, %v", history[last-4], history[last])
	}
}

func TestHistoryCurrentBucketIsEmptyUntilSampled(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 4*time.Second) // bucket 0
	clock.Advance(7 * time.Second)  // t = 11 s, bucket 2, not sampled yet

	history := view.Status().History.TempC
	last := HistoryBuckets - 1
	if history[last] != nil || history[last-1] != nil {
		t.Fatalf("unsampled buckets must be null: %v, %v", history[last-1], history[last])
	}
	if history[last-2] == nil {
		t.Fatal("bucket 0 must have moved two places left")
	}
}

func TestHistoryWrapsAfterTenMinutes(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	source.tempC = 30
	run(view, clock, 4*time.Second) // bucket 0 holds 30
	source.tempC = 40
	run(view, clock, 11*time.Minute)

	history := view.Status().History.TempC
	for i, value := range history {
		if value == nil || *value != 40 {
			t.Fatalf("bucket %d = %v, want 40 after wrap", i, value)
		}
	}
}

func TestHistoryClearsAfterLongPause(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, time.Minute)
	clock.Advance(25 * time.Minute) // longer than the ring
	view.Sample()

	history := view.Status().History.TempC
	last := HistoryBuckets - 1
	for i := 0; i < last; i++ {
		if history[i] != nil {
			t.Fatalf("bucket %d = %v, want null after a pause longer than the ring", i, *history[i])
		}
	}
	if history[last] == nil {
		t.Fatal("current bucket must hold the new sample")
	}
}

func TestRestartStartsWithEmptyRing(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.online = false // the first poll has not succeeded yet
	view := newView(clock, source)

	status := view.Status() // before any sample
	if len(status.History.TempC) != HistoryBuckets {
		t.Fatalf("history len = %d, want %d", len(status.History.TempC), HistoryBuckets)
	}
	for i, value := range status.History.TempC {
		if value != nil {
			t.Fatalf("bucket %d = %v, want null on a fresh view", i, *value)
		}
	}
	if status.History.NewestAgeMs != nil {
		t.Fatalf("history.newestAgeMs = %d, want null", *status.History.NewestAgeMs)
	}
	if status.ServiceUptimeMs != 0 {
		t.Fatalf("serviceUptimeMs = %d, want 0", status.ServiceUptimeMs)
	}
	wantFaults(t, status, FaultStarting)
}

func TestStartWindow(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{clock: clock} // no controller found
	view := newView(clock, source)

	run(view, clock, 14*time.Second)
	wantFaults(t, view.Status(), FaultStarting)

	run(view, clock, 1*time.Second) // 15 s: the window is over
	wantFaults(t, view.Status(), FaultControllerOffline)
}

func TestStartWindowCoversControllerNotYetPolled(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.online = false // instance exists, first poll has not succeeded
	view := newView(clock, source)

	run(view, clock, 5*time.Second)
	wantFaults(t, view.Status(), FaultStarting)

	source.online = true
	run(view, clock, 1*time.Second)
	wantFaults(t, view.Status())
}

func TestStartWindowEndsOnFirstValidSample(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)

	run(view, clock, 2*time.Second)
	wantFaults(t, view.Status())

	// Once readings were seen, losing the controller is reported at once,
	// even inside the first 15 s.
	source.online = false
	run(view, clock, 1*time.Second)
	wantFaults(t, view.Status(), FaultControllerOffline)
}

func TestControllerOfflineStandsAlone(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.online = false
	source.coolingState = "probe_unavailable"
	run(view, clock, 30*time.Second)
	status := view.Status()

	wantFaults(t, status, FaultControllerOffline)
	if !status.Controller.Present || status.Controller.Online {
		t.Fatalf("controller = %+v", status.Controller)
	}
	wantMs(t, "controller.lastReadAgeMs", status.Controller.LastReadAgeMs, 30000)
	if status.Probe.Valid || status.Probe.TempC != nil || status.Fan.Valid || status.Fan.Rpm != nil {
		t.Fatalf("offline signals must not be valid: probe %+v fan %+v", status.Probe, status.Fan)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 35.8 {
		t.Fatalf("probe.lastValidTempC = %v, want 35.8", status.Probe.LastValidTempC)
	}
}

func TestControllerOfflineWhenInstanceDisappears(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.present = false
	run(view, clock, 1*time.Second)
	status := view.Status()

	wantFaults(t, status, FaultControllerOffline)
	if status.Controller.Present || status.Controller.LastReadAgeMs != nil {
		t.Fatalf("controller = %+v", status.Controller)
	}
	if status.Fan.Present || status.Fan.ChannelId != nil || status.Probe.Present || status.Probe.ChannelId != nil {
		t.Fatalf("absent channels: probe %+v fan %+v", status.Probe, status.Fan)
	}
	if status.Duty.Known || status.Duty.Percent != nil || status.Duty.AgeMs != nil {
		t.Fatalf("duty = %+v", status.Duty)
	}
}

func TestProbeUnavailableWithFallback(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.tempC = 31.7
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.probeReads = false
	source.probeGone = true
	source.coolingState = "probe_unavailable"
	source.fallbackDuty = 60
	source.duty = 60
	run(view, clock, 3*time.Minute)
	status := view.Status()

	wantFaults(t, status, FaultProbeUnavailable)
	if !status.Cooling.ProbeFault || !status.Cooling.FallbackActive ||
		status.Cooling.FallbackDuty == nil || *status.Cooling.FallbackDuty != 60 {
		t.Fatalf("cooling = %+v", status.Cooling)
	}
	if status.Duty.Source != SourceFallback {
		t.Fatalf("duty.source = %q, want fallback", status.Duty.Source)
	}
	if status.Probe.Valid || !status.Probe.Stale || status.Probe.TempC != nil {
		t.Fatalf("probe = %+v", status.Probe)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 31.7 {
		t.Fatalf("probe.lastValidTempC = %v, want 31.7", status.Probe.LastValidTempC)
	}
	wantMs(t, "probe.ageMs", status.Probe.AgeMs, 180000)
	if !status.Fan.Valid {
		t.Fatalf("fan must stay live: %+v", status.Fan)
	}
}

func TestProbeUnavailableWithoutFallback(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.hasProbe = false // never fitted or never answered
	source.coolingState = "probe_unavailable"
	view := newView(clock, source)
	run(view, clock, 20*time.Second)
	status := view.Status()

	wantFaults(t, status, FaultProbeUnavailable)
	if status.Cooling.FallbackActive || status.Cooling.FallbackDuty != nil {
		t.Fatalf("cooling = %+v", status.Cooling)
	}
	if status.Duty.Source != SourceCurve {
		t.Fatalf("duty.source = %q, want curve", status.Duty.Source)
	}
	if status.Probe.Present || status.Probe.Stale || status.Probe.AgeMs != nil || status.Probe.LastValidTempC != nil {
		t.Fatalf("probe = %+v", status.Probe)
	}
}

func TestFanStallTimer(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.rpm = 0
	run(view, clock, 10*time.Second) // first zero seen at +1 s: 9 s so far
	wantFaults(t, view.Status())

	run(view, clock, 1*time.Second) // 10 s of continuous zero
	status := view.Status()
	wantFaults(t, status, FaultFanStalled)
	if !status.Fan.Valid || status.Fan.Rpm == nil || *status.Fan.Rpm != 0 {
		t.Fatalf("a stall is a valid read of zero: %+v", status.Fan)
	}

	source.rpm = 600
	run(view, clock, 1*time.Second)
	wantFaults(t, view.Status())
}

func TestFanStallTimerRestartsAfterInterruption(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.rpm = 0
	run(view, clock, 8*time.Second)
	source.rpm = 300 // one turning sample breaks the run
	run(view, clock, 1*time.Second)
	source.rpm = 0
	run(view, clock, 10*time.Second)
	wantFaults(t, view.Status())

	run(view, clock, 1*time.Second)
	wantFaults(t, view.Status(), FaultFanStalled)
}

func TestZeroRpmAtZeroDutyIsNormal(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.rpm = 0
	source.duty = 0
	view := newView(clock, source)
	run(view, clock, time.Minute)
	status := view.Status()

	wantFaults(t, status)
	if !status.Fan.Valid || status.Fan.Rpm == nil || *status.Fan.Rpm != 0 {
		t.Fatalf("fan = %+v, want a valid 0 RPM", status.Fan)
	}
	if !status.Duty.Known || status.Duty.Percent == nil || *status.Duty.Percent != 0 {
		t.Fatalf("duty = %+v, want a known 0 %%", status.Duty)
	}
}

func TestZeroRpmWithUnknownDutyIsNotAStall(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.rpm = 0
	source.duty = -1
	source.dutyAt = time.Time{}
	view := newView(clock, source)
	run(view, clock, time.Minute)
	status := view.Status()

	wantFaults(t, status)
	if status.Duty.Known || status.Duty.Percent != nil || status.Duty.AgeMs != nil {
		t.Fatalf("duty = %+v, want unknown with nulls", status.Duty)
	}
}

func TestFanNoSignal(t *testing.T) {
	t.Run("fan channel absent", func(t *testing.T) {
		clock := newFakeClock()
		source := newHealthySource(clock)
		source.hasFan = false
		view := newView(clock, source)
		run(view, clock, 20*time.Second)
		status := view.Status()

		wantFaults(t, status, FaultFanNoSignal)
		if status.Fan.Present || status.Fan.Rpm != nil || status.Fan.AgeMs != nil {
			t.Fatalf("fan = %+v", status.Fan)
		}
		if status.Duty.Source != SourceStartup {
			t.Fatalf("duty.source = %q, want startup", status.Duty.Source)
		}
	})

	t.Run("fan stopped reporting", func(t *testing.T) {
		clock := newFakeClock()
		source := newHealthySource(clock)
		view := newView(clock, source)
		run(view, clock, 20*time.Second)

		source.fanReads = false
		source.fanStale = true
		run(view, clock, 8*time.Second)
		status := view.Status()

		// A stale fan is reported as no signal, not as stale data.
		wantFaults(t, status, FaultFanNoSignal)
		if !status.Fan.Present || status.Fan.Valid || !status.Fan.Stale || status.Fan.Rpm != nil {
			t.Fatalf("fan = %+v", status.Fan)
		}
		wantMs(t, "fan.ageMs", status.Fan.AgeMs, 8000)
	})
}

func TestDataStale(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.manual = true
	source.coolingState = "manual"
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.probeReads = false
	source.probeGone = true
	run(view, clock, 14*time.Second)
	status := view.Status()

	wantFaults(t, status, FaultDataStale)
	if status.Probe.Valid || !status.Probe.Stale || status.Probe.TempC != nil {
		t.Fatalf("probe = %+v", status.Probe)
	}
	wantMs(t, "probe.ageMs", status.Probe.AgeMs, 14000)
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 35.8 {
		t.Fatalf("probe.lastValidTempC = %v, want 35.8", status.Probe.LastValidTempC)
	}
}

func TestFaultOrdering(t *testing.T) {
	tests := []struct {
		name  string
		facts faultFacts
		want  []string
	}{
		{"normal", faultFacts{live: true, fanValid: true}, []string{}},
		{"starting hides everything", faultFacts{starting: true, probeFault: true, anyStale: true}, []string{FaultStarting}},
		{"offline hides signal faults", faultFacts{probeFault: true, fanStalled: true, anyStale: true}, []string{FaultControllerOffline}},
		{"probe then stall", faultFacts{live: true, fanValid: true, probeFault: true, fanStalled: true}, []string{FaultProbeUnavailable, FaultFanStalled}},
		{"probe then no signal", faultFacts{live: true, probeFault: true, anyStale: true}, []string{FaultProbeUnavailable, FaultFanNoSignal}},
		{"stale only when alone", faultFacts{live: true, fanValid: true, anyStale: true}, []string{FaultDataStale}},
		{"stale yields to stall", faultFacts{live: true, fanValid: true, fanStalled: true, anyStale: true}, []string{FaultFanStalled}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := deriveFaults(test.facts)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("faults = %v, want %v", got, test.want)
			}
		})
	}
}

func TestProbeFaultAndStallTogether(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	source.coolingState = "probe_unavailable"
	source.fallbackDuty = 60
	source.duty = 60
	source.rpm = 0
	run(view, clock, 11*time.Second)

	wantFaults(t, view.Status(), FaultProbeUnavailable, FaultFanStalled)
}

func TestModeAndDutySource(t *testing.T) {
	tests := []struct {
		name         string
		manual       bool
		coolingState string
		wantMode     string
		wantSource   string
	}{
		{"curve", false, "ok", ModeAutomatic, SourceCurve},
		{"cooling loop undecided", false, "", ModeAutomatic, SourceStartup},
		{"manual from the cooling state", false, "manual", ModeManual, SourceManual},
		{"manual from the global switch", true, "", ModeManual, SourceManual},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clock := newFakeClock()
			source := newHealthySource(clock)
			source.manual = test.manual
			source.coolingState = test.coolingState
			view := newView(clock, source)
			run(view, clock, 20*time.Second)
			status := view.Status()

			if status.Mode != test.wantMode || status.Duty.Source != test.wantSource {
				t.Fatalf("mode %q source %q, want %q %q", status.Mode, status.Duty.Source, test.wantMode, test.wantSource)
			}
		})
	}
}

func TestUnconfirmedDuty(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.confirmed = false
	view := newView(clock, source)
	run(view, clock, 20*time.Second)
	status := view.Status()

	if !status.Duty.Known || status.Duty.Confirmed {
		t.Fatalf("duty = %+v, want known and unconfirmed", status.Duty)
	}
}

func TestUnknownNumbersAreNullInJSON(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{clock: clock}
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	raw, err := json.Marshal(view.Status())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)

	for _, want := range []string{
		`"faults":["controllerOffline"]`,
		`"controller":{"present":false,"online":false,"lastReadAgeMs":null}`,
		`"probe":{"channelId":null,"label":"","present":false,"valid":false,"stale":false,"tempC":null,"ageMs":null,"lastValidTempC":null}`,
		`"fan":{"channelId":null,"present":false,"valid":false,"stale":false,"rpm":null,"ageMs":null}`,
		`"duty":{"known":false,"percent":null,"confirmed":false,"source":"startup","ageMs":null}`,
		`"cooling":{"probeFault":false,"fallbackActive":false,"fallbackDuty":null,"sensorChannelId":null,"profile":""}`,
		`"history":{"stepMs":5000,"newestAgeMs":null,"tempC":[null,`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("status JSON lacks %s\n%s", want, body)
		}
	}
}

func TestNormalFaultsEncodeAsEmptyArray(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 20*time.Second)

	raw, err := json.Marshal(view.Status())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"faults":[]`) {
		t.Fatalf("faults must encode as [], got %s", raw)
	}
}

func TestGetStatusBeforeInit(t *testing.T) {
	if status := GetStatus(); status != nil {
		t.Fatalf("GetStatus before Init = %+v, want nil", status)
	}
}

// A probe with no reading at all is a fault in every mode: in manual mode the
// cooling loop is not running and would never report it.
func TestProbeNeverSeenIsUnavailable(t *testing.T) {
	tests := []struct {
		name         string
		hasProbe     bool
		manual       bool
		coolingState string
	}{
		{"no channel, manual", false, true, "manual"},
		{"no channel, before the first speed loop pass", false, false, ""},
		{"channel that never read, manual", true, true, "manual"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clock := newFakeClock()
			source := newHealthySource(clock)
			source.hasProbe = test.hasProbe
			source.probeReads = false
			source.manual = test.manual
			source.coolingState = test.coolingState
			view := newView(clock, source)
			run(view, clock, 20*time.Second)
			status := view.Status()

			wantFaults(t, status, FaultProbeUnavailable)
			if status.Cooling.ProbeFault {
				t.Fatalf("cooling.probeFault must stay the cooling loop's own verdict: %+v", status.Cooling)
			}
			if status.Probe.TempC != nil || status.Probe.AgeMs != nil || status.Probe.LastValidTempC != nil {
				t.Fatalf("probe = %+v, want nulls", status.Probe)
			}
		})
	}
}

func wantSensor(t *testing.T, status Status, want int) {
	t.Helper()
	if status.Cooling.SensorChannelId == nil || *status.Cooling.SensorChannelId != want {
		t.Fatalf("cooling.sensorChannelId = %v, want %d", status.Cooling.SensorChannelId, want)
	}
}

// In automatic mode the probe shown is the one the curve reads, not simply
// the lowest probe channel.
func TestProbeIsTheCurveSensorChannel(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	source.sensor = 3 // the second probe; the fake reads 99 degrees there
	view := newView(clock, source)
	run(view, clock, 20*time.Second)
	status := view.Status()

	wantFaults(t, status)
	wantSensor(t, status, 3)
	if status.Probe.ChannelId == nil || *status.Probe.ChannelId != 3 ||
		status.Probe.TempC == nil || *status.Probe.TempC != 99 {
		t.Fatalf("probe = %+v, want channel 3 at 99", status.Probe)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 99 {
		t.Fatalf("probe.lastValidTempC = %v, want 99", status.Probe.LastValidTempC)
	}
	last := status.History.TempC[HistoryBuckets-1]
	if last == nil || *last != 99 {
		t.Fatalf("history must follow the curve's probe, newest = %v", last)
	}
}

// The curve is bound to a probe port with nothing on it while another probe
// reads fine. The healthy probe is not the control input and must not be
// reported as if it were.
func TestCurveBoundToUnfittedProbe(t *testing.T) {
	tests := []struct {
		name   string
		sensor int
	}{
		{"channel does not exist", 5},
		{"channel is a fan", 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clock := newFakeClock()
			source := newHealthySource(clock)
			source.sensor = test.sensor
			source.coolingState = "probe_unavailable"
			source.fallbackDuty = 100
			source.duty = 100
			view := newView(clock, source)
			run(view, clock, 90*time.Second)
			status := view.Status()

			wantFaults(t, status, FaultProbeUnavailable)
			wantSensor(t, status, test.sensor)
			if !status.Cooling.ProbeFault || !status.Cooling.FallbackActive {
				t.Fatalf("cooling = %+v", status.Cooling)
			}
			probe := status.Probe
			if probe.Present || probe.Valid || probe.Stale || probe.ChannelId != nil ||
				probe.TempC != nil || probe.AgeMs != nil || probe.LastValidTempC != nil {
				t.Fatalf("probe = %+v, want an absent probe with nulls", probe)
			}
			for i, value := range status.History.TempC {
				if value != nil {
					t.Fatalf("history bucket %d = %v, want null: the other probe is not the curve's input", i, *value)
				}
			}
			if status.History.NewestAgeMs != nil {
				t.Fatalf("history.newestAgeMs = %d, want null", *status.History.NewestAgeMs)
			}
		})
	}
}

// Without a sensor channel (manual mode, or a curve on another sensor) the
// lowest probe is shown and no sensor channel is reported.
func TestProbeFallsBackToLowestWithoutSensorChannel(t *testing.T) {
	tests := []struct {
		name         string
		manual       bool
		coolingState string
		sensor       int
	}{
		{"manual", true, "manual", 3},
		// The global switch alone decides: a channel still carrying the
		// curve's last state is not being driven by it.
		{"manual switch over a leftover curve state", true, "ok", 3},
		{"curve on another sensor", false, "ok", -1},
		{"before the first speed loop pass", false, "", 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clock := newFakeClock()
			source := newHealthySource(clock)
			source.manual = test.manual
			source.coolingState = test.coolingState
			source.sensor = test.sensor
			view := newView(clock, source)
			run(view, clock, 20*time.Second)
			status := view.Status()

			if status.Cooling.SensorChannelId != nil {
				t.Fatalf("cooling.sensorChannelId = %d, want null", *status.Cooling.SensorChannelId)
			}
			if status.Probe.ChannelId == nil || *status.Probe.ChannelId != 2 {
				t.Fatalf("probe.channelId = %v, want the lowest probe, 2", status.Probe.ChannelId)
			}
		})
	}
}

// Readings of one probe must not be shown as the history or the last valid
// value of another.
func TestHistoryRestartsWhenTheShownProbeChanges(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 60*time.Second) // probe 2 at 35.8

	source.sensor = 3 // the profile now reads the second probe, at 99
	run(view, clock, 1*time.Second)
	status := view.Status()

	set := 0
	for i, value := range status.History.TempC {
		if value == nil {
			continue
		}
		set++
		if *value != 99 {
			t.Fatalf("history bucket %d = %v, a reading of the previous probe", i, *value)
		}
	}
	if set != 1 {
		t.Fatalf("history has %d entries, want only the new probe's first", set)
	}
	if status.Probe.LastValidTempC == nil || *status.Probe.LastValidTempC != 99 {
		t.Fatalf("probe.lastValidTempC = %v, want 99", status.Probe.LastValidTempC)
	}
}

// A controller that drops out of the registry and comes back shows the same
// probe again: the history is kept.
func TestHistoryKeptAcrossMissingController(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 30*time.Second)

	source.present = false
	run(view, clock, 5*time.Second)
	source.present = true
	run(view, clock, 5*time.Second)

	history := view.Status().History.TempC
	if history[HistoryBuckets-8] == nil {
		t.Fatal("readings from before the gap must still be in the history")
	}
}

// Between the moment the curve is bound to another probe and the next sample,
// the previous probe's history and last value must not be shown for the new one.
func TestStatusHidesPreviousProbeUntilSampled(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	view := newView(clock, source)
	run(view, clock, 60*time.Second)

	source.sensor = 5 // nothing fitted there; not sampled yet
	source.coolingState = "probe_unavailable"
	clock.Advance(200 * time.Millisecond)
	status := view.Status()

	if status.Probe.LastValidTempC != nil {
		t.Fatalf("probe.lastValidTempC = %v, a reading of the previous probe", *status.Probe.LastValidTempC)
	}
	for i, value := range status.History.TempC {
		if value != nil {
			t.Fatalf("history bucket %d = %v, a reading of the previous probe", i, *value)
		}
	}
	if status.History.NewestAgeMs != nil {
		t.Fatalf("history.newestAgeMs = %d, want null", *status.History.NewestAgeMs)
	}
}

// blockingSource wraps a fake source. While blocked, a call does not return
// until release is closed, like a driver call stuck behind the device
// registry's mutex.
type blockingSource struct {
	inner   *fakeSource
	mu      sync.Mutex
	blocked bool
	calls   int
	entered chan struct{}
	release chan struct{}
}

func newBlockingSource(inner *fakeSource) *blockingSource {
	return &blockingSource{inner: inner}
}

func (b *blockingSource) block() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blocked = true
	b.entered = make(chan struct{}, 16)
	b.release = make(chan struct{})
}

func (b *blockingSource) unblock() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blocked = false
	close(b.release)
}

func (b *blockingSource) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func (b *blockingSource) Input() Input {
	b.mu.Lock()
	b.calls++
	blocked, entered, release := b.blocked, b.entered, b.release
	b.mu.Unlock()
	if blocked {
		entered <- struct{}{}
		<-release
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inner.Input()
}

// A device call that holds the registry for seconds must not make the status
// endpoint hang: the kiosk would report the whole service as unreachable
// while cooling is fine.
func TestStatusFallsBackToLastSampleWhenSourceBlocks(t *testing.T) {
	clock := newFakeClock()
	inner := newHealthySource(clock)
	source := newBlockingSource(inner)
	view := New(clock.Now, source.Input)
	view.SetFreshWait(waitNotAtAll)
	run(view, clock, 20*time.Second)

	source.block()
	clock.Advance(3 * time.Second)
	status := view.Status() // must return although the source does not
	<-source.entered

	wantFaults(t, status)
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 1240 || status.Probe.TempC == nil || *status.Probe.TempC != 35.8 {
		t.Fatalf("fan %+v probe %+v, want the last sampled values", status.Fan, status.Probe)
	}
	// Old values carry their true age, so the page dims them in time.
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 3000)
	wantMs(t, "probe.ageMs", status.Probe.AgeMs, 3000)
	wantMs(t, "controller.lastReadAgeMs", status.Controller.LastReadAgeMs, 3000)
	wantMs(t, "duty.ageMs", status.Duty.AgeMs, 23000)

	clock.Advance(9 * time.Second)
	status = view.Status()
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 12000)
	if status.ServiceUptimeMs != 32000 {
		t.Fatalf("serviceUptimeMs = %d, want 32000", status.ServiceUptimeMs)
	}

	source.unblock()
}

// However many status requests arrive while the source is stuck, only one
// call waits on it.
func TestStatusKeepsOneSourceCallInFlight(t *testing.T) {
	clock := newFakeClock()
	source := newBlockingSource(newHealthySource(clock))
	view := New(clock.Now, source.Input)
	view.SetFreshWait(waitNotAtAll)
	run(view, clock, 20*time.Second)
	before := source.callCount()

	source.block()
	view.Status()
	<-source.entered
	for i := 0; i < 50; i++ {
		view.Status()
	}
	if got := source.callCount() - before; got != 1 {
		t.Fatalf("%d source calls in flight, want 1", got)
	}

	// Once the source answers again, so does the status, freshly.
	source.unblock()
	source.mu.Lock()
	source.inner.rpm = 900
	source.mu.Unlock()
	view.SetFreshWait(waitForever)
	var status Status
	for i := 0; i < 2; i++ { // the first call may still join the released one
		status = view.Status()
	}
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 900 {
		t.Fatalf("fan = %+v, want a fresh reading after the source came back", status.Fan)
	}
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 0)
}

// Without any sample yet and a stuck source there is nothing to show, and
// that must not hang either.
func TestStatusBeforeFirstSampleWithBlockedSource(t *testing.T) {
	clock := newFakeClock()
	source := newBlockingSource(newHealthySource(clock))
	view := New(clock.Now, source.Input)
	view.SetFreshWait(waitNotAtAll)

	source.block()
	status := view.Status()
	<-source.entered
	wantFaults(t, status, FaultStarting)
	if status.Fan.Rpm != nil || status.Probe.TempC != nil {
		t.Fatalf("fan %+v probe %+v, want nulls", status.Fan, status.Probe)
	}
	source.unblock()
}

// While the source does not answer, the stall timer stands still: ten
// seconds without news are not ten seconds of a fan at zero.
func TestFanStallTimerStopsWhileSourceBlocks(t *testing.T) {
	clock := newFakeClock()
	inner := newHealthySource(clock)
	source := newBlockingSource(inner)
	view := New(clock.Now, source.Input)
	view.SetFreshWait(waitNotAtAll)
	run(view, clock, 20*time.Second)

	inner.rpm = 0
	run(view, clock, 4*time.Second)

	source.block()
	clock.Advance(20 * time.Second)
	status := view.Status()
	<-source.entered
	wantFaults(t, status)
	wantMs(t, "fan.ageMs", status.Fan.AgeMs, 20000)
	source.unblock()
}
