package cduo

import (
	"OpenLinkHub/src/common"
	"OpenLinkHub/src/config"
	"OpenLinkHub/src/logger"
	"OpenLinkHub/src/stats"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	testSerial = "TESTDUO01"

	fanConnected    = 0x03
	fanDisconnected = 0x01
	probeConnected  = 0x00
	probeMissing    = 0x01
)

var errUSB = errors.New("usb transfer failed")

// TestMain prepares what the driver expects from the running service: a
// config file in the working directory and an initialised logger. Both are
// created in a throw-away directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cduo-test")
	if err != nil {
		fmt.Println("unable to create test directory:", err)
		os.Exit(1)
	}
	if err = os.Chdir(dir); err != nil {
		fmt.Println("unable to enter test directory:", err)
		os.Exit(1)
	}
	config.Init()
	logger.Init()

	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type fakeFan struct {
	status byte
	rpm    uint16
}

type fakeProbe struct {
	status byte
	tenths int16
}

// fakeHID answers the frames the driver sends the way the driver itself
// parses them. The layout is derived from the driver's parsing, not from
// captured traffic.
type fakeHID struct {
	fans   [2]fakeFan
	probes [2]fakeProbe

	// Port counts the hub reports. 0 means the real number of ports.
	fanCount   int
	probeCount int

	speedAcks    []byte   // reply[2] for each speed write, in order; 0 once used up
	speedWrites  [][]byte // payload of every speed write
	onSpeedWrite func()   // called after a speed write is recorded

	writeErr error
	readErr  error

	mode    byte
	pending []byte
}

func newFakeHID() *fakeHID {
	return &fakeHID{
		fans: [2]fakeFan{
			{status: fanDisconnected},
			{status: fanDisconnected},
		},
		probes: [2]fakeProbe{
			{status: probeMissing},
			{status: probeMissing},
		},
	}
}

func (f *fakeHID) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if len(p) != bufferSizeWrite || p[1] != 0x08 {
		return 0, fmt.Errorf("unexpected frame: % 2x", p)
	}

	reply := make([]byte, bufferSize)
	cmd := p[headerSize:]
	switch {
	case cmd[0] == 0x0d && cmd[1] == 0x01:
		f.mode = cmd[2]
	case cmd[0] == 0x05 && cmd[1] == 0x01 && cmd[2] == 0x01:
		f.mode = 0
	case cmd[0] == 0x08 && cmd[1] == 0x01:
		f.fillReadReply(reply)
	case cmd[0] == 0x06 && cmd[1] == 0x01:
		if f.mode == modeSetSpeed[0] {
			// <len lo> <len hi> 00 00 <type 07 00> <payload>, len counts type and payload
			size := int(binary.LittleEndian.Uint16(cmd[2:4])) - len(dataTypeSetSpeed)
			payload := make([]byte, size)
			copy(payload, cmd[2+headerWriteSize+len(dataTypeSetSpeed):])
			f.speedWrites = append(f.speedWrites, payload)
			if len(f.speedAcks) > 0 {
				reply[2] = f.speedAcks[0]
				f.speedAcks = f.speedAcks[1:]
			}
			if f.onSpeedWrite != nil {
				f.onSpeedWrite()
			}
		}
	}
	f.pending = reply
	return len(p), nil
}

func (f *fakeHID) fillReadReply(reply []byte) {
	switch f.mode {
	case modeGetFans[0]:
		reply[5] = byte(len(f.fans))
		if f.fanCount > 0 {
			reply[5] = byte(f.fanCount)
		}
		for i, fan := range f.fans {
			reply[6+i] = fan.status
		}
	case modeGetSpeeds[0]:
		reply[5] = byte(len(f.fans))
		for i, fan := range f.fans {
			binary.LittleEndian.PutUint16(reply[6+2*i:], fan.rpm)
		}
	case modeGetTemperatures[0]:
		reply[5] = byte(len(f.probes))
		if f.probeCount > 0 {
			reply[5] = byte(f.probeCount)
		}
		for i, probe := range f.probes {
			reply[6+3*i] = probe.status
			binary.LittleEndian.PutUint16(reply[7+3*i:], uint16(probe.tenths))
		}
	}
}

