package devices

// Package: devices
// License: GPL-3.0 or later

import (
	"OpenLinkHub/src/config"
	"OpenLinkHub/src/devices/cduo"
	"OpenLinkHub/src/standview"
)

const (
	// standLabelPlaceholder is the label the driver gives a channel nobody named.
	standLabelPlaceholder = "Set Label"
	standProbeLabel       = "Stand temperature"
)

// standController is what the stand dashboard needs from a Commander DUO.
type standController interface {
	Snapshot() cduo.Snapshot
}

// InitStand will start the stand dashboard sampler. It only reads; the
// devices do not have to be up yet, they are looked up on every sample.
func InitStand() {
	standview.Init(StandInput)
}

// StandInput reads the Commander DUO for the stand dashboard. The instance is
// looked up again on every call: after a replug a new instance replaces the
// old one.
func StandInput() standview.Input {
	return resolveStandInput(config.GetConfig().Manual)
}

func resolveStandInput(manual bool) standview.Input {
	controller := findStandController()
	if controller == nil {
		return standview.Input{Manual: manual}
	}
	return standInput(controller.Snapshot(), manual)
}

// findStandController returns the registered Commander DUO, or nil. With more
// than one, the lowest serial wins so the choice is stable.
func findStandController() standController {
	// Hotplug writes the registry under this mutex. It is held for the lookup
	// only, never across the driver's own lock.
	mutex.Lock()
	defer mutex.Unlock()

	var found standController
	serial := ""
	for key, device := range devices {
		if device == nil {
			continue
		}
		controller, ok := device.Instance.(standController)
		if !ok {
			continue
		}
		if found == nil || key < serial {
			found = controller
			serial = key
		}
	}
	return found
}

// standInput maps a driver snapshot to the dashboard's plain input. Times are
// copied as they are, so their monotonic part survives.
func standInput(snapshot cduo.Snapshot, manual bool) standview.Input {
	in := standview.Input{
		Present:    true,
		Online:     snapshot.Online,
		Manual:     manual,
		LastReadAt: snapshot.LastReadAt,
		Now:        snapshot.Now,
		Channels:   make([]standview.Channel, 0, len(snapshot.Channels)),
	}
	for _, channel := range snapshot.Channels {
		label := channel.Label
		if channel.IsProbe && (label == "" || label == standLabelPlaceholder) {
			label = standProbeLabel
		}
		in.Channels = append(in.Channels, standview.Channel{
			ChannelId:       channel.ChannelId,
			IsFan:           channel.IsFan,
			IsProbe:         channel.IsProbe,
			Label:           label,
			Profile:         channel.Profile,
			Valid:           channel.Valid,
			LastValidAt:     channel.LastValidAt,
			Rpm:             channel.Rpm,
			TempC:           channel.TempC,
			Duty:            channel.Duty,
			DutyConfirmed:   channel.DutyConfirmed,
			DutyAt:          channel.DutyAt,
			CoolingState:    channel.CoolingState,
			FallbackDuty:    channel.FallbackDuty,
			SensorChannelId: channel.SensorChannelId,
		})
	}
	return in
}
