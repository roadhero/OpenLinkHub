package standview

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakePi is a Raspberry Pi with real state: tests set the fields and every
// read returns a fresh copy.
type fakePi struct {
	host     bool // the hwmon devices exist; implied by readable
	readable bool // false: the pass reads nothing at all
	hasTemp  bool
	tempC    float64
	hasRpm   bool
	rpm      int
	hasPwm   bool
	pwm      int
	reads    int
}

// newHealthyPi is the Pi as measured: 57.9 degrees, 841 RPM, pwm 75.
func newHealthyPi() *fakePi {
	return &fakePi{readable: true, hasTemp: true, tempC: 57.9, hasRpm: true, rpm: 841, hasPwm: true, pwm: 75}
}

func (p *fakePi) Read() (PiReading, bool) {
	p.reads++
	if !p.readable {
		return PiReading{Host: p.host}, false
	}
	reading := PiReading{Host: true}
	if p.hasTemp {
		temp := p.tempC
		reading.TempC = &temp
	}
	if p.hasRpm {
		rpm := p.rpm
		reading.Rpm = &rpm
	}
	if p.hasPwm {
		pwm := p.pwm
		reading.PwmRaw = &pwm
	}
	return reading, true
}

// runPi samples once per second for d, advancing the clock before each sample.
func runPi(monitor *PiMonitor, clock *fakeClock, d time.Duration) {
	for elapsed := time.Duration(0); elapsed < d; elapsed += time.Second {
		clock.Advance(time.Second)
		monitor.Sample()
	}
}

func wantPiFaults(t *testing.T, status *PiStatus, want ...string) {
	t.Helper()
	if status == nil {
		t.Fatal("pi status is nil")
	}
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(status.Faults, want) {
		t.Fatalf("pi faults = %v, want %v", status.Faults, want)
	}
}

func TestPiNormalStatus(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)

	runPi(monitor, clock, 5*time.Second)
	clock.Advance(600 * time.Millisecond)
	status := monitor.Status()

	wantPiFaults(t, status)
	wantMs(t, "pi.ageMs", status.AgeMs, 600)

	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// 75 of 255 is 29 %.
	want := `{"ageMs":600,"faults":[],"cpu":{"tempC":57.9},"fan":{"rpm":841},"pwm":{"raw":75,"percent":29}}`
	if string(raw) != want {
		t.Fatalf("pi JSON =\n%s\nwant\n%s", raw, want)
	}
}

// A host without these sensors never gets a pi object at all.
func TestPiNeverSeenIsAbsent(t *testing.T) {
	clock := newFakeClock()
	pi := &fakePi{}
	monitor := NewPiMonitor(clock.Now, pi.Read)

	runPi(monitor, clock, 5*time.Minute)
	if status := monitor.Status(); status != nil {
		t.Fatalf("pi status = %+v, want nil when nothing was ever read", status)
	}
	if pi.reads != 300 {
		t.Fatalf("reads = %d, want one attempt per sample so a late sensor is picked up", pi.reads)
	}
}

func TestPiAppearsWhenFirstRead(t *testing.T) {
	clock := newFakeClock()
	pi := &fakePi{}
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 30*time.Second)

	*pi = *newHealthyPi()
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status())
}

func TestPiPwmPercent(t *testing.T) {
	tests := []struct{ raw, want int }{{0, 0}, {1, 0}, {2, 1}, {75, 29}, {128, 50}, {178, 70}, {254, 100}, {255, 100}}
	for _, test := range tests {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.pwm = test.raw
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, time.Second)

		status := monitor.Status()
		if status.Pwm.Percent == nil || *status.Pwm.Percent != test.want {
			t.Fatalf("pwm %d: percent = %v, want %d", test.raw, status.Pwm.Percent, test.want)
		}
	}
}

