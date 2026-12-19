package cduo

import (
	"OpenLinkHub/src/common"
	"OpenLinkHub/src/config"
	"OpenLinkHub/src/logger"
	"OpenLinkHub/src/stats"
	"OpenLinkHub/src/temperatures"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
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
// config file in the working directory, an initialised logger and the
// temperature profiles. All are created in a throw-away directory.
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
	if err = os.MkdirAll(filepath.Join(dir, "database", "temperatures"), 0o755); err != nil {
		fmt.Println("unable to create temperature profile directory:", err)
		os.Exit(1)
	}
	temperatures.Init()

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
	pollUntilRegistered(d)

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
	pollUntilRegistered(d)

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
	pollUntilRegistered(d)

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
	pollUntilRegistered(d)

	if _, ok := d.Devices[0]; !ok {
		t.Errorf("fan not registered as channel 0 after recovery: %v", d.Devices)
	}
	if _, ok := d.Devices[2]; !ok {
		t.Errorf("probe not registered as channel 2 after recovery: %v", d.Devices)
	}
}

// pollUntilRegistered runs the two polls in a row that a channel appearing
// after startup needs before it is registered
func pollUntilRegistered(d *Device) {
	d.getDeviceData()
	d.getDeviceData()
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

	// Stats keep a speed for the stopped fan, so exports do not drop the sensor
	fanStats := stats.GetAIOData(testSerial, 0)
	if fanStats == nil || fanStats.Speed != "0 RPM" || fanStats.RPM != 0 {
		t.Errorf("fan stats = %+v, want speed \"0 RPM\"", fanStats)
	}

	// Once the reading is stale there is no speed to report
	hub.fans[0].status = fanDisconnected
	pollAfter(d, clock, 6*time.Second)
	if fanStats = stats.GetAIOData(testSerial, 0); fanStats == nil || fanStats.Speed != "" {
		t.Errorf("fan stats = %+v past the stale interval, want an empty speed", fanStats)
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

// channelOf returns the snapshot of one channel
func channelOf(t *testing.T, snapshot Snapshot, channelId int) ChannelSnapshot {
	t.Helper()
	for _, channel := range snapshot.Channels {
		if channel.ChannelId == channelId {
			return channel
		}
	}
	t.Fatalf("channel %d not in snapshot: %+v", channelId, snapshot.Channels)
	return ChannelSnapshot{}
}

func TestSnapshot_DescribesChannels(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.DeviceProfile = &DeviceProfile{Labels: map[int]string{0: "Stand fan", 2: "Stand temperature"}}
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	d.getDeviceData()

	snapshot := d.Snapshot()

	if snapshot.Serial != testSerial || !snapshot.Now.Equal(clock.Now()) {
		t.Errorf("snapshot serial %q at %v, want %q at %v", snapshot.Serial, snapshot.Now, testSerial, clock.Now())
	}
	if len(snapshot.Channels) != 2 || snapshot.Channels[0].ChannelId != 0 || snapshot.Channels[1].ChannelId != 2 {
		t.Fatalf("channels = %+v, want channel 0 then channel 2", snapshot.Channels)
	}
	fan := snapshot.Channels[0]
	if !fan.IsFan || fan.IsProbe || fan.Label != "Stand fan" || fan.Profile != "Normal" {
		t.Errorf("fan = %+v, want a fan labelled \"Stand fan\" on profile \"Normal\"", fan)
	}
	if !fan.Valid || fan.Rpm != 900 || !fan.LastValidAt.Equal(clock.Now()) {
		t.Errorf("fan = %+v, want a valid 900 RPM read just now", fan)
	}
	if fan.CoolingState != "" || fan.FallbackDuty != 0 {
		t.Errorf("fan cooling state = %q / %d, want it left empty", fan.CoolingState, fan.FallbackDuty)
	}
	probe := snapshot.Channels[1]
	if probe.IsFan || !probe.IsProbe || probe.Label != "Stand temperature" {
		t.Errorf("probe = %+v, want a probe labelled \"Stand temperature\"", probe)
	}
	if !probe.Valid || probe.TempC != float32(31.7) {
		t.Errorf("probe = %+v, want a valid 31.7", probe)
	}
}

func TestSnapshot_ValidZeroRpm(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()

	hub.fans[0].rpm = 0
	pollAfter(d, clock, time.Second)

	fan := channelOf(t, d.Snapshot(), 0)
	if !fan.Valid || fan.Rpm != 0 {
		t.Errorf("fan = %+v, want a valid reading of 0 RPM", fan)
	}
	if !fan.LastValidAt.Equal(clock.Now()) {
		t.Errorf("fan last valid at %v, want %v", fan.LastValidAt, clock.Now())
	}
}

// Staleness comes from the age of the reading, so it must show even when
// polling has stopped and nothing cleared the stored values.
func TestSnapshot_StaleWithoutPolling(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()
	d.getDeviceData()
	lastValid := clock.Now()

	clock.Advance(5 * time.Second)
	if fan := channelOf(t, d.Snapshot(), 0); !fan.Valid || fan.Rpm != 900 {
		t.Errorf("fan = %+v at the stale interval, want it still valid at 900", fan)
	}

	clock.Advance(time.Millisecond)
	snapshot := d.Snapshot()
	fan := channelOf(t, snapshot, 0)
	if fan.Valid || fan.Rpm != 0 {
		t.Errorf("fan = %+v past the stale interval, want not valid and 0 RPM", fan)
	}
	if !fan.LastValidAt.Equal(lastValid) {
		t.Errorf("fan last valid at %v, want it kept at %v", fan.LastValidAt, lastValid)
	}
	probe := channelOf(t, snapshot, 2)
	if probe.Valid || probe.TempC != 0 {
		t.Errorf("probe = %+v past the stale interval, want not valid and 0", probe)
	}
}

func TestSnapshot_NeverReadChannelIsNotValid(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()

	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Valid || !fan.LastValidAt.IsZero() {
		t.Errorf("fan = %+v before the first poll, want not valid and no timestamp", fan)
	}
}

func TestSnapshot_OnlineByAge(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()

	if snapshot := d.Snapshot(); snapshot.Online || !snapshot.LastReadAt.IsZero() {
		t.Errorf("snapshot = %+v before the first poll, want offline and no read time", snapshot)
	}

	d.getDeviceData()
	lastRead := clock.Now()
	if snapshot := d.Snapshot(); !snapshot.Online || !snapshot.LastReadAt.Equal(lastRead) {
		t.Errorf("snapshot = %+v after a poll, want online and read at %v", snapshot, lastRead)
	}

	clock.Advance(5 * time.Second)
	if !d.Snapshot().Online {
		t.Error("offline at the stale interval, want online")
	}

	clock.Advance(time.Millisecond)
	if snapshot := d.Snapshot(); snapshot.Online || !snapshot.LastReadAt.Equal(lastRead) {
		t.Errorf("snapshot = %+v past the stale interval, want offline with the read time kept", snapshot)
	}

	d.getDeviceData()
	if !d.Snapshot().Online {
		t.Error("offline after polling resumed, want online")
	}

	// Unplugged: the driver stops, whatever the age of the last poll
	d.Exit = true
	if d.Snapshot().Online {
		t.Error("online on a stopped device, want offline")
	}
}

func TestSnapshot_OfflineDuringReadErrors(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()

	hub.readErr = errUSB
	for i := 0; i < 6; i++ {
		pollAfter(d, clock, time.Second)
	}

	if d.Snapshot().Online {
		t.Error("online after 6 s of failed polls, want offline")
	}
}

func TestSnapshot_DutyUnknownUntilRequested(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected
	d.getDevices()

	snapshot := d.Snapshot()
	if fan := channelOf(t, snapshot, 0); fan.Duty != -1 || fan.DutyConfirmed || !fan.DutyAt.IsZero() {
		t.Errorf("fan duty = %d confirmed %v at %v, want unknown", fan.Duty, fan.DutyConfirmed, fan.DutyAt)
	}
	if probe := channelOf(t, snapshot, 2); probe.Duty != -1 {
		t.Errorf("probe duty = %d, want -1", probe.Duty)
	}
}

func TestSnapshot_DutyConfirmed(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()
	clock.Advance(time.Second)

	d.UpdateDeviceSpeed(0, 70)

	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Duty != 70 || !fan.DutyConfirmed {
		t.Errorf("fan duty = %d confirmed %v, want 70 confirmed", fan.Duty, fan.DutyConfirmed)
	}
	if !fan.DutyAt.Equal(clock.Now()) {
		t.Errorf("fan duty at %v, want %v", fan.DutyAt, clock.Now())
	}
}

func TestSnapshot_DutyNotConfirmed(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()
	d.UpdateDeviceSpeed(0, 70)

	// The next request never reaches the hub
	hub.writeErr = errUSB
	clock.Advance(time.Second)
	d.UpdateDeviceSpeed(0, 40)

	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Duty != 40 || fan.DutyConfirmed {
		t.Errorf("fan duty = %d confirmed %v, want 40 not confirmed", fan.Duty, fan.DutyConfirmed)
	}
	if !fan.DutyAt.Equal(clock.Now()) {
		t.Errorf("fan duty at %v, want %v", fan.DutyAt, clock.Now())
	}
}

func TestSnapshot_DutyOfLateFan(t *testing.T) {
	d, hub, _ := newTestDevice()
	d.getDevices()

	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	pollUntilRegistered(d)

	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Duty != defaultSpeedValue || !fan.DutyConfirmed {
		t.Errorf("fan duty = %d confirmed %v, want the default %d confirmed", fan.Duty, fan.DutyConfirmed, defaultSpeedValue)
	}
}

func TestSnapshot_ReturnsCopies(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()

	first := d.Snapshot()
	first.Channels[0].Rpm = 1
	first.Channels[0].Label = "changed"
	first.Channels = append(first.Channels, ChannelSnapshot{ChannelId: 9})

	second := d.Snapshot()
	if len(second.Channels) != 1 || second.Channels[0].Rpm != 900 || second.Channels[0].Label == "changed" {
		t.Errorf("second snapshot = %+v, want it untouched by edits to the first", second.Channels)
	}
	if d.Devices[0].Rpm != 900 || len(d.Devices) != 1 {
		t.Errorf("driver state changed through a snapshot: %+v", d.Devices[0])
	}

	// A later poll must not reach into a snapshot taken earlier
	hub.fans[0].rpm = 1200
	pollAfter(d, clock, time.Second)
	if second.Channels[0].Rpm != 900 {
		t.Errorf("earlier snapshot rpm = %d after a later poll, want 900", second.Channels[0].Rpm)
	}
}

// Run with -race: the poller and speed writes update state while the
// dashboard reads snapshots, and discovery swaps the channel map meanwhile.
func TestSnapshot_ConcurrentWithPollAndSetSpeed(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if i == 100 {
				hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
			}
			d.getDeviceData()
			d.setSpeed(map[int]byte{0: 60}, 0)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.Snapshot()
		}
	}()
	wg.Wait()

	if got := len(d.Snapshot().Channels); got != 2 {
		t.Errorf("channels = %d, want 2", got)
	}
}

