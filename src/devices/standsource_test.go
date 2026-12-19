package devices

import (
	"OpenLinkHub/src/common"
	"OpenLinkHub/src/devices/cduo"
	"OpenLinkHub/src/standview"
	"reflect"
	"testing"
	"time"
)

const standSerial = "DUO0001"

type standClock struct {
	t time.Time
}

func newStandClock() *standClock {
	return &standClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *standClock) Now() time.Time { return c.t }

// standWaitForever makes a status always wait for the registry, so the tests
// depend on no real timer.
func standWaitForever() <-chan time.Time { return nil }

// fakeDuo is a controller whose snapshot is built by hand on every call.
type fakeDuo struct {
	clock *standClock
	edit  func(snapshot *cduo.Snapshot)
}

// Snapshot returns a healthy DUO as measured on the rig: fans on channels 0
// and 1, probes on 2 and 3, the curve at 58 %. edit then changes it.
func (f *fakeDuo) Snapshot() cduo.Snapshot {
	now := f.clock.Now()
	snapshot := cduo.Snapshot{
		Serial:     standSerial,
		Online:     true,
		LastReadAt: now,
		Now:        now,
		Channels: []cduo.ChannelSnapshot{
			{ChannelId: 0, IsFan: true, Label: "Set Label", Profile: "Stand", Valid: true, LastValidAt: now,
				Rpm: 1240, Duty: 58, DutyConfirmed: true, DutyAt: now, CoolingState: "ok", SensorChannelId: 2},
			{ChannelId: 1, IsFan: true, Label: "Set Label", Profile: "Normal", Duty: -1, SensorChannelId: -1},
			{ChannelId: 2, IsProbe: true, Label: "Set Label", Valid: true, LastValidAt: now, TempC: 35.8, Duty: -1, SensorChannelId: -1},
			{ChannelId: 3, IsProbe: true, Label: "Set Label", Duty: -1, SensorChannelId: -1},
		},
	}
	if f.edit != nil {
		f.edit(&snapshot)
	}
	return snapshot
}

// setStandRegistry replaces the device registry for one test.
func setStandRegistry(t *testing.T, entries map[string]*common.Device) {
	t.Helper()
	mutex.Lock()
	saved := devices
	devices = entries
	mutex.Unlock()
	t.Cleanup(func() {
		mutex.Lock()
		devices = saved
		mutex.Unlock()
	})
}

func registerDuo(serial string, duo *fakeDuo) {
	mutex.Lock()
	devices[serial] = &common.Device{Serial: serial, Instance: duo}
	mutex.Unlock()
}

// standStatus samples the registry once per second for d and returns the
// resulting status.
func standStatus(clock *standClock, view *standview.View, d time.Duration) standview.Status {
	for elapsed := time.Duration(0); elapsed < d; elapsed += time.Second {
		clock.t = clock.t.Add(time.Second)
		view.Sample()
	}
	return view.Status()
}

// newStandCase registers one fake DUO and returns a view fed from the registry.
func newStandCase(t *testing.T, manual bool, edit func(snapshot *cduo.Snapshot)) (*standClock, *standview.View) {
	t.Helper()
	clock := newStandClock()
	setStandRegistry(t, map[string]*common.Device{
		"KEYBOARD": {Serial: "KEYBOARD", Instance: struct{}{}},
	})
	registerDuo(standSerial, &fakeDuo{clock: clock, edit: edit})
	view := standview.New(clock.Now, func() standview.Input { return resolveStandInput(manual) })
	view.SetFreshWait(standWaitForever)
	return clock, view
}

func wantStandFaults(t *testing.T, status standview.Status, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(status.Faults, want) {
		t.Fatalf("faults = %v, want %v", status.Faults, want)
	}
}

func TestStandNormal(t *testing.T) {
	clock, view := newStandCase(t, false, nil)
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status)
	if status.Mode != standview.ModeAutomatic || status.Duty.Source != standview.SourceCurve {
		t.Fatalf("mode %q source %q", status.Mode, status.Duty.Source)
	}
	if !status.Controller.Present || !status.Controller.Online {
		t.Fatalf("controller = %+v", status.Controller)
	}
	if status.Fan.ChannelId == nil || *status.Fan.ChannelId != 0 || status.Fan.Rpm == nil || *status.Fan.Rpm != 1240 {
		t.Fatalf("fan = %+v", status.Fan)
	}
	if status.Probe.ChannelId == nil || *status.Probe.ChannelId != 2 || status.Probe.TempC == nil || *status.Probe.TempC != 35.8 {
		t.Fatalf("probe = %+v", status.Probe)
	}
	if status.Duty.Percent == nil || *status.Duty.Percent != 58 || !status.Duty.Confirmed {
		t.Fatalf("duty = %+v", status.Duty)
	}
	if status.Cooling.Profile != "Stand" || status.Cooling.ProbeFault {
		t.Fatalf("cooling = %+v", status.Cooling)
	}
}

