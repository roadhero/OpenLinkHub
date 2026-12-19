package temperatures

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A probe profile as written before the hysteresis and fallbackFans fields existed.
const profileJSONWithoutCoolingOptions = `{
    "sensor": 4,
    "zeroRpm": false,
    "profiles": [
        {"id": 1, "min": 0, "max": 30, "mode": 0, "fans": 30, "pump": 50},
        {"id": 2, "min": 30, "max": 60, "mode": 0, "fans": 60, "pump": 70}
    ],
    "points": {
        "0": [{"x": 0, "y": 50}, {"x": 60, "y": 70}],
        "1": [{"x": 0, "y": 30}, {"x": 60, "y": 60}]
    },
    "device": "SERIAL0001",
    "hwmonDevice": "",
    "temperatureInputId": "",
    "channelId": 2,
    "linear": false,
    "gpuIndex": 0,
    "sensorString": "",
    "Hidden": false,
    "Internal": false
}`

// useTemporaryProfileStore points the package at an empty profile folder for one test.
func useTemporaryProfileStore(t *testing.T) string {
	t.Helper()
	oldLocation, oldProfiles, oldTemperatures := location, profiles, temperatures
	t.Cleanup(func() {
		location, profiles, temperatures = oldLocation, oldProfiles, oldTemperatures
	})

	dir := t.TempDir()
	location = dir + string(filepath.Separator)
	profiles = map[string]TemperatureProfileData{}
	temperatures = &Temperatures{Profiles: profiles}
	return dir
}

func TestProfileJSON_OldFileDecodesToZeroFields(t *testing.T) {
	var profile TemperatureProfileData
	if err := json.Unmarshal([]byte(profileJSONWithoutCoolingOptions), &profile); err != nil {
		t.Fatalf("decode old profile: %v", err)
	}
	if profile.Hysteresis != 0 || profile.FallbackFans != 0 {
		t.Fatalf("old profile decoded to hysteresis %v fallbackFans %d, want both zero", profile.Hysteresis, profile.FallbackFans)
	}
	if profile.Sensor != SensorTypeTemperatureProbe || profile.ChannelId != 2 || profile.Device != "SERIAL0001" {
		t.Fatalf("old profile fields changed: %+v", profile)
	}
	if len(profile.Profiles) != 2 || len(profile.Points[1]) != 2 {
		t.Fatalf("old profile curve changed: %+v", profile)
	}
}

func TestProfileJSON_OldFileLoadsFromDisk(t *testing.T) {
	dir := useTemporaryProfileStore(t)
	if err := os.WriteFile(filepath.Join(dir, "OldProbe.json"), []byte(profileJSONWithoutCoolingOptions), 0o644); err != nil {
		t.Fatalf("write old profile: %v", err)
	}

	LoadUserProfiles(profiles)

	profile := GetTemperatureProfile("OldProbe")
	if profile == nil {
		t.Fatal("old profile was not loaded")
	}
	if profile.Hysteresis != 0 || profile.FallbackFans != 0 {
		t.Fatalf("old profile loaded with hysteresis %v fallbackFans %d, want both zero", profile.Hysteresis, profile.FallbackFans)
	}
}

func TestProfileJSON_RoundTrip(t *testing.T) {
	original := TemperatureProfileData{
		Sensor:       SensorTypeTemperatureProbe,
		Device:       "SERIAL0001",
		ChannelId:    2,
		Hysteresis:   2.5,
		FallbackFans: 100,
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var keys map[string]json.RawMessage
	if err = json.Unmarshal(encoded, &keys); err != nil {
		t.Fatalf("decode keys: %v", err)
	}
	if string(keys["hysteresis"]) != "2.5" || string(keys["fallbackFans"]) != "100" {
		t.Fatalf("encoded keys hysteresis=%s fallbackFans=%s, want 2.5 and 100", keys["hysteresis"], keys["fallbackFans"])
	}

	var decoded TemperatureProfileData
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Hysteresis != 2.5 || decoded.FallbackFans != 100 {
		t.Fatalf("round trip gave hysteresis %v fallbackFans %d, want 2.5 and 100", decoded.Hysteresis, decoded.FallbackFans)
	}
}

func TestValidCoolingOptions(t *testing.T) {
	tests := []struct {
		name         string
		sensor       uint8
		hysteresis   float32
		fallbackFans uint16
		want         bool
	}{
		{name: "both omitted", sensor: SensorTypeTemperatureProbe, hysteresis: 0, fallbackFans: 0, want: true},
		{name: "typical", sensor: SensorTypeTemperatureProbe, hysteresis: 2, fallbackFans: 100, want: true},
		{name: "hysteresis upper bound", sensor: SensorTypeTemperatureProbe, hysteresis: 10, fallbackFans: 0, want: true},
		{name: "hysteresis above range", sensor: SensorTypeTemperatureProbe, hysteresis: 10.5, fallbackFans: 0, want: false},
		{name: "hysteresis negative", sensor: SensorTypeTemperatureProbe, hysteresis: -0.5, fallbackFans: 0, want: false},
		{name: "fallback lower bound", sensor: SensorTypeTemperatureProbe, hysteresis: 0, fallbackFans: 20, want: true},
		{name: "fallback below range", sensor: SensorTypeTemperatureProbe, hysteresis: 0, fallbackFans: 19, want: false},
		{name: "fallback above range", sensor: SensorTypeTemperatureProbe, hysteresis: 0, fallbackFans: 101, want: false},
		{name: "both omitted on a CPU profile", sensor: SensorTypeCPU, hysteresis: 0, fallbackFans: 0, want: true},
		{name: "hysteresis on a CPU profile", sensor: SensorTypeCPU, hysteresis: 2, fallbackFans: 0, want: true},
		{name: "fallback on a CPU profile", sensor: SensorTypeCPU, hysteresis: 0, fallbackFans: 100, want: false},
		{name: "fallback on a global temperature profile", sensor: SensorTypeGlobalTemperature, hysteresis: 0, fallbackFans: 60, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidCoolingOptions(tt.sensor, tt.hysteresis, tt.fallbackFans); got != tt.want {
				t.Fatalf("ValidCoolingOptions(%d, %v, %d) = %v, want %v", tt.sensor, tt.hysteresis, tt.fallbackFans, got, tt.want)
			}
		})
	}
}