// GET /api/devices/ marshals the device by reflection, so the new state must
// show up there and the unexported seam fields must not break it.
func TestDevice_JSONCarriesFreshnessAndDuty(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	d.getDevices()
	d.getDeviceData()
	d.UpdateDeviceSpeed(0, 70)

	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("unable to marshal device: %v", err)
	}
	var decoded struct {
		UpdatedAt int64 `json:"updatedAt"`
		Devices   map[string]struct {
			UpdatedAt     int64 `json:"updatedAt"`
			Duty          int   `json:"duty"`
			DutyConfirmed bool  `json:"dutyConfirmed"`
		} `json:"devices"`
	}
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unable to decode device JSON: %v", err)
	}

	now := clock.Now().UnixMilli()
	fan := decoded.Devices["0"]
	if decoded.UpdatedAt != now || fan.UpdatedAt != now {
		t.Errorf("updatedAt = %d (device) / %d (fan), want %d", decoded.UpdatedAt, fan.UpdatedAt, now)
	}
	if fan.Duty != 70 || !fan.DutyConfirmed {
		t.Errorf("fan duty = %d confirmed %v, want 70 confirmed", fan.Duty, fan.DutyConfirmed)
	}
}

// Run with -race: a profile save reads the channel map while late discovery
// swaps it. The save has to work from one consistent copy of the map.
func TestSaveDeviceProfile_ConcurrentWithDiscovery(t *testing.T) {
	useProfileDirectory(t)
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()
	d.saveDeviceProfile()

	late := []*Devices{d.newFan(1), d.newProbe(0, 2), d.newProbe(1, 3)}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i, device := range late {
			d.addDevice(i+1, device)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			d.saveDeviceProfile()
		}
	}()
	wg.Wait()

	d.saveDeviceProfile()
	if got := len(d.DeviceProfile.Labels); got != 4 {
		t.Errorf("saved labels = %d, want 4", got)
	}
}