func TestStandProbeLabel(t *testing.T) {
	tests := []struct {
		name  string
		saved string
		want  string
	}{
		{"placeholder", "Set Label", "Stand temperature"},
		{"empty", "", "Stand temperature"},
		{"saved by the owner", "Heatsink", "Heatsink"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
				snapshot.Channels[2].Label = test.saved
			})
			status := standStatus(clock, view, 2*time.Second)
			if status.Probe.Label != test.want {
				t.Fatalf("probe.label = %q, want %q", status.Probe.Label, test.want)
			}
		})
	}
}

func TestStandInputCopiesEveryChannelField(t *testing.T) {
	now := newStandClock().Now()
	channel := cduo.ChannelSnapshot{
		ChannelId: 5, IsFan: true, Label: "Fan A", Profile: "Stand", Valid: true,
		LastValidAt: now.Add(-time.Second), Rpm: 900, TempC: 1.5, Duty: 40, DutyConfirmed: true,
		DutyAt: now.Add(-2 * time.Second), CoolingState: "probe_unavailable", FallbackDuty: 60,
		SensorChannelId: 2,
	}
	snapshot := cduo.Snapshot{Online: true, LastReadAt: now.Add(-3 * time.Second), Now: now,
		Channels: []cduo.ChannelSnapshot{channel}}

	got := standInput(snapshot, true)
	want := standview.Input{
		Present: true, Online: true, Manual: true, LastReadAt: snapshot.LastReadAt, Now: now,
		Channels: []standview.Channel{{
			ChannelId: 5, IsFan: true, Label: "Fan A", Profile: "Stand", Valid: true,
			LastValidAt: channel.LastValidAt, Rpm: 900, TempC: 1.5, Duty: 40, DutyConfirmed: true,
			DutyAt: channel.DutyAt, CoolingState: "probe_unavailable", FallbackDuty: 60,
			SensorChannelId: 2,
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("standInput =\n%+v\nwant\n%+v", got, want)
	}
}

func TestStandManual(t *testing.T) {
	clock, view := newStandCase(t, true, func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].CoolingState = "manual"
		snapshot.Channels[0].SensorChannelId = -1
		snapshot.Channels[0].Duty = 50
	})
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status)
	if status.Mode != standview.ModeManual || status.Duty.Source != standview.SourceManual {
		t.Fatalf("mode %q source %q", status.Mode, status.Duty.Source)
	}
}

func TestStandStartupBeforeFirstSpeedLoopPass(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].CoolingState = ""
		snapshot.Channels[0].SensorChannelId = -1
	})
	status := standStatus(clock, view, 2*time.Second)

	if status.Mode != standview.ModeAutomatic || status.Duty.Source != standview.SourceStartup {
		t.Fatalf("mode %q source %q", status.Mode, status.Duty.Source)
	}
}

func TestStandProbeUnavailable(t *testing.T) {
	lost := func(fallbackDuty int) func(snapshot *cduo.Snapshot) {
		return func(snapshot *cduo.Snapshot) {
			probe := &snapshot.Channels[2]
			probe.Valid = false
			probe.TempC = 0
			probe.LastValidAt = snapshot.Now.Add(-3 * time.Minute)
			fan := &snapshot.Channels[0]
			fan.CoolingState = "probe_unavailable"
			fan.FallbackDuty = fallbackDuty
		}
	}

	t.Run("with fallback", func(t *testing.T) {
		clock, view := newStandCase(t, false, lost(60))
		status := standStatus(clock, view, 20*time.Second)

		wantStandFaults(t, status, standview.FaultProbeUnavailable)
		if !status.Cooling.ProbeFault || !status.Cooling.FallbackActive ||
			status.Cooling.FallbackDuty == nil || *status.Cooling.FallbackDuty != 60 {
			t.Fatalf("cooling = %+v", status.Cooling)
		}
		if status.Duty.Source != standview.SourceFallback {
			t.Fatalf("duty.source = %q", status.Duty.Source)
		}
		if status.Probe.Valid || !status.Probe.Stale || status.Probe.TempC != nil ||
			status.Probe.AgeMs == nil || *status.Probe.AgeMs != 180000 {
			t.Fatalf("probe = %+v", status.Probe)
		}
		if status.Fan.Rpm == nil || *status.Fan.Rpm != 1240 {
			t.Fatalf("fan must stay live: %+v", status.Fan)
		}
	})

	t.Run("without fallback", func(t *testing.T) {
		clock, view := newStandCase(t, false, lost(0))
		status := standStatus(clock, view, 20*time.Second)

		wantStandFaults(t, status, standview.FaultProbeUnavailable)
		if !status.Cooling.ProbeFault || status.Cooling.FallbackActive || status.Cooling.FallbackDuty != nil {
			t.Fatalf("cooling = %+v", status.Cooling)
		}
		if status.Duty.Source != standview.SourceCurve {
			t.Fatalf("duty.source = %q", status.Duty.Source)
		}
	})
}