func TestPiCpuWarmAndHotHysteresis(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)

	steps := []struct {
		tempC float64
		want  []string
	}{
		{74.9, nil},
		{75.0, []string{FaultPiCpuWarm}}, // warm from 75.0
		{72.0, []string{FaultPiCpuWarm}}, // held until below 70.0
		{70.0, []string{FaultPiCpuWarm}},
		{69.9, nil},
		{79.9, []string{FaultPiCpuWarm}},
		{80.0, []string{FaultPiCpuHot}}, // hot from 80.0, reported alone
		{78.0, []string{FaultPiCpuHot}}, // held until below 78.0
		{77.9, []string{FaultPiCpuWarm}},
		{69.9, nil},
		{85.0, []string{FaultPiCpuHot}}, // straight to hot
		{60.0, nil},                     // and straight back
	}
	for _, step := range steps {
		pi.tempC = step.tempC
		runPi(monitor, clock, time.Second)
		status := monitor.Status()
		want := step.want
		if want == nil {
			want = []string{}
		}
		if !reflect.DeepEqual(status.Faults, want) {
			t.Fatalf("at %.1f: pi faults = %v, want %v", step.tempC, status.Faults, want)
		}
	}
}

func TestPiFanStallTimer(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 5*time.Second)

	pi.rpm = 0
	runPi(monitor, clock, 10*time.Second) // first zero seen at +1 s: 9 s so far
	wantPiFaults(t, monitor.Status())

	runPi(monitor, clock, time.Second)
	status := monitor.Status()
	wantPiFaults(t, status, FaultPiFanStalled)
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 0 {
		t.Fatalf("a stall is a valid reading of zero: %+v", status.Fan)
	}

	pi.rpm = 400
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status())

	// One turning sample restarts the ten seconds.
	pi.rpm = 0
	runPi(monitor, clock, 10*time.Second)
	wantPiFaults(t, monitor.Status())
}

func TestPiFanIdleIsHealthy(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	pi.rpm = 0
	pi.pwm = 0
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, time.Minute)
	status := monitor.Status()

	wantPiFaults(t, status)
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 0 || status.Pwm.Percent == nil || *status.Pwm.Percent != 0 {
		t.Fatalf("fan %+v pwm %+v, want a real 0 RPM at 0 %%", status.Fan, status.Pwm)
	}
}

func TestPiFanNoSignal(t *testing.T) {
	t.Run("no fan device", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.hasRpm, pi.hasPwm = false, false
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 5*time.Second)
		status := monitor.Status()

		wantPiFaults(t, status, FaultPiFanNoSignal)
		if status.Fan.Rpm != nil || status.Pwm.Raw != nil || status.Pwm.Percent != nil {
			t.Fatalf("fan %+v pwm %+v, want absent with nulls", status.Fan, status.Pwm)
		}
		if status.Cpu.TempC == nil || *status.Cpu.TempC != 57.9 {
			t.Fatalf("cpu = %+v, want it live", status.Cpu)
		}
	})

	t.Run("tach unreadable", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.hasRpm = false
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 5*time.Second)
		status := monitor.Status()

		wantPiFaults(t, status, FaultPiFanNoSignal)
		if status.Fan.Rpm != nil || status.Pwm.Percent == nil {
			t.Fatalf("fan %+v pwm %+v, want a null rpm and a live pwm", status.Fan, status.Pwm)
		}
	})
}

func TestPiFaultOrder(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	pi.tempC = 82.4
	pi.rpm = 0
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 11*time.Second)
	wantPiFaults(t, monitor.Status(), FaultPiCpuHot, FaultPiFanStalled)

	// A hazard outranks the amber warning.
	pi.tempC = 76.0
	runPi(monitor, clock, 2*time.Second)
	wantPiFaults(t, monitor.Status(), FaultPiFanStalled, FaultPiCpuWarm)

	pi.hasRpm = false
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status(), FaultPiFanNoSignal, FaultPiCpuWarm)
}