func (f *fakeHID) Read(p []byte) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	return copy(p, f.pending), nil
}

func (f *fakeHID) Close() error                   { return nil }
func (f *fakeHID) GetMfrStr() (string, error)     { return "Corsair", nil }
func (f *fakeHID) GetProductStr() (string, error) { return "CORSAIR COMMANDER DUO", nil }
func (f *fakeHID) GetSerialNbr() (string, error)  { return testSerial, nil }

// speedsOf decodes a recorded speed write into channel -> percent
func speedsOf(t *testing.T, payload []byte) map[int]byte {
	t.Helper()
	if len(payload) < 1 || len(payload) != int(payload[0])*4+1 {
		t.Fatalf("malformed speed payload: % 2x", payload)
	}
	speeds := make(map[int]byte, payload[0])
	for i := 1; i < len(payload); i += 4 {
		speeds[int(payload[i])] = payload[i+2]
	}
	return speeds
}

type fakeClock struct {
	t time.Time
}

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// newTestDevice builds a device on the fake hub without going through Init.
// No device profile is loaded, so no profile or temperature files are needed.
func newTestDevice() (*Device, *fakeHID, *fakeClock) {
	hub := newFakeHID()
	clock := &fakeClock{t: time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)}
	d := &Device{
		dev:                hub,
		now:                clock.Now,
		Serial:             testSerial,
		Product:            "COMMANDER DUO",
		internalLedDevices: make(map[int]*LedChannel, 6),
	}
	return d, hub, clock
}

func TestGetDevices_RegistersConnectedFanAndProbe(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected

	if got := d.getDevices(); got != 2 {
		t.Fatalf("getDevices() = %d, want 2", got)
	}

	fan, ok := d.Devices[0]
	if !ok {
		t.Fatalf("fan on port 1 not registered as channel 0: %v", d.Devices)
	}
	if !fan.HasSpeed || fan.IsTemperatureProbe || fan.ChannelId != 0 {
		t.Errorf("channel 0 = %+v, want a fan with channelId 0", fan)
	}

	probe, ok := d.Devices[2]
	if !ok {
		t.Fatalf("probe 1 not registered as channel 2: %v", d.Devices)
	}
	if !probe.IsTemperatureProbe || probe.HasSpeed || probe.ChannelId != 2 {
		t.Errorf("channel 2 = %+v, want a probe with channelId 2", probe)
	}
}

func TestGetDeviceData_ReadsRpmAndTemperature(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()

	d.getDeviceData()

	if got := d.Devices[0].Rpm; got != 900 {
		t.Errorf("fan rpm = %d, want 900", got)
	}
	if got := d.Devices[2].Temperature; got != float32(31.7) {
		t.Errorf("probe temperature = %v, want 31.7", got)
	}
	if got := d.Devices[2].TemperatureString; got == "" {
		t.Error("probe temperature string is empty")
	}
}

func TestSetSpeed_SendsDutyPerChannel(t *testing.T) {
	d, hub, _ := newTestDevice()

	d.setSpeed(map[int]byte{0: 60, 1: 35}, 0)

	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes = %d, want 1", len(hub.speedWrites))
	}
	speeds := speedsOf(t, hub.speedWrites[0])
	if len(speeds) != 2 || speeds[0] != 60 || speeds[1] != 35 {
		t.Errorf("speeds = %v, want map[0:60 1:35]", speeds)
	}
}

func TestGetDevices_ReadError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected
	hub.readErr = errUSB

	if got := d.getDevices(); got != 0 {
		t.Errorf("getDevices() = %d, want 0", got)
	}
	if d.Devices == nil {
		t.Error("Devices is nil after a failed startup read")
	}
}