func TestStandValidZeroRpm(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].Rpm = 0
		snapshot.Channels[0].Duty = 0
	})
	status := standStatus(clock, view, time.Minute)

	wantStandFaults(t, status)
	if !status.Fan.Valid || status.Fan.Rpm == nil || *status.Fan.Rpm != 0 {
		t.Fatalf("fan = %+v, want a valid 0 RPM", status.Fan)
	}
}

func TestStandStaleFan(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		fan := &snapshot.Channels[0]
		fan.Valid = false
		fan.Rpm = 0 // the driver zeroes an expired reading
		fan.LastValidAt = snapshot.Now.Add(-8 * time.Second)
	})
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status, standview.FaultFanNoSignal)
	if status.Fan.Valid || !status.Fan.Stale || status.Fan.Rpm != nil ||
		status.Fan.AgeMs == nil || *status.Fan.AgeMs != 8000 {
		t.Fatalf("fan = %+v, want stale with a null rpm", status.Fan)
	}
}

func TestStandOffline(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		snapshot.Online = false
		snapshot.LastReadAt = snapshot.Now.Add(-2 * time.Minute)
	})
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status, standview.FaultControllerOffline)
	if !status.Controller.Present || status.Controller.Online ||
		status.Controller.LastReadAgeMs == nil || *status.Controller.LastReadAgeMs != 120000 {
		t.Fatalf("controller = %+v", status.Controller)
	}
	if status.Fan.Rpm != nil || status.Probe.TempC != nil {
		t.Fatalf("offline readings must be null: fan %+v probe %+v", status.Fan, status.Probe)
	}
}

func TestStandNoInstance(t *testing.T) {
	clock := newStandClock()
	setStandRegistry(t, map[string]*common.Device{
		"KEYBOARD": {Serial: "KEYBOARD", Instance: struct{}{}},
		"EMPTY":    nil,
	})

	in := resolveStandInput(true)
	if in.Present || in.Online || !in.Manual || len(in.Channels) != 0 {
		t.Fatalf("input = %+v, want only the manual flag", in)
	}

	view := standview.New(clock.Now, func() standview.Input { return resolveStandInput(false) })
	view.SetFreshWait(standWaitForever)
	status := standStatus(clock, view, 20*time.Second)
	wantStandFaults(t, status, standview.FaultControllerOffline)
	if status.Controller.Present {
		t.Fatalf("controller = %+v", status.Controller)
	}
}

func TestStandUnconfirmedDuty(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].DutyConfirmed = false
	})
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status)
	if !status.Duty.Known || status.Duty.Confirmed || status.Duty.Percent == nil || *status.Duty.Percent != 58 {
		t.Fatalf("duty = %+v, want known and unconfirmed", status.Duty)
	}
}

func TestStandUnknownDuty(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].Duty = -1
		snapshot.Channels[0].DutyAt = time.Time{}
	})
	status := standStatus(clock, view, 20*time.Second)

	if status.Duty.Known || status.Duty.Percent != nil || status.Duty.AgeMs != nil {
		t.Fatalf("duty = %+v, want unknown", status.Duty)
	}
}