// Losing the temperature is itself a fault, and it must not hide one: a CPU
// last seen hot is still treated as hot until a reading shows otherwise.
func TestPiCpuNoReading(t *testing.T) {
	t.Run("from healthy", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 2*time.Second)

		pi.hasTemp = false
		runPi(monitor, clock, time.Second)
		status := monitor.Status()
		wantPiFaults(t, status, FaultPiCpuNoReading)
		if status.Cpu.TempC != nil {
			t.Fatalf("cpu.tempC = %v, want null", *status.Cpu.TempC)
		}
		if status.Fan.Rpm == nil || status.Pwm.Raw == nil {
			t.Fatalf("fan %+v pwm %+v, want them live", status.Fan, status.Pwm)
		}

		pi.hasTemp = true
		runPi(monitor, clock, time.Second)
		wantPiFaults(t, monitor.Status())
	})

	t.Run("hot latch survives", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.tempC = 82.0
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 2*time.Second)

		pi.hasTemp = false
		runPi(monitor, clock, 30*time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuHot, FaultPiCpuNoReading)

		// Still hot when it reads again inside the hysteresis band.
		pi.hasTemp, pi.tempC = true, 79.0
		runPi(monitor, clock, time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuHot)

		pi.tempC = 60.0
		runPi(monitor, clock, time.Second)
		wantPiFaults(t, monitor.Status())
	})

	t.Run("warm latch survives", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.tempC = 76.0
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 2*time.Second)

		pi.hasTemp = false
		runPi(monitor, clock, 30*time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuNoReading, FaultPiCpuWarm)

		pi.hasTemp, pi.tempC = true, 72.0
		runPi(monitor, clock, time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuWarm)
	})

	// Only the PWM reads: neither the temperature nor the tach is silent
	// about it.
	t.Run("with no fan signal", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.hasTemp, pi.hasRpm = false, false
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 2*time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuNoReading, FaultPiFanNoSignal)
	})

	t.Run("above a stalled fan", func(t *testing.T) {
		clock := newFakeClock()
		pi := newHealthyPi()
		pi.hasTemp = false
		pi.rpm = 0
		monitor := NewPiMonitor(clock.Now, pi.Read)
		runPi(monitor, clock, 11*time.Second)
		wantPiFaults(t, monitor.Status(), FaultPiCpuNoReading, FaultPiFanStalled)
	})
}

// A stall is ten seconds of readings that say so. Time that passes while the
// sensors do not answer proves nothing about the fan.
func TestPiFanStallNeedsFreshReadings(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 5*time.Second)

	pi.rpm = 0
	runPi(monitor, clock, 4*time.Second)
	pi.readable = false
	runPi(monitor, clock, 20*time.Second)
	wantPiFaults(t, monitor.Status())

	pi.readable = true
	pi.rpm = 900
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status())
}

func TestPiAgesThenBecomesUnavailable(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 5*time.Second)

	pi.readable = false
	runPi(monitor, clock, 59*time.Second)
	status := monitor.Status()
	// Held with its age: the page dims it after 10 s.
	wantPiFaults(t, status)
	wantMs(t, "pi.ageMs", status.AgeMs, 59000)
	if status.Cpu.TempC == nil || status.Fan.Rpm == nil {
		t.Fatalf("status = %+v, want the last reading held", status)
	}

	runPi(monitor, clock, time.Second)
	status = monitor.Status()
	wantPiFaults(t, status, FaultPiUnavailable)
	wantMs(t, "pi.ageMs", status.AgeMs, 60000)
	if status.Cpu.TempC != nil || status.Fan.Rpm != nil ||
		status.Pwm.Raw != nil || status.Pwm.Percent != nil {
		t.Fatalf("status = %+v, want nulls once unavailable", status)
	}

	pi.readable = true
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status())
}

// The Pi's sensors must never hold up the stand: a read that hangs blocks
// neither the Pi status nor the stand status.
func TestPiSlowReadDoesNotBlockStatus(t *testing.T) {
	clock := newFakeClock()
	pi := newHealthyPi()
	entered := make(chan struct{})
	release := make(chan struct{})
	hang := false
	monitor := NewPiMonitor(clock.Now, func() (PiReading, bool) {
		if hang {
			close(entered)
			<-release
		}
		return pi.Read()
	})
	source := newHealthySource(clock)
	view := newView(clock, source)
	view.AttachPi(monitor)

	monitor.Sample()
	run(view, clock, 20*time.Second)

	hang = true
	done := make(chan struct{})
	go func() {
		monitor.Sample()
		close(done)
	}()
	<-entered // the read is now hanging

	status := view.Status()
	wantFaults(t, status)
	if status.Fan.Rpm == nil || *status.Fan.Rpm != 1240 {
		t.Fatalf("stand fan = %+v, want it live while the Pi read hangs", status.Fan)
	}
	wantPiFaults(t, status.Pi)
	wantMs(t, "pi.ageMs", status.Pi.AgeMs, 20000)

	close(release)
	<-done
}