func TestGetDevices_PortCountBeyondBuffer(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected
	hub.fanCount = 200
	hub.probeCount = 200

	d.getDevices()

	if _, ok := d.Devices[0]; !ok {
		t.Errorf("fan on port 1 not registered: %v", d.Devices)
	}
}

func TestGetLedDevices_ReadError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.readErr = errUSB

	d.getLedDevices()

	if len(d.internalLedDevices) != 0 {
		t.Errorf("LED channels = %d, want 0", len(d.internalLedDevices))
	}
}

// The speed loop reads probe temperatures through this helper, so a saved
// curve that points at a channel which is absent, or is not a probe, must
// read as 0 (unavailable) instead of dereferencing a missing entry.
func TestGetTemperatureProbeTemperature_AbsentOrFanChannelIsZero(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	d.getDeviceData()

	if got := d.getTemperatureProbeTemperature(3); got != 0 {
		t.Errorf("absent channel = %v, want 0", got)
	}
	if got := d.getTemperatureProbeTemperature(0); got != 0 {
		t.Errorf("fan channel = %v, want 0", got)
	}
	if got := d.getTemperatureProbeTemperature(2); got != float32(31.7) {
		t.Errorf("probe channel = %v, want 31.7", got)
	}
}

func TestUpdateDeviceSpeed_WriteError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()
	hub.writeErr = errUSB

	if got := d.UpdateDeviceSpeed(0, 70); got != 0 {
		t.Errorf("UpdateDeviceSpeed() = %d on a failed write, want 0", got)
	}
}

func TestUpdateDeviceSpeed_Acknowledged(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()

	if got := d.UpdateDeviceSpeed(0, 70); got != 1 {
		t.Fatalf("UpdateDeviceSpeed() = %d, want 1", got)
	}
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes = %d, want 1", len(hub.speedWrites))
	}
	if speeds := speedsOf(t, hub.speedWrites[0]); speeds[0] != 70 {
		t.Errorf("speeds = %v, want channel 0 at 70", speeds)
	}
}

func TestSetSpeed_NackThenAck(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.speedAcks = []byte{0x01, 0x00}

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); !ok {
		t.Error("setSpeed() = false, want true after the hub acknowledged the retry")
	}
	if len(hub.speedWrites) != 2 {
		t.Errorf("speed writes = %d, want 2", len(hub.speedWrites))
	}
}

func TestSetSpeed_WriteError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.writeErr = errUSB

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); ok {
		t.Error("setSpeed() = true on a failed write, want false")
	}
}

func TestSetSpeed_ReadError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.readErr = errUSB

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); ok {
		t.Error("setSpeed() = true without a reply from the hub, want false")
	}
}

func TestSetSpeed_NackThenWriteError(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.speedAcks = []byte{0x01}
	hub.onSpeedWrite = func() { hub.writeErr = errUSB }

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); ok {
		t.Error("setSpeed() = true when the retry failed, want false")
	}
}

func TestSetSpeed_AfterExit(t *testing.T) {
	d, hub, _ := newTestDevice()
	d.Exit = true

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); ok {
		t.Error("setSpeed() = true on a stopped device, want false")
	}
	if len(hub.speedWrites) != 0 {
		t.Errorf("speed writes = %d, want 0", len(hub.speedWrites))
	}
}

// useProfileDirectory points the driver at an empty profile directory for
// the duration of one test and returns the path of the device's profile.
func useProfileDirectory(t *testing.T) string {
	t.Helper()
	previous := pwd
	pwd = t.TempDir()
	t.Cleanup(func() { pwd = previous })

	directory := filepath.Join(pwd, "database", "profiles")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("unable to create profile directory: %v", err)
	}
	return filepath.Join(directory, testSerial+".json")
}

