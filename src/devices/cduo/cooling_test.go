package cduo

import (
	"OpenLinkHub/src/temperatures"
	"math"
	"testing"
	"time"
)

// coolingTestStart is an arbitrary fixed instant; every test time is an offset from it.
var coolingTestStart = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

func coolingAt(seconds int) time.Time {
	return coolingTestStart.Add(time.Duration(seconds) * time.Second)
}

// coolingTestTick is the speed loop period in seconds.
const coolingTestTick = 3

func coolingGraphProfile() *temperatures.TemperatureProfileData {
	return &temperatures.TemperatureProfileData{
		Sensor: temperatures.SensorTypeTemperatureProbe,
		Points: map[uint8][]temperatures.Point{
			0: {{X: 0, Y: 50}, {X: 60, Y: 100}},
			1: {{X: 0, Y: 30}, {X: 32, Y: 30}, {X: 36, Y: 40}, {X: 40, Y: 55}, {X: 44, Y: 75}, {X: 48, Y: 100}},
		},
	}
}

func coolingStepProfile() *temperatures.TemperatureProfileData {
	return &temperatures.TemperatureProfileData{
		Sensor: temperatures.SensorTypeTemperatureProbe,
		Profiles: []temperatures.TemperatureProfile{
			{Id: 1, Min: 0, Max: 20, Fans: 30, Pump: 50},
			{Id: 2, Min: 20, Max: 40, Fans: 45, Pump: 60},
			{Id: 3, Min: 40, Max: 60, Fans: 80, Pump: 90},
		},
	}
}

// coolingHotGraphProfile is a curve that keeps rising past the 50 degrees the
// speed loop assumes without a reading: 40 % there, 100 % at 70 degrees.
func coolingHotGraphProfile() *temperatures.TemperatureProfileData {
	return &temperatures.TemperatureProfileData{
		Sensor: temperatures.SensorTypeTemperatureProbe,
		Points: map[uint8][]temperatures.Point{
			0: {{X: 0, Y: 50}, {X: 50, Y: 60}, {X: 70, Y: 100}},
			1: {{X: 0, Y: 30}, {X: 50, Y: 40}, {X: 70, Y: 100}},
		},
	}
}

// coolingHotStepProfile is the step counterpart: 40 % at 50 degrees, 100 % above 60.
func coolingHotStepProfile() *temperatures.TemperatureProfileData {
	return &temperatures.TemperatureProfileData{
		Sensor: temperatures.SensorTypeTemperatureProbe,
		Profiles: []temperatures.TemperatureProfile{
			{Id: 1, Min: 0, Max: 45, Fans: 30, Pump: 50},
			{Id: 2, Min: 45, Max: 60, Fans: 40, Pump: 60},
			{Id: 3, Min: 60, Max: 90, Fans: 100, Pump: 100},
		},
	}
}

// coolingLoop drives one channel the way the speed loop does: one decision and
// at most one write attempt per tick, wrote() after a confirmed write and
// failed() after one that was not.
type coolingLoop struct {
	channel  coolingChannel
	profile  *temperatures.TemperatureProfileData
	graph    bool
	pump     bool
	prev     byte
	failNext bool
	attempts []byte
	writes   []byte
}

func newCoolingLoop(profile *temperatures.TemperatureProfileData, graph bool) *coolingLoop {
	return &coolingLoop{profile: profile, graph: graph, prev: byte(defaultSpeedValue)}
}

func (l *coolingLoop) tick(now time.Time, temp float32, valid bool) coolingDecision {
	decision := l.channel.decide(now, l.profile, l.graph, l.pump, temp, valid, l.prev)
	if !decision.fallback {
		l.prev = decision.duty
	}
	if decision.write {
		l.attempts = append(l.attempts, decision.duty)
		if l.failNext {
			l.failNext = false
			l.channel.failed()
		} else {
			l.writes = append(l.writes, decision.duty)
			l.channel.wrote(decision.duty, now)
		}
	}
	return decision
}

func coolingDutyChanges(writes []byte) int {
	changes := 0
	for i := 1; i < len(writes); i++ {
		if writes[i] != writes[i-1] {
			changes++
		}
	}
	return changes
}