func TestStatusCarriesPiOnlyWhenSeen(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)

	t.Run("no monitor", func(t *testing.T) {
		view := newView(clock, source)
		run(view, clock, time.Second)
		raw, _ := json.Marshal(view.Status())
		if bytesContain(raw, `"pi"`) {
			t.Fatalf("status has a pi object without a monitor: %s", raw)
		}
	})

	t.Run("sensors never read", func(t *testing.T) {
		view := newView(clock, source)
		view.AttachPi(NewPiMonitor(clock.Now, (&fakePi{}).Read))
		run(view, clock, time.Second)
		raw, _ := json.Marshal(view.Status())
		if bytesContain(raw, `"pi"`) {
			t.Fatalf("status has a pi object on a host without the sensors: %s", raw)
		}
	})

	t.Run("sensors read", func(t *testing.T) {
		monitor := NewPiMonitor(clock.Now, newHealthyPi().Read)
		view := newView(clock, source)
		view.AttachPi(monitor)
		monitor.Sample()
		run(view, clock, time.Second)
		status := view.Status()
		if status.V != 1 {
			t.Fatalf("v = %d, the addition must not change the version", status.V)
		}
		wantPiFaults(t, status.Pi)
	})
}

// A controller fault leaves the Pi readings alone, and the other way round.
func TestPiAndStandFaultsAreIndependent(t *testing.T) {
	clock := newFakeClock()
	source := newHealthySource(clock)
	pi := newHealthyPi()
	monitor := NewPiMonitor(clock.Now, pi.Read)
	view := newView(clock, source)
	view.AttachPi(monitor)

	both := func(d time.Duration) Status {
		for elapsed := time.Duration(0); elapsed < d; elapsed += time.Second {
			clock.Advance(time.Second)
			view.Sample()
			monitor.Sample()
		}
		return view.Status()
	}
	both(20 * time.Second)

	source.online = false
	status := both(5 * time.Second)
	wantFaults(t, status, FaultControllerOffline)
	wantPiFaults(t, status.Pi)
	if status.Pi.Cpu.TempC == nil || status.Pi.Fan.Rpm == nil {
		t.Fatalf("pi = %+v, want it live while the controller is offline", status.Pi)
	}

	source.online = true
	pi.rpm = 0
	status = both(11 * time.Second)
	wantFaults(t, status)
	wantPiFaults(t, status.Pi, FaultPiFanStalled)
}

func bytesContain(raw []byte, text string) bool {
	return strings.Contains(string(raw), text)
}

// The devices exist but nothing can be read from them: this is a Pi with a
// problem, not a host without the sensors, and the band must say so.
func TestPiHostWithUnreadableSensors(t *testing.T) {
	clock := newFakeClock()
	pi := &fakePi{host: true}
	monitor := NewPiMonitor(clock.Now, pi.Read)

	runPi(monitor, clock, 15*time.Second) // known as a Pi since +1 s: 14 s so far
	if status := monitor.Status(); status != nil {
		t.Fatalf("pi status = %+v, want nothing yet inside the 15 s start window", status)
	}

	runPi(monitor, clock, time.Second)
	status := monitor.Status()
	wantPiFaults(t, status, FaultPiUnavailable)
	if status.AgeMs != nil || status.Cpu.TempC != nil || status.Fan.Rpm != nil || status.Pwm.Raw != nil {
		t.Fatalf("status = %+v, want nulls: nothing was ever read", status)
	}

	*pi = *newHealthyPi()
	runPi(monitor, clock, time.Second)
	wantPiFaults(t, monitor.Status())
}

// Once a Pi, always a Pi: devices that vanish later do not hide the band.
func TestPiHostStaysKnownWhenDevicesVanish(t *testing.T) {
	clock := newFakeClock()
	pi := &fakePi{host: true}
	monitor := NewPiMonitor(clock.Now, pi.Read)
	runPi(monitor, clock, 2*time.Second)

	pi.host = false
	runPi(monitor, clock, 20*time.Second)
	wantPiFaults(t, monitor.Status(), FaultPiUnavailable)
}