func TestStandReplug(t *testing.T) {
	clock, view := newStandCase(t, false, nil)
	wantStandFaults(t, standStatus(clock, view, 20*time.Second))

	// Unplug: the stopped instance stays registered and reports offline.
	registerDuo(standSerial, &fakeDuo{clock: clock, edit: func(snapshot *cduo.Snapshot) {
		snapshot.Online = false
	}})
	wantStandFaults(t, standStatus(clock, view, 3*time.Second), standview.FaultControllerOffline)

	// Replug: a new instance replaces it and is picked up on the next sample.
	registerDuo(standSerial, &fakeDuo{clock: clock, edit: func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].Rpm = 900
	}})
	status := standStatus(clock, view, time.Second)
	wantStandFaults(t, status)
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 900 {
		t.Fatalf("fan = %+v, want the new instance's reading", status.Fan)
	}
}

func TestStandPicksLowestSerial(t *testing.T) {
	clock, view := newStandCase(t, false, nil)
	registerDuo("DUO0000", &fakeDuo{clock: clock, edit: func(snapshot *cduo.Snapshot) {
		snapshot.Channels[0].Rpm = 777
	}})
	status := standStatus(clock, view, 2*time.Second)

	if status.Fan.Rpm == nil || *status.Fan.Rpm != 777 {
		t.Fatalf("fan = %+v, want the DUO with the lowest serial", status.Fan)
	}
}

// As measured on the rig: the fan's curve is bound to probe channel 1, where
// nothing is fitted, while the probe on channel 2 reads fine. That reading is
// not the control input and must not be passed off as it.
func TestStandCurveBoundToUnfittedProbe(t *testing.T) {
	clock, view := newStandCase(t, false, func(snapshot *cduo.Snapshot) {
		now := snapshot.Now
		snapshot.Channels = []cduo.ChannelSnapshot{
			{ChannelId: 0, IsFan: true, Label: "Set Label", Profile: "badprobe", Valid: true, LastValidAt: now,
				Rpm: 2186, Duty: 100, DutyConfirmed: true, DutyAt: now,
				CoolingState: "probe_unavailable", FallbackDuty: 100, SensorChannelId: 1},
			{ChannelId: 2, IsProbe: true, Label: "Set Label", Valid: true, LastValidAt: now, TempC: 22.1,
				Duty: -1, SensorChannelId: -1},
		}
	})
	status := standStatus(clock, view, 90*time.Second)

	wantStandFaults(t, status, standview.FaultProbeUnavailable)
	if status.Cooling.SensorChannelId == nil || *status.Cooling.SensorChannelId != 1 {
		t.Fatalf("cooling.sensorChannelId = %v, want 1", status.Cooling.SensorChannelId)
	}
	if !status.Cooling.ProbeFault || !status.Cooling.FallbackActive ||
		status.Duty.Source != standview.SourceFallback {
		t.Fatalf("cooling = %+v, duty = %+v", status.Cooling, status.Duty)
	}
	probe := status.Probe
	if probe.Present || probe.Valid || probe.ChannelId != nil || probe.TempC != nil ||
		probe.AgeMs != nil || probe.LastValidTempC != nil {
		t.Fatalf("probe = %+v, want the unfitted probe: absent with nulls", probe)
	}
	for i, value := range status.History.TempC {
		if value != nil {
			t.Fatalf("history bucket %d = %v, want null", i, *value)
		}
	}
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 2186 {
		t.Fatalf("fan must stay live: %+v", status.Fan)
	}
}

// The same hub in manual mode has no curve: the fitted probe is shown.
func TestStandManualShowsLowestProbe(t *testing.T) {
	clock, view := newStandCase(t, true, func(snapshot *cduo.Snapshot) {
		now := snapshot.Now
		snapshot.Channels = []cduo.ChannelSnapshot{
			{ChannelId: 0, IsFan: true, Valid: true, LastValidAt: now, Rpm: 1163, Duty: 50, DutyConfirmed: true,
				DutyAt: now, CoolingState: "manual", SensorChannelId: -1},
			{ChannelId: 2, IsProbe: true, Label: "Set Label", Valid: true, LastValidAt: now, TempC: 22.1,
				Duty: -1, SensorChannelId: -1},
		}
	})
	status := standStatus(clock, view, 20*time.Second)

	wantStandFaults(t, status)
	if status.Cooling.SensorChannelId != nil {
		t.Fatalf("cooling.sensorChannelId = %d, want null", *status.Cooling.SensorChannelId)
	}
	if status.Probe.ChannelId == nil || *status.Probe.ChannelId != 2 ||
		status.Probe.TempC == nil || *status.Probe.TempC != 22.1 {
		t.Fatalf("probe = %+v, want channel 2 at 22.1", status.Probe)
	}
}
