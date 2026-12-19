package cduo

import (
	"sort"
	"time"
)

// ChannelSnapshot is the state of one fan or temperature probe channel
type ChannelSnapshot struct {
	ChannelId       int
	IsFan           bool
	IsProbe         bool
	Label           string
	Profile         string
	Valid           bool      // a valid read newer than the stale interval
	LastValidAt     time.Time // zero = never
	Rpm             int       // 0 unless Valid; Valid with 0 is a stopped fan
	TempC           float32   // 0 unless Valid
	Duty            int       // last requested percent, -1 unknown
	DutyConfirmed   bool      // the hub acknowledged that request
	DutyAt          time.Time // zero = never requested
	CoolingState    string    // ok, probe_unavailable or manual; empty for probes and before the first speed loop pass
	FallbackDuty    int       // speed requested while the probe is unavailable, 0 otherwise
	SensorChannelId int       // probe channel of this hub the fan's curve reads; -1 for any other sensor, in manual mode, for probes and before the first speed loop pass
}

// Snapshot is a copy of the device state taken at one instant
type Snapshot struct {
	Serial     string
	Online     bool              // not stopped and a successful poll newer than the stale interval
	LastReadAt time.Time         // zero = never
	Now        time.Time         // the driver clock at snapshot time, for age maths
	Channels   []ChannelSnapshot // sorted by ChannelId
}

// Snapshot will return a copy of the current device state. Validity is
// computed from the age of each reading, so it stays correct when polling
// has stopped.
func (d *Device) Snapshot() Snapshot {
	now := d.now()
	staleAfter := time.Duration(deviceStaleInterval) * time.Millisecond

	d.stateMu.RLock()
	defer d.stateMu.RUnlock()

	snapshot := Snapshot{
		Serial:     d.Serial,
		Online:     !d.Exit && !d.lastRead.IsZero() && now.Sub(d.lastRead) <= staleAfter,
		LastReadAt: d.lastRead,
		Now:        now,
		Channels:   make([]ChannelSnapshot, 0, len(d.Devices)),
	}

	for _, device := range d.Devices {
		channel := ChannelSnapshot{
			ChannelId:       device.ChannelId,
			IsFan:           device.HasSpeed,
			IsProbe:         device.IsTemperatureProbe,
			Label:           device.Label,
			Profile:         device.Profile,
			Valid:           !device.lastValid.IsZero() && now.Sub(device.lastValid) <= staleAfter,
			LastValidAt:     device.lastValid,
			Duty:            int(device.Duty),
			DutyConfirmed:   device.DutyConfirmed,
			DutyAt:          device.dutyAt,
			CoolingState:    device.CoolingState,
			FallbackDuty:    device.fallbackDuty,
			SensorChannelId: -1,
		}
		// Written together with the cooling state by the speed loop, so it
		// means something only while that loop drives the fan
		if device.HasSpeed && (device.CoolingState == coolingStateOk || device.CoolingState == coolingStateProbeUnavailable) {
			channel.SensorChannelId = device.sensorChannelId
		}
		if channel.Valid {
			channel.Rpm = int(device.Rpm)
			channel.TempC = device.Temperature
		}
		snapshot.Channels = append(snapshot.Channels, channel)
	}

	sort.Slice(snapshot.Channels, func(i, j int) bool {
		return snapshot.Channels[i].ChannelId < snapshot.Channels[j].ChannelId
	})
	return snapshot
}