func TestAddTemperatureProfile_StoresCoolingOptions(t *testing.T) {
	dir := useTemporaryProfileStore(t)

	created := AddTemperatureProfile(&NewTemperatureProfile{
		Profile:      "StandProbe",
		DeviceId:     "SERIAL0001",
		Sensor:       SensorTypeTemperatureProbe,
		ChannelId:    2,
		Hysteresis:   2,
		FallbackFans: 100,
	})
	if !created {
		t.Fatal("AddTemperatureProfile returned false")
	}

	profile := GetTemperatureProfile("StandProbe")
	if profile == nil {
		t.Fatal("profile was not stored")
	}
	if profile.Hysteresis != 2 || profile.FallbackFans != 100 {
		t.Fatalf("stored hysteresis %v fallbackFans %d, want 2 and 100", profile.Hysteresis, profile.FallbackFans)
	}

	saved, err := os.ReadFile(filepath.Join(dir, "StandProbe.json"))
	if err != nil {
		t.Fatalf("read saved profile: %v", err)
	}
	var onDisk TemperatureProfileData
	if err = json.Unmarshal(saved, &onDisk); err != nil {
		t.Fatalf("decode saved profile: %v", err)
	}
	if onDisk.Hysteresis != 2 || onDisk.FallbackFans != 100 {
		t.Fatalf("saved hysteresis %v fallbackFans %d, want 2 and 100", onDisk.Hysteresis, onDisk.FallbackFans)
	}
}

func TestAddTemperatureProfile_OmittedCoolingOptionsStayZero(t *testing.T) {
	useTemporaryProfileStore(t)

	created := AddTemperatureProfile(&NewTemperatureProfile{
		Profile:   "PlainProbe",
		DeviceId:  "SERIAL0001",
		Sensor:    SensorTypeTemperatureProbe,
		ChannelId: 2,
	})
	if !created {
		t.Fatal("AddTemperatureProfile returned false")
	}

	profile := GetTemperatureProfile("PlainProbe")
	if profile == nil {
		t.Fatal("profile was not stored")
	}
	if profile.Hysteresis != 0 || profile.FallbackFans != 0 {
		t.Fatalf("stored hysteresis %v fallbackFans %d, want both zero", profile.Hysteresis, profile.FallbackFans)
	}
	if profile.ChannelId != 2 || profile.Device != "SERIAL0001" || len(profile.Points[1]) == 0 {
		t.Fatalf("profile created without cooling options changed shape: %+v", profile)
	}
}

func TestAddTemperatureProfile_StaticKeepsCoolingOptions(t *testing.T) {
	useTemporaryProfileStore(t)

	created := AddTemperatureProfile(&NewTemperatureProfile{
		Profile:      "StaticProbe",
		Static:       true,
		Hysteresis:   1,
		FallbackFans: 60,
	})
	if !created {
		t.Fatal("AddTemperatureProfile returned false")
	}

	profile := GetTemperatureProfile("StaticProbe")
	if profile == nil {
		t.Fatal("profile was not stored")
	}
	if profile.Hysteresis != 1 || profile.FallbackFans != 60 {
		t.Fatalf("stored hysteresis %v fallbackFans %d, want 1 and 60", profile.Hysteresis, profile.FallbackFans)
	}
}