func TestSaveDeviceProfile_KeepsAbsentChannel(t *testing.T) {
	profilePath := useProfileDirectory(t)
	saved := &DeviceProfile{
		Active:        true,
		Path:          profilePath,
		Product:       "COMMANDER DUO",
		Serial:        testSerial,
		SpeedProfiles: map[int]string{0: "Stand"},
		Labels:        map[int]string{0: "Stand fan", 2: "Stand temperature"},
	}
	if err := common.SaveJsonData(profilePath, saved); err != nil {
		t.Fatalf("unable to write profile: %v", err)
	}

	// A boot where the hub reports neither the fan nor the probe
	d, _, _ := newTestDevice()
	d.loadDeviceProfiles()
	if got := d.getDevices(); got != 0 {
		t.Fatalf("getDevices() = %d, want 0", got)
	}
	d.saveDeviceProfile()

	// The next boot reads the profile back from disk
	next, _, _ := newTestDevice()
	next.loadDeviceProfiles()
	if next.DeviceProfile == nil {
		t.Fatal("no device profile after reload")
	}
	if got := next.DeviceProfile.SpeedProfiles[0]; got != "Stand" {
		t.Errorf("speed profile of channel 0 = %q, want \"Stand\"", got)
	}
	if got := next.DeviceProfile.Labels[0]; got != "Stand fan" {
		t.Errorf("label of channel 0 = %q, want \"Stand fan\"", got)
	}
	if got := next.DeviceProfile.Labels[2]; got != "Stand temperature" {
		t.Errorf("label of channel 2 = %q, want \"Stand temperature\"", got)
	}
}

func TestSaveDeviceProfile_DetectedChannelOverridesSaved(t *testing.T) {
	profilePath := useProfileDirectory(t)
	saved := &DeviceProfile{
		Active:  true,
		Path:    profilePath,
		Product: "COMMANDER DUO",
		Serial:  testSerial,
		Labels:  map[int]string{0: "Old label", 1: "Second fan"},
	}
	if err := common.SaveJsonData(profilePath, saved); err != nil {
		t.Fatalf("unable to write profile: %v", err)
	}

	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	d.loadDeviceProfiles()
	d.getDevices()
	d.Devices[0].Label = "New label"
	d.saveDeviceProfile()

	if got := d.DeviceProfile.Labels[0]; got != "New label" {
		t.Errorf("label of detected channel 0 = %q, want \"New label\"", got)
	}
	if got := d.DeviceProfile.Labels[1]; got != "Second fan" {
		t.Errorf("label of absent channel 1 = %q, want \"Second fan\"", got)
	}
}

func TestGetDeviceData_LateFan(t *testing.T) {
	d, hub, _ := newTestDevice()
	d.DeviceProfile = &DeviceProfile{Labels: map[int]string{0: "Stand fan"}}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	if _, ok := d.Devices[0]; ok {
		t.Fatal("fan registered at startup although its port did not report a tach")
	}

	// The tach signal shows up after startup
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDeviceData()

	fan, ok := d.Devices[0]
	if !ok {
		t.Fatalf("late fan not registered as channel 0: %v", d.Devices)
	}
	if !fan.HasSpeed || fan.ChannelId != 0 || fan.Label != "Stand fan" {
		t.Errorf("channel 0 = %+v, want a fan with channelId 0 and the saved label", fan)
	}
	if fan.Rpm != 900 {
		t.Errorf("late fan rpm = %d, want 900", fan.Rpm)
	}
	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes = %d, want 1 default speed for the new fan", len(hub.speedWrites))
	}
	speeds := speedsOf(t, hub.speedWrites[0])
	if len(speeds) != 1 || speeds[0] != byte(defaultSpeedValue) {
		t.Errorf("speeds = %v, want only channel 0 at %d", speeds, defaultSpeedValue)
	}

	// Already known, so no second default speed
	d.getDeviceData()
	if len(hub.speedWrites) != 1 {
		t.Errorf("speed writes = %d after a second poll, want 1", len(hub.speedWrites))
	}
}