// Characterisation: the duty the speed loop computed for graph profiles before
// the cooling core existed.
func TestCoolingCurveDuty_GraphMatchesLegacyLoop(t *testing.T) {
	tests := []struct {
		name    string
		points  map[uint8][]temperatures.Point
		zeroRpm bool
		pump    bool
		temp    float32
		want    byte
	}{
		{name: "below first point clamps", points: coolingGraphProfile().Points, temp: -5, want: 30},
		{name: "flat segment", points: coolingGraphProfile().Points, temp: 20, want: 30},
		{name: "interpolated", points: coolingGraphProfile().Points, temp: 34, want: 35},
		{name: "half rounds away from zero", points: coolingGraphProfile().Points, temp: 38, want: 48},
		{name: "on a point", points: coolingGraphProfile().Points, temp: 44, want: 75},
		{name: "above last point clamps", points: coolingGraphProfile().Points, temp: 70, want: 100},
		{name: "fans below 20 floored", points: map[uint8][]temperatures.Point{1: {{X: 0, Y: 10}, {X: 60, Y: 10}}}, temp: 30, want: 20},
		{name: "fans below 20 kept with zero rpm", points: map[uint8][]temperatures.Point{1: {{X: 0, Y: 10}, {X: 60, Y: 10}}}, zeroRpm: true, temp: 30, want: 10},
		{name: "fans zero kept with zero rpm", points: map[uint8][]temperatures.Point{1: {{X: 0, Y: 0}, {X: 60, Y: 0}}}, zeroRpm: true, temp: 30, want: 0},
		{name: "fans above 100 capped", points: map[uint8][]temperatures.Point{1: {{X: 0, Y: 120}, {X: 60, Y: 120}}}, temp: 30, want: 100},
		{name: "no fan points floors at 20", points: nil, temp: 30, want: 20},
		{name: "pump interpolated", points: coolingGraphProfile().Points, pump: true, temp: 30, want: 75},
		{name: "pump below 50 raised to 70", points: map[uint8][]temperatures.Point{0: {{X: 0, Y: 40}, {X: 60, Y: 40}}}, pump: true, temp: 30, want: 70},
		{name: "pump above 100 capped", points: map[uint8][]temperatures.Point{0: {{X: 0, Y: 130}, {X: 60, Y: 130}}}, pump: true, temp: 30, want: 100},
		{name: "no pump points gives 70", points: nil, pump: true, temp: 30, want: 70},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			profile := &temperatures.TemperatureProfileData{Points: tt.points, ZeroRpm: tt.zeroRpm}
			if got, _ := curveDuty(profile, true, tt.pump, tt.temp, 50); got != tt.want {
				t.Fatalf("curveDuty(graph, pump=%v, temp=%v) = %d, want %d", tt.pump, tt.temp, got, tt.want)
			}
		})
	}
}

// Characterisation: the duty the speed loop computed for step profiles before
// the cooling core existed.
func TestCoolingCurveDuty_StepMatchesLegacyLoop(t *testing.T) {
	overlapping := []temperatures.TemperatureProfile{
		{Id: 1, Min: 0, Max: 50, Fans: 30, Pump: 50},
		{Id: 2, Min: 30, Max: 60, Fans: 70, Pump: 80},
	}
	tests := []struct {
		name    string
		steps   []temperatures.TemperatureProfile
		zeroRpm bool
		pump    bool
		temp    float32
		want    byte
	}{
		{name: "inside first step", steps: coolingStepProfile().Profiles, temp: 10, want: 30},
		{name: "upper bound is inclusive", steps: coolingStepProfile().Profiles, temp: 20, want: 30},
		{name: "next step starts above min plus 0.1", steps: coolingStepProfile().Profiles, temp: 20.2, want: 45},
		{name: "last step", steps: coolingStepProfile().Profiles, temp: 60, want: 80},
		{name: "fans below 20 floored", steps: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 10, Pump: 50}}, temp: 30, want: 20},
		{name: "fans below 20 kept with zero rpm", steps: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 10, Pump: 50}}, zeroRpm: true, temp: 30, want: 10},
		// Step mode never capped fans at 100; only the graph path does.
		{name: "fans above 100 not capped", steps: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 120, Pump: 50}}, temp: 30, want: 120},
		{name: "pump step", steps: coolingStepProfile().Profiles, pump: true, temp: 30, want: 60},
		{name: "pump below 50 raised to 50", steps: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 30, Pump: 30}}, pump: true, temp: 30, want: 50},
		{name: "pump above 100 capped", steps: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 30, Pump: 130}}, pump: true, temp: 30, want: 100},
		{name: "overlapping steps last match wins", steps: overlapping, temp: 40, want: 70},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			profile := &temperatures.TemperatureProfileData{Profiles: tt.steps, ZeroRpm: tt.zeroRpm}
			if got, _ := curveDuty(profile, false, tt.pump, tt.temp, 50); got != tt.want {
				t.Fatalf("curveDuty(step, pump=%v, temp=%v) = %d, want %d", tt.pump, tt.temp, got, tt.want)
			}
		})
	}
}