// channelIds returns the registered channel ids in order
func channelIds(d *Device) []int {
	ids := make([]int, 0, len(d.Devices))
	for id := range d.Devices {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

func TestGetDevices_GarbageCountRegistersOnlyRealPorts(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected
	hub.fanCount = 200
	hub.probeCount = 200

	d.getDevices()

	if got := channelIds(d); !slices.Equal(got, []int{0, 2}) {
		t.Errorf("channels = %v, want [0 2]", got)
	}
}

func TestGetDeviceData_GarbageCountRegistersOnlyRealPorts(t *testing.T) {
	d, hub, clock := newTestDevice()
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	d.getDevices()

	hub.fanCount = 200
	hub.probeCount = 200
	for i := 0; i < 3; i++ {
		pollAfter(d, clock, time.Second)
	}

	if got := channelIds(d); !slices.Equal(got, []int{0, 2}) {
		t.Errorf("channels = %v, want [0 2]", got)
	}
	if got := d.Devices[2].Temperature; got != float32(31.7) {
		t.Errorf("probe temperature = %v, want 31.7 read from channel 2", got)
	}
}

func TestGetDeviceData_StatusBlipDoesNotRegister(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.getDevices()

	// One poll reports both ports connected, the next one does not
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	pollAfter(d, clock, time.Second)
	hub.fans[0].status = fanDisconnected
	hub.probes[0].status = probeMissing
	pollAfter(d, clock, time.Second)

	// A second blip later on is not the second poll in a row either
	hub.fans[0].status = fanConnected
	hub.probes[0].status = probeConnected
	pollAfter(d, clock, time.Second)

	if got := channelIds(d); len(got) != 0 {
		t.Errorf("channels = %v after single-poll blips, want none", got)
	}
	if len(hub.speedWrites) != 0 {
		t.Errorf("speed writes = %d, want 0", len(hub.speedWrites))
	}
}

func TestGetDeviceData_FailedPollBetweenDoesNotRegister(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.getDevices()

	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	pollAfter(d, clock, time.Second)
	hub.readErr = errUSB
	pollAfter(d, clock, time.Second)
	hub.readErr = nil
	pollAfter(d, clock, time.Second)

	if got := channelIds(d); len(got) != 0 {
		t.Errorf("channels = %v with a failed poll in between, want none", got)
	}
}

func TestGetDeviceData_TwoConsecutivePollsRegister(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.getDevices()

	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.probes[0] = fakeProbe{status: probeConnected, tenths: 317}
	pollAfter(d, clock, time.Second)
	if got := channelIds(d); len(got) != 0 {
		t.Fatalf("channels = %v after the first poll, want none yet", got)
	}

	pollAfter(d, clock, time.Second)
	if got := channelIds(d); !slices.Equal(got, []int{0, 2}) {
		t.Fatalf("channels = %v after the second poll, want [0 2]", got)
	}
	if d.Devices[0].Rpm != 900 || d.Devices[2].Temperature != float32(31.7) {
		t.Errorf("readings = %d RPM / %v, want 900 / 31.7 from the registering poll", d.Devices[0].Rpm, d.Devices[2].Temperature)
	}
}

// A device unplugged during the write still gets an all-zero buffer back
// from the transfer, which must not count as an acknowledgement.
func TestSetSpeed_ExitDuringWrite(t *testing.T) {
	d, hub, _ := newTestDevice()
	hub.fans[0].status = fanConnected
	d.getDevices()
	hub.onSpeedWrite = func() { d.Exit = true }

	if ok := d.setSpeed(map[int]byte{0: 60}, 0); ok {
		t.Error("setSpeed() = true although the device stopped during the write, want false")
	}
	if d.Devices[0].Duty != 60 || d.Devices[0].DutyConfirmed {
		t.Errorf("duty = %d confirmed %v, want 60 not confirmed", d.Devices[0].Duty, d.Devices[0].DutyConfirmed)
	}
}

// The speed loop starts driving a fan as soon as it is registered, so the
// default speed has to be on the wire before that, not after.
func TestGetDeviceData_LateFanDefaultSentBeforeRegistration(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.getDevices()

	registeredAtWrite := false
	hub.onSpeedWrite = func() {
		_, registeredAtWrite = d.Devices[0]
	}
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	pollAfter(d, clock, time.Second)
	pollAfter(d, clock, time.Second)

	if len(hub.speedWrites) != 1 {
		t.Fatalf("speed writes = %d, want 1 default speed", len(hub.speedWrites))
	}
	if registeredAtWrite {
		t.Error("fan was registered before its default speed was sent")
	}
	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Duty != defaultSpeedValue || !fan.DutyConfirmed || !fan.DutyAt.Equal(clock.Now()) {
		t.Errorf("fan duty = %d confirmed %v at %v, want the default %d confirmed at %v", fan.Duty, fan.DutyConfirmed, fan.DutyAt, defaultSpeedValue, clock.Now())
	}
}

func TestGetDeviceData_LateFanDefaultNotAcknowledged(t *testing.T) {
	d, hub, clock := newTestDevice()
	d.getDevices()

	// The reply to the default speed never arrives
	hub.onSpeedWrite = func() { hub.readErr = errUSB }
	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	pollAfter(d, clock, time.Second)
	pollAfter(d, clock, time.Second)
	hub.readErr = nil

	fan := channelOf(t, d.Snapshot(), 0)
	if fan.Duty != defaultSpeedValue || fan.DutyConfirmed {
		t.Errorf("fan duty = %d confirmed %v, want the default %d not confirmed", fan.Duty, fan.DutyConfirmed, defaultSpeedValue)
	}
}

func TestGetDeviceData_LateFanGetsSavedSpeedProfile(t *testing.T) {
	coolingUseProfile(t, "Stand", coolingProbeProfile())
	d, hub, _ := newTestDevice()
	d.DeviceProfile = &DeviceProfile{
		SpeedProfiles: map[int]string{0: "Stand", 1: "Deleted"},
		Labels:        map[int]string{0: "Stand fan"},
	}
	d.getDevices()

	hub.fans[0] = fakeFan{status: fanConnected, rpm: 900}
	hub.fans[1] = fakeFan{status: fanConnected, rpm: 800}
	pollUntilRegistered(d)

	if got := channelOf(t, d.Snapshot(), 0).Profile; got != "Stand" {
		t.Errorf("late fan profile = %q, want the saved \"Stand\"", got)
	}
	// A saved profile that no longer exists falls back, as at startup
	if got := channelOf(t, d.Snapshot(), 1).Profile; got != "Normal" {
		t.Errorf("late fan with a deleted profile = %q, want \"Normal\"", got)
	}
}