func TestGetDeviceData_LateProbe(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getTemperatureProbe()
	if _, ok := d.Devices[2]; ok {
		t.Fatal("probe registered at startup although it was missing")
	}

	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDeviceData()

	probe, ok := d.Devices[2]
	if !ok {
		t.Fatalf("late probe not registered as channel 2: %v", d.Devices)
	}
	if !probe.IsTemperatureProbe || probe.ChannelId != 2 {
		t.Errorf("channel 2 = %+v, want a probe with channelId 2", probe)
	}
	if probe.Temperature != float32(31.7) {
		t.Errorf("late probe temperature = %v, want 31.7", probe.Temperature)
	}
	probes := d.GetTemperatureProbes()
	if probes == nil || len(*probes) != 1 || (*probes)[0].ChannelId != 2 {
		t.Errorf("temperature probe list = %v, want channel 2", probes)
	}
	if len(hub.speedWrites) != 0 {
		t.Errorf("speed writes = %d, want 0 for a probe", len(hub.speedWrites))
	}
}

func TestGetDeviceData_UnusedPortIgnored(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()

	for i := 0; i < 3; i++ {
		d.getDeviceData()
	}

	if len(d.Devices) != 2 {
		t.Errorf("channels = %d, want 2", len(d.Devices))
	}
	if _, ok := d.Devices[1]; ok {
		t.Error("unused fan port 2 got a channel")
	}
	if _, ok := d.Devices[3]; ok {
		t.Error("unused probe port 2 got a channel")
	}
}

func TestGetDeviceData_DiscoveryDoesNotMutateOldMap(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	before := d.Devices

	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDeviceData()

	if len(before) != 1 {
		t.Errorf("map held from before discovery has %d channels, want 1", len(before))
	}
	if len(d.Devices) != 2 {
		t.Errorf("channels = %d, want 2", len(d.Devices))
	}
	if before[2] != d.Devices[2] {
		t.Error("existing channel was replaced instead of carried over")
	}
}

func TestGetDeviceData_DiscoversAfterFailedStartupRead(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	hub.readErr = errUSB
	d.getDevices()

	hub.readErr = nil
	d.getDeviceData()

	if _, ok := d.Devices[0]; !ok {
		t.Errorf("fan not registered as channel 0 after recovery: %v", d.Devices)
	}
	if _, ok := d.Devices[2]; !ok {
		t.Errorf("probe not registered as channel 2 after recovery: %v", d.Devices)
	}
}

// pollAfter moves the clock forward and runs one poll
func pollAfter(d *Device, clock *fakeClock, step time.Duration) {
	clock.Advance(step)
	d.getDeviceData()
}

func TestGetDeviceData_StallReportsZero(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()
	if got := d.Devices[0].Rpm; got != 900 {
		t.Fatalf("fan rpm = %d, want 900", got)
	}

	// The hub still reports the fan, but the rotor stopped
	hub.fans[0].rpm = 0
	pollAfter(d, clock, time.Second)

	if got := d.Devices[0].Rpm; got != 0 {
		t.Errorf("fan rpm = %d after a stall, want 0", got)
	}
	if got, want := d.Devices[0].UpdatedAt, clock.Now().UnixMilli(); got != want {
		t.Errorf("fan updatedAt = %d, want %d (the stall is a fresh reading)", got, want)
	}
}

func TestGetDeviceData_LostTachExpires(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()
	lastValid := clock.Now().UnixMilli()
	if got := d.Devices[0].UpdatedAt; got != lastValid {
		t.Fatalf("fan updatedAt = %d, want %d", got, lastValid)
	}

	hub.fans[0].status = fanDisconnected
	pollAfter(d, clock, 5*time.Second)
	if got := d.Devices[0].Rpm; got != 900 {
		t.Errorf("fan rpm = %d at the stale interval, want the last reading 900", got)
	}

	pollAfter(d, clock, time.Millisecond)
	if got := d.Devices[0].Rpm; got != 0 {
		t.Errorf("fan rpm = %d past the stale interval, want 0", got)
	}
	if got := d.Devices[0].UpdatedAt; got != lastValid {
		t.Errorf("fan updatedAt = %d, want it kept at %d", got, lastValid)
	}
}