func TestCoolingCurveDuty_StepDoesNotModifyProfile(t *testing.T) {
	profile := &temperatures.TemperatureProfileData{
		Profiles: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 100, Fans: 10, Pump: 30}},
	}
	if got, _ := curveDuty(profile, false, false, 30, 50); got != 20 {
		t.Fatalf("curveDuty = %d, want 20", got)
	}
	if profile.Profiles[0].Fans != 10 || profile.Profiles[0].Pump != 30 {
		t.Fatalf("profile step was modified: %+v", profile.Profiles[0])
	}
}

func TestCoolingStepMode_OutOfRangeHoldsPrevious(t *testing.T) {
	profile := coolingStepProfile()
	for _, temp := range []float32{-1, 0, 20.05, 60.5, 150} {
		if got, matched := curveDuty(profile, false, false, temp, 37); got != 37 || matched {
			t.Fatalf("curveDuty(step, temp=%v) = %d matched %v, want previous duty 37 unmatched", temp, got, matched)
		}
	}
	if got, matched := curveDuty(&temperatures.TemperatureProfileData{}, false, false, 30, 37); got != 37 || matched {
		t.Fatalf("curveDuty with no steps = %d matched %v, want previous duty 37 unmatched", got, matched)
	}
	if _, matched := curveDuty(profile, false, false, 30, 37); !matched {
		t.Fatal("curveDuty inside a step reported no match")
	}
	if _, matched := curveDuty(coolingGraphProfile(), true, false, 150, 37); !matched {
		t.Fatal("curveDuty on a graph reported no match")
	}

	// Before any step matched nothing is written: the device keeps its duty.
	loop := newCoolingLoop(profile, false)
	decision := loop.tick(coolingAt(0), 75, true)
	if decision.duty != byte(defaultSpeedValue) || decision.write {
		t.Fatalf("first out-of-range tick = %+v, want the default duty reported without a write", decision)
	}
	decision = loop.tick(coolingAt(3), 30, true)
	if decision.duty != 45 {
		t.Fatalf("in-range tick duty = %d, want 45", decision.duty)
	}
	decision = loop.tick(coolingAt(6), 75, true)
	if decision.duty != 45 || decision.write {
		t.Fatalf("out-of-range tick = %+v, want previous duty 45 held without a write", decision)
	}
}

func TestCoolingHysteresis_RiseIsImmediate(t *testing.T) {
	if got := applyHysteresis(30, 35, 2); got != 35 {
		t.Fatalf("applyHysteresis(30, 35, 2) = %v, want 35", got)
	}

	channel := coolingChannel{}
	channel.resolve(coolingAt(0), 30, true, 2)
	eff, fault := channel.resolve(coolingAt(3), 41.5, true, 2)
	if eff != 41.5 || fault {
		t.Fatalf("resolve after rise = (%v, %v), want (41.5, false)", eff, fault)
	}
}

func TestCoolingHysteresis_FallHeldInsideBand(t *testing.T) {
	tests := []struct {
		name string
		eff  float32
		temp float32
		h    float32
		want float32
	}{
		{name: "small fall is ignored", eff: 40, temp: 39, h: 2, want: 40},
		{name: "fall of exactly the band is ignored", eff: 40, temp: 38, h: 2, want: 40},
		{name: "larger fall trails by the band", eff: 40, temp: 35, h: 2, want: 37},
		{name: "unchanged", eff: 40, temp: 40, h: 2, want: 40},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := applyHysteresis(tt.eff, tt.temp, tt.h); got != tt.want {
				t.Fatalf("applyHysteresis(%v, %v, %v) = %v, want %v", tt.eff, tt.temp, tt.h, got, tt.want)
			}
		})
	}
}

func TestCoolingHysteresis_SeedsFromFirstValidSample(t *testing.T) {
	channel := coolingChannel{}
	eff, fault := channel.resolve(coolingAt(0), 31.7, true, 2)
	if eff != 31.7 || fault {
		t.Fatalf("first resolve = (%v, %v), want (31.7, false)", eff, fault)
	}
}

