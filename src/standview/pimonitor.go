package standview

// Package: standview
// License: GPL-3.0 or later

import (
	"sync"
	"time"
)

// Pi fault names, in the priority order used by PiStatus.Faults.
const (
	FaultPiUnavailable = "piUnavailable"
	FaultPiCpuHot      = "piCpuHot"
	FaultPiFanStalled  = "piFanStalled"
	FaultPiFanNoSignal = "piFanNoSignal"
	FaultPiCpuWarm     = "piCpuWarm"
)

// Thresholds from this Pi's thermal table: the firmware runs its fan at full
// from 75 degrees and starts throttling the CPU at 80.
const (
	piWarmOn  = 75.0
	piWarmOff = 70.0
	piHotOn   = 80.0
	piHotOff  = 78.0

	piStallDelay       = 10 * time.Second
	piUnavailableAfter = 60 * time.Second
)

// PiStatus is the Raspberry Pi's own readings in the status document.
// Unknown numbers are null, never 0; a fan speed of 0 is a real reading.
type PiStatus struct {
	AgeMs  *int64      `json:"ageMs"`
	Faults []string    `json:"faults"`
	Cpu    PiCpuStatus `json:"cpu"`
	Fan    PiFanStatus `json:"fan"`
	Pwm    PiPwmStatus `json:"pwm"`
}

type PiCpuStatus struct {
	TempC *float64 `json:"tempC"`
}

type PiFanStatus struct {
	Present bool `json:"present"`
	Rpm     *int `json:"rpm"`
}

type PiPwmStatus struct {
	Raw     *int `json:"raw"`
	Percent *int `json:"percent"`
}

// PiMonitor samples the Pi's sensors and derives the Pi faults. It shares no
// lock with the stand view or the driver, and holds its own only around
// field updates, never across a read.
type PiMonitor struct {
	now  func() time.Time
	read func() (PiReading, bool)

	mu         sync.Mutex
	seen       bool // a reading has arrived at least once
	last       PiReading
	lastAt     time.Time
	warm       bool
	hot        bool
	stalling   bool
	stallSince time.Time
}

// NewPiMonitor returns a monitor that takes its readings from read.
func NewPiMonitor(now func() time.Time, read func() (PiReading, bool)) *PiMonitor {
	return &PiMonitor{now: now, read: read}
}

// Sample makes one reading pass. It is meant to be called once per second
// from one goroutine. A pass that reads nothing changes nothing: the last
// reading simply grows older.
func (m *PiMonitor) Sample() {
	reading, ok := m.read() // outside the lock: a slow read must not hold up Status
	now := m.now()
	if !ok {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.seen = true
	m.last = reading
	m.lastAt = now

	// Both levels latch until the temperature has fallen clear of them, so a
	// reading hovering at a threshold does not flicker.
	if reading.TempC == nil {
		m.warm = false
		m.hot = false
	} else {
		temp := *reading.TempC
		if temp >= piHotOn {
			m.hot = true
		} else if temp < piHotOff {
			m.hot = false
		}
		if temp >= piWarmOn {
			m.warm = true
		} else if temp < piWarmOff {
			m.warm = false
		}
	}

	stalled := reading.Rpm != nil && *reading.Rpm == 0 && reading.PwmRaw != nil && *reading.PwmRaw > 0
	if !stalled {
		m.stalling = false
	} else if !m.stalling {
		m.stalling = true
		m.stallSince = now
	}
}

// Status returns the Pi part of the status document, or nil when no reading
// has ever arrived: on a host without these sensors there is nothing to show.
func (m *PiMonitor) Status() *PiStatus {
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.seen {
		return nil
	}

	age := now.Sub(m.lastAt)
	status := &PiStatus{AgeMs: ageMs(age), Faults: []string{}}
	if age >= piUnavailableAfter {
		// Too old to show: the values are dropped, not held.
		status.Faults = append(status.Faults, FaultPiUnavailable)
		return status
	}

	reading := m.last
	status.Cpu.TempC = reading.TempC
	status.Fan.Present = reading.FanPresent
	status.Fan.Rpm = reading.Rpm
	status.Pwm.Raw = reading.PwmRaw
	if reading.PwmRaw != nil {
		percent := (*reading.PwmRaw*100 + piPwmMax/2) / piPwmMax
		status.Pwm.Percent = &percent
	}

	if m.hot {
		status.Faults = append(status.Faults, FaultPiCpuHot)
	}
	if m.stalling && now.Sub(m.stallSince) >= piStallDelay {
		status.Faults = append(status.Faults, FaultPiFanStalled)
	}
	if reading.Rpm == nil && reading.TempC != nil {
		status.Faults = append(status.Faults, FaultPiFanNoSignal)
	}
	if m.warm && !m.hot {
		status.Faults = append(status.Faults, FaultPiCpuWarm)
	}
	return status
}