func TestGetDeviceData_ProbeRemovedExpires(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	d.getDeviceData()
	lastValid := clock.Now().UnixMilli()
	if got := stats.GetDeviceTemperature(testSerial, 2); got != float32(31.7) {
		t.Fatalf("stats temperature = %v, want 31.7", got)
	}

	hub.probes[0].status = probeMissing
	pollAfter(d, clock, 5*time.Second)
	if got := d.Devices[2].Temperature; got != float32(31.7) {
		t.Errorf("probe temperature = %v at the stale interval, want the last reading 31.7", got)
	}

	pollAfter(d, clock, time.Millisecond)
	probe := d.Devices[2]
	if probe.Temperature != 0 || probe.TemperatureString != "" {
		t.Errorf("probe = %v %q past the stale interval, want 0 and an empty string", probe.Temperature, probe.TemperatureString)
	}
	if probe.UpdatedAt != lastValid {
		t.Errorf("probe updatedAt = %d, want it kept at %d", probe.UpdatedAt, lastValid)
	}
	if got := d.getTemperatureProbeTemperature(2); got != 0 {
		t.Errorf("speed loop would read %v from the removed probe, want 0", got)
	}
	if got := stats.GetDeviceTemperature(testSerial, 2); got != 0 {
		t.Errorf("stats temperature = %v past the stale interval, want 0", got)
	}
}

func TestGetDeviceData_UnchangedTemperatureStaysFresh(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()

	for i := 0; i < 10; i++ {
		pollAfter(d, clock, time.Second)
	}

	probe := d.Devices[2]
	if probe.Temperature != float32(31.7) {
		t.Errorf("probe temperature = %v, want 31.7", probe.Temperature)
	}
	if got, want := probe.UpdatedAt, clock.Now().UnixMilli(); got != want {
		t.Errorf("probe updatedAt = %d, want %d (the last poll)", got, want)
	}
}

func TestGetDeviceData_ReadErrorThenRecovery(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	d.getDeviceData()
	lastRead := clock.Now().UnixMilli()
	if d.UpdatedAt != lastRead {
		t.Fatalf("device updatedAt = %d after a full poll, want %d", d.UpdatedAt, lastRead)
	}

	hub.readErr = errUSB
	for i := 0; i < 6; i++ {
		pollAfter(d, clock, time.Second)
	}
	if d.UpdatedAt != lastRead {
		t.Errorf("device updatedAt = %d during USB errors, want it kept at %d", d.UpdatedAt, lastRead)
	}
	if got := d.Devices[0].Rpm; got != 0 {
		t.Errorf("fan rpm = %d after 6 s of USB errors, want 0", got)
	}
	if got := d.Devices[2].Temperature; got != 0 {
		t.Errorf("probe temperature = %v after 6 s of USB errors, want 0", got)
	}
	if got := stats.GetDeviceTemperature(testSerial, 2); got != 0 {
		t.Errorf("stats temperature = %v after 6 s of USB errors, want 0", got)
	}

	hub.readErr = nil
	pollAfter(d, clock, time.Second)
	now := clock.Now().UnixMilli()
	if d.UpdatedAt != now {
		t.Errorf("device updatedAt = %d after recovery, want %d", d.UpdatedAt, now)
	}
	if got := d.Devices[0].Rpm; got != 900 {
		t.Errorf("fan rpm = %d after recovery, want 900", got)
	}
	if got := d.Devices[2].Temperature; got != float32(31.7) {
		t.Errorf("probe temperature = %v after recovery, want 31.7", got)
	}
	if got := d.Devices[0].UpdatedAt; got != now {
		t.Errorf("fan updatedAt = %d after recovery, want %d", got, now)
	}
}

func TestGetDeviceData_NeverSeenChannelHasNoTimestamp(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()

	// The tach is lost before the first poll
	hub.fans[0].status = fanDisconnected
	pollAfter(d, clock, time.Second)

	if got := d.Devices[0].UpdatedAt; got != 0 {
		t.Errorf("fan updatedAt = %d without a valid reading, want 0", got)
	}
}