func TestCoolingHysteresis_NoHuntingAroundThreshold(t *testing.T) {
	run := func(hysteresis float32) (changes int, last coolingDecision) {
		profile := coolingStepProfile()
		profile.Hysteresis = hysteresis
		loop := newCoolingLoop(profile, false)
		for i := 0; i < 20; i++ {
			temp := float32(39.9)
			if i%2 == 1 {
				temp = 40.2
			}
			last = loop.tick(coolingAt(i*coolingTestTick), temp, true)
		}
		return coolingDutyChanges(loop.writes), last
	}

	changes, last := run(2)
	if changes != 1 {
		t.Fatalf("with hysteresis the duty changed %d times, want 1 (the first rise)", changes)
	}
	if last.duty != 80 || last.temp != 40.2 {
		t.Fatalf("last decision = %+v, want duty 80 at effective 40.2", last)
	}

	// Without hysteresis the same input flips the duty on every tick.
	changes, _ = run(0)
	if changes != 19 {
		t.Fatalf("without hysteresis the duty changed %d times, want 19", changes)
	}
}

func TestCoolingHysteresis_ZeroIsPassThrough(t *testing.T) {
	for _, h := range []float32{0, -1} {
		for _, temp := range []float32{20, 39.9, 40.1, 55} {
			if got := applyHysteresis(45, temp, h); got != temp {
				t.Fatalf("applyHysteresis(45, %v, %v) = %v, want %v", temp, h, got, temp)
			}
		}
	}
}

func TestCoolingStepMode_HysteresisAcrossBoundary(t *testing.T) {
	profile := coolingStepProfile()
	profile.Hysteresis = 2
	loop := newCoolingLoop(profile, false)

	steps := []struct {
		temp float32
		want byte
	}{
		{temp: 39, want: 45},   // below the 40 boundary
		{temp: 41, want: 80},   // rising crosses at once
		{temp: 39.5, want: 80}, // falling back inside the band holds the upper step
		{temp: 38.5, want: 80}, // effective 40.5, still the upper step
		{temp: 37.9, want: 45}, // effective 39.9, drops to the lower step
		{temp: 39.5, want: 45}, // effective 39.9, stays there
	}
	for i, step := range steps {
		decision := loop.tick(coolingAt(i*coolingTestTick), step.temp, true)
		if decision.duty != step.want {
			t.Fatalf("tick %d temp %v: duty = %d, want %d (effective %v)", i, step.temp, decision.duty, step.want, decision.temp)
		}
	}
}

func TestCoolingSampleValid(t *testing.T) {
	now := coolingAt(100)
	maxAge := 5 * time.Second
	tests := []struct {
		name        string
		lastValid   time.Time
		temp        float32
		hasFallback bool
		want        bool
	}{
		{name: "fresh and plausible", lastValid: coolingAt(99), temp: 31.7, hasFallback: true, want: true},
		{name: "exactly at the stale interval", lastValid: coolingAt(95), temp: 31.7, hasFallback: true, want: true},
		{name: "stale", lastValid: coolingAt(94), temp: 31.7, hasFallback: true, want: false},
		{name: "never read", lastValid: time.Time{}, temp: 31.7, hasFallback: true, want: false},
		{name: "zero temperature", lastValid: coolingAt(99), temp: 0, hasFallback: true, want: false},
		{name: "negative temperature", lastValid: coolingAt(99), temp: -3, hasFallback: true, want: false},
		{name: "implausibly hot", lastValid: coolingAt(99), temp: 100, hasFallback: true, want: false},
		{name: "hot without a fallback speed", lastValid: coolingAt(99), temp: 100, want: true},
		{name: "stale without a fallback speed", lastValid: coolingAt(94), temp: 31.7, want: false},
		{name: "zero without a fallback speed", lastValid: coolingAt(99), temp: 0, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := coolingSampleValid(now, tt.lastValid, tt.temp, maxAge, tt.hasFallback); got != tt.want {
				t.Fatalf("coolingSampleValid = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoolingProbeInvalid_FallbackDutyAndState(t *testing.T) {
	profile := coolingHotGraphProfile()
	profile.Hysteresis = 2
	profile.FallbackFans = 90
	loop := newCoolingLoop(profile, true)

	decision := loop.tick(coolingAt(0), 34, true)
	if decision.state != coolingStateOk || decision.fallback || decision.duty != 37 || decision.temp != 34 {
		t.Fatalf("healthy tick = %+v, want ok at duty 37", decision)
	}

	// Entry is immediate: the very next tick without a valid sample is a fault.
	decision = loop.tick(coolingAt(3), 0, false)
	if decision.state != coolingStateProbeUnavailable || !decision.fallback {
		t.Fatalf("fault tick state = %+v, want probe_unavailable fallback", decision)
	}
	if decision.duty != 90 || !decision.write {
		t.Fatalf("fault tick = %+v, want fallback duty 90 written", decision)
	}
	if decision.temp != 0 {
		t.Fatalf("fault tick effective temperature = %v, want 0", decision.temp)
	}
}

func TestCoolingFallbackDuty_Bounds(t *testing.T) {
	tests := []struct {
		name     string
		fallback uint16
		pump     bool
		want     byte
	}{
		{name: "in range", fallback: 70, want: 70},
		{name: "hand-edited value below 20 floored", fallback: 5, want: 20},
		{name: "hand-edited value above 100 capped", fallback: 300, want: 100},
		{name: "pump channel floored at 50", fallback: 30, pump: true, want: 50},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Flat at the floors, so only the bounds of the fallback show
			profile := &temperatures.TemperatureProfileData{
				Points: map[uint8][]temperatures.Point{
					0: {{X: 0, Y: 50}, {X: 100, Y: 50}},
					1: {{X: 0, Y: 20}, {X: 100, Y: 20}},
				},
			}
			profile.FallbackFans = tt.fallback
			if got, _ := coolingFallbackDuty(profile, true, tt.pump, 50); got != tt.want {
				t.Fatalf("coolingFallbackDuty(%d, pump=%v) = %d, want %d", tt.fallback, tt.pump, got, tt.want)
			}
		})
	}
}

func TestCoolingProbeFlapping_HoldsStateAndNeverDropsBelowCurve(t *testing.T) {
	profile := coolingHotGraphProfile()
	profile.FallbackFans = 40
	loop := newCoolingLoop(profile, true)

	// Starts invalid, then alternates valid and invalid; no valid run reaches
	// 15 s, so the state never clears. A cool reading stays on the fallback
	// duty without another write.
	for i := 0; i < 9; i++ {
		valid := i%2 == 1
		temp := float32(0)
		if valid {
			temp = 33
		}
		decision := loop.tick(coolingAt(i*coolingTestTick), temp, valid)
		if decision.state != coolingStateProbeUnavailable || !decision.fallback || decision.duty != 40 {
			t.Fatalf("cool tick %d = %+v, want probe_unavailable at duty 40", i, decision)
		}
	}
	if len(loop.writes) != 1 || loop.writes[0] != 40 {
		t.Fatalf("writes = %v, want a single write of 40", loop.writes)
	}

	// The same dropouts with a hot probe: every valid sample gets the curve
	// duty, every gap the fallback duty, and the state still does not clear.
	for i := 9; i < 18; i++ {
		valid := i%2 == 1
		temp := float32(0)
		want := byte(40)
		if valid {
			temp = 70
			want = 100
		}
		decision := loop.tick(coolingAt(i*coolingTestTick), temp, valid)
		if decision.state != coolingStateProbeUnavailable || decision.duty != want {
			t.Fatalf("hot tick %d = %+v, want probe_unavailable at duty %d", i, decision, want)
		}
	}
}

func TestCoolingRecoveryHold_NeverBelowCurve(t *testing.T) {
	profile := coolingHotGraphProfile()
	profile.FallbackFans = 40
	loop := newCoolingLoop(profile, true)

	if decision := loop.tick(coolingAt(0), 70, true); decision.duty != 100 || decision.state != coolingStateOk {
		t.Fatalf("hot tick = %+v, want ok at duty 100", decision)
	}
	if decision := loop.tick(coolingAt(3), 0, false); decision.duty != 40 || decision.state != coolingStateProbeUnavailable {
		t.Fatalf("gap tick = %+v, want probe_unavailable at duty 40", decision)
	}

	// The probe is back and still hot: the hold must not keep the fan at 40 %
	for _, second := range []int{6, 9, 12, 15, 18} {
		decision := loop.tick(coolingAt(second), 70, true)
		if decision.duty != 100 {
			t.Fatalf("t=%ds duty = %d with the probe valid at 70 degrees, want 100", second, decision.duty)
		}
		if decision.state != coolingStateProbeUnavailable || !decision.fallback {
			t.Fatalf("t=%ds = %+v, want the fault still reported during the hold", second, decision)
		}
	}

	decision := loop.tick(coolingAt(21), 70, true)
	if decision.duty != 100 || decision.state != coolingStateOk || decision.fallback {
		t.Fatalf("t=21s = %+v, want ok at duty 100", decision)
	}
}

func TestCoolingRecoveryHold_StepProfileNeverBelowCurve(t *testing.T) {
	profile := coolingHotStepProfile()
	profile.FallbackFans = 40
	loop := newCoolingLoop(profile, false)

	loop.tick(coolingAt(0), 70, true)
	loop.tick(coolingAt(3), 0, false)
	if decision := loop.tick(coolingAt(6), 70, true); decision.duty != 100 || decision.state != coolingStateProbeUnavailable {
		t.Fatalf("hold tick = %+v, want probe_unavailable at duty 100", decision)
	}
	// A temperature outside every step leaves the fallback duty in place
	if decision := loop.tick(coolingAt(9), 95, true); decision.duty != 40 {
		t.Fatalf("hold tick outside the steps: duty = %d, want the fallback duty 40", decision.duty)
	}
}

func TestCoolingNoFallback_RecoversOnFirstValidSample(t *testing.T) {
	loop := newCoolingLoop(coolingHotGraphProfile(), true)

	loop.tick(coolingAt(0), 70, true)
	decision := loop.tick(coolingAt(3), 0, false)
	if decision.duty != 40 || decision.state != coolingStateProbeUnavailable || !decision.fallback {
		t.Fatalf("gap tick = %+v, want probe_unavailable at the duty for 50 degrees (40)", decision)
	}

	decision = loop.tick(coolingAt(6), 70, true)
	if decision.duty != 100 || decision.state != coolingStateOk || decision.fallback {
		t.Fatalf("first valid tick = %+v, want ok at duty 100 with no hold", decision)
	}
}

func TestCoolingProbeRecovery_Needs15sValid(t *testing.T) {
	profile := coolingGraphProfile()
	profile.FallbackFans = 100
	loop := newCoolingLoop(profile, true)

	loop.tick(coolingAt(0), 0, false)

	// Valid from t=3 but interrupted at t=12: the window restarts at t=15.
	for _, second := range []int{3, 6, 9} {
		if decision := loop.tick(coolingAt(second), 34, true); decision.state != coolingStateProbeUnavailable {
			t.Fatalf("t=%ds state = %q, want probe_unavailable", second, decision.state)
		}
	}
	loop.tick(coolingAt(12), 0, false)
	for _, second := range []int{15, 18, 21, 24, 27} {
		decision := loop.tick(coolingAt(second), 34, true)
		if decision.state != coolingStateProbeUnavailable || decision.duty != 100 {
			t.Fatalf("t=%ds = %+v, want still in fallback at duty 100", second, decision)
		}
	}

	// 15 s of continuously valid samples since t=15.
	decision := loop.tick(coolingAt(30), 34, true)
	if decision.state != coolingStateOk || decision.fallback || decision.duty != 35 || decision.temp != 34 {
		t.Fatalf("t=30s = %+v, want ok at duty 35", decision)
	}
}

func TestCoolingProbeRecovery_HysteresisReseedsAfterFault(t *testing.T) {
	channel := coolingChannel{}
	channel.resolve(coolingAt(0), 45, true, 5)
	channel.resolve(coolingAt(3), 0, false, 5)
	channel.resolve(coolingAt(6), 30, true, 5)
	eff, fault := channel.resolve(coolingAt(21), 30, true, 5)
	if fault || eff != 30 {
		t.Fatalf("resolve after recovery = (%v, %v), want (30, false) seeded from the new sample", eff, fault)
	}
}

func TestCoolingRestartMidFault_FirstTickIsFallback(t *testing.T) {
	profile := coolingHotGraphProfile()
	profile.FallbackFans = 85
	loop := newCoolingLoop(profile, true)

	decision := loop.tick(coolingAt(0), 0, false)
	if decision.state != coolingStateProbeUnavailable || decision.duty != 85 || !decision.write {
		t.Fatalf("first tick = %+v, want fallback duty 85 written", decision)
	}
}

func TestCoolingFallbackZero_LegacyAssume50(t *testing.T) {
	graph := coolingGraphProfile()
	loop := newCoolingLoop(graph, true)
	decision := loop.tick(coolingAt(0), 0, false)
	// The fan curve at 50 degrees is its top point.
	if decision.duty != 100 || decision.state != coolingStateProbeUnavailable || !decision.fallback {
		t.Fatalf("graph legacy fallback = %+v, want the curve duty at 50 degrees (100)", decision)
	}

	step := coolingStepProfile()
	loop = newCoolingLoop(step, false)
	decision = loop.tick(coolingAt(0), 0, false)
	if decision.duty != 80 {
		t.Fatalf("step legacy fallback duty = %d, want the 40-60 step (80)", decision.duty)
	}

	if got, _ := coolingFallbackDuty(graph, true, true, 50); got != 92 {
		t.Fatalf("pump legacy fallback duty = %d, want the pump curve at 50 degrees (92)", got)
	}
}

func TestCoolingResend_AfterIntervalWhenUnchanged(t *testing.T) {
	loop := newCoolingLoop(coolingGraphProfile(), true)
	for second := 0; second <= 60; second += coolingTestTick {
		loop.tick(coolingAt(second), 34, true)
	}
	if len(loop.writes) != 3 {
		t.Fatalf("writes over 60 s = %v, want 3 (t=0, t=30, t=60)", loop.writes)
	}
	for _, duty := range loop.writes {
		if duty != 35 {
			t.Fatalf("writes = %v, want every write to be 35", loop.writes)
		}
	}
}

func TestCoolingResend_NotBeforeInterval(t *testing.T) {
	channel := coolingChannel{}
	if !channel.shouldWrite(40, coolingAt(0)) {
		t.Fatal("a channel that was never written must write")
	}
	channel.wrote(40, coolingAt(0))
	for _, second := range []int{3, 15, 27, 29} {
		if channel.shouldWrite(40, coolingAt(second)) {
			t.Fatalf("unchanged duty re-sent after %d s, want no write before 30 s", second)
		}
	}
	if !channel.shouldWrite(40, coolingAt(30)) {
		t.Fatal("unchanged duty not re-sent at 30 s")
	}
	if !channel.shouldWrite(41, coolingAt(3)) {
		t.Fatal("a changed duty must be written at once")
	}
}

func TestCoolingWriteFailure_RetriedNextTickOnly(t *testing.T) {
	loop := newCoolingLoop(coolingGraphProfile(), true)
	loop.tick(coolingAt(0), 34, true)

	// The duty changes and the write fails: exactly one attempt in that tick.
	loop.failNext = true
	loop.tick(coolingAt(3), 44, true)
	if len(loop.attempts) != 2 || len(loop.writes) != 1 {
		t.Fatalf("after failed write: attempts %v writes %v, want 2 attempts and 1 confirmed", loop.attempts, loop.writes)
	}

	// The next tick retries once and succeeds; the tick after that is quiet.
	loop.tick(coolingAt(6), 44, true)
	if len(loop.attempts) != 3 || len(loop.writes) != 2 || loop.writes[1] != 75 {
		t.Fatalf("after retry: attempts %v writes %v, want the retry confirmed at 75", loop.attempts, loop.writes)
	}
	loop.tick(coolingAt(9), 44, true)
	if len(loop.attempts) != 3 {
		t.Fatalf("attempts after a confirmed retry = %v, want no further attempt", loop.attempts)
	}

	// A failed periodic re-send of an unchanged duty is retried on the next tick too.
	loop.failNext = true
	loop.tick(coolingAt(36), 44, true)
	loop.tick(coolingAt(39), 44, true)
	loop.tick(coolingAt(42), 44, true)
	if len(loop.attempts) != 5 || len(loop.writes) != 3 {
		t.Fatalf("after failed re-send: attempts %v writes %v, want 5 attempts and 3 confirmed", loop.attempts, loop.writes)
	}
}

func TestCoolingWriteFailure_RevertToConfirmedDutyIsStillWritten(t *testing.T) {
	loop := newCoolingLoop(coolingHotGraphProfile(), true)
	loop.tick(coolingAt(0), 70, true)
	if len(loop.writes) != 1 || loop.writes[0] != 100 {
		t.Fatalf("writes = %v, want 100 confirmed", loop.writes)
	}

	// 40 % is sent and the acknowledgement is lost: the hub may be at either duty
	loop.failNext = true
	loop.tick(coolingAt(3), 50, true)
	if len(loop.attempts) != 2 || loop.attempts[1] != 40 || len(loop.writes) != 1 {
		t.Fatalf("after the failed write: attempts %v writes %v, want a failed attempt at 40", loop.attempts, loop.writes)
	}

	// Back to the last confirmed duty: it has to be sent, not assumed
	decision := loop.tick(coolingAt(6), 70, true)
	if !decision.write || len(loop.writes) != 2 || loop.writes[1] != 100 {
		t.Fatalf("after reverting: decision %+v writes %v, want 100 written again", decision, loop.writes)
	}

	// Confirmed again: quiet until the re-send interval
	if decision = loop.tick(coolingAt(9), 70, true); decision.write {
		t.Fatalf("tick after the confirmed write = %+v, want no write", decision)
	}
}

func TestCoolingWriteFailure_RetriedWhenNoStepMatchesAfterwards(t *testing.T) {
	loop := newCoolingLoop(coolingHotStepProfile(), false)
	loop.tick(coolingAt(0), 50, true)

	loop.failNext = true
	loop.tick(coolingAt(3), 70, true)
	if len(loop.attempts) != 2 || len(loop.writes) != 1 {
		t.Fatalf("after the failed write: attempts %v writes %v, want a failed attempt at 100", loop.attempts, loop.writes)
	}

	// Outside every step the held duty is the one that failed: it is retried
	decision := loop.tick(coolingAt(6), 95, true)
	if decision.duty != 100 || !decision.write || len(loop.writes) != 2 {
		t.Fatalf("out-of-range tick after a failed write = %+v writes %v, want 100 retried", decision, loop.writes)
	}
}

func TestCoolingHysteresis_NotANumberDoesNotStick(t *testing.T) {
	nan := float32(math.NaN())

	// A sensor that returned no number once must not freeze the channel
	if got := applyHysteresis(nan, 45, 2); got != 45 {
		t.Fatalf("applyHysteresis(NaN, 45, 2) = %v, want 45", got)
	}

	profile := coolingHotGraphProfile()
	profile.Hysteresis = 2
	loop := newCoolingLoop(profile, true)
	loop.tick(coolingAt(0), nan, true)
	decision := loop.tick(coolingAt(3), 70, true)
	if decision.temp != 70 || decision.duty != 100 {
		t.Fatalf("tick after a NaN sample = %+v, want duty 100 at 70 degrees", decision)
	}

	// A later NaN passes through for that tick only
	loop.tick(coolingAt(6), nan, true)
	decision = loop.tick(coolingAt(9), 50, true)
	if decision.temp != 50 || decision.duty != 40 {
		t.Fatalf("tick after a second NaN sample = %+v, want duty 40 at 50 degrees", decision)
	}
}

func TestCoolingFallbackDuty_NeverBelowAssumed50(t *testing.T) {
	stepWithoutMatchAt50 := &temperatures.TemperatureProfileData{
		Profiles: []temperatures.TemperatureProfile{{Id: 1, Min: 0, Max: 40, Fans: 80, Pump: 80}},
	}
	tests := []struct {
		name     string
		profile  *temperatures.TemperatureProfileData
		graph    bool
		pump     bool
		fallback uint16
		want     byte
	}{
		{name: "graph, fallback below the curve at 50 degrees", profile: coolingHotGraphProfile(), graph: true, fallback: 25, want: 40},
		{name: "graph, fallback above the curve at 50 degrees", profile: coolingHotGraphProfile(), graph: true, fallback: 60, want: 60},
		{name: "graph pump, fallback below the pump curve at 50 degrees", profile: coolingHotGraphProfile(), graph: true, pump: true, fallback: 30, want: 60},
		{name: "step, fallback below the step at 50 degrees", profile: coolingHotStepProfile(), fallback: 25, want: 40},
		{name: "step, fallback above the step at 50 degrees", profile: coolingHotStepProfile(), fallback: 60, want: 60},
		{name: "step, no step at 50 degrees", profile: stepWithoutMatchAt50, fallback: 25, want: 25},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.profile.FallbackFans = tt.fallback
			got, matched := coolingFallbackDuty(tt.profile, tt.graph, tt.pump, 70)
			if got != tt.want || !matched {
				t.Fatalf("coolingFallbackDuty = %d matched %v, want %d matched", got, matched, tt.want)
			}
		})
	}
}
