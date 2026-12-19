package standview

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const fixtureDir = "../../static/stand/fixtures"

// fixtureBody is the API response body the page reads: the server's response
// envelope with a Status in data.
type fixtureBody struct {
	Code   int    `json:"code"`
	Status int    `json:"status"`
	Data   Status `json:"data"`
}

var wantFixtures = []string{
	"both-faults",
	"controller-offline",
	"curve-on-cpu",
	"curve-on-cpu-fault",
	"fan-no-signal",
	"fan-stalled",
	"manual",
	"max-width",
	"no-pi",
	"normal",
	"pi-cpu-no-reading",
	"pi-fan-idle",
	"pi-fan-stalled",
	"pi-hot",
	"pi-no-fan-signal",
	"pi-stale",
	"pi-unavailable",
	"pi-warm",
	"probe-missing",
	"probe-recovering",
	"probe-unavailable",
	"probe-unfitted",
	"restart-gap",
	"stale",
	"starting",
}

// TestFixturesMatchStatusContract keeps the page fixtures and the API from
// drifting apart: every fixture must decode into Status with no unknown
// field, and carry every field Status has.
func TestFixturesMatchStatusContract(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(fixtureDir, "*.json"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	names := make([]string, 0, len(paths))
	for _, path := range paths {
		names = append(names, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(wantFixtures, ",") {
		t.Fatalf("fixtures = %v, want %v", names, wantFixtures)
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(fixtureDir, name+".json"))
			if err != nil {
				t.Fatalf("read: %v", err)
			}

			var body fixtureBody
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}

			if body.Code != 200 || body.Status != 1 {
				t.Errorf("envelope code %d status %d, want 200 and 1", body.Code, body.Status)
			}
			status := body.Data
			if status.V != statusVersion {
				t.Errorf("v = %d, want %d", status.V, statusVersion)
			}
			if status.Mode != ModeAutomatic && status.Mode != ModeManual {
				t.Errorf("mode = %q", status.Mode)
			}
			if status.Faults == nil {
				t.Error("faults must be an array, not null")
			}
			for _, fault := range status.Faults {
				if !knownFault(fault) {
					t.Errorf("unknown fault %q", fault)
				}
			}
			switch status.Duty.Source {
			case SourceCurve, SourceManual, SourceFallback, SourceStartup:
			default:
				t.Errorf("duty.source = %q", status.Duty.Source)
			}
			if status.History.StepMs != historyStep.Milliseconds() {
				t.Errorf("history.stepMs = %d", status.History.StepMs)
			}
			if len(status.History.TempC) != HistoryBuckets {
				t.Errorf("history.tempC has %d entries, want %d", len(status.History.TempC), HistoryBuckets)
			}

			// Only the fixture for a host without the Pi's sensors has no pi.
			if (status.Pi == nil) != (name == "no-pi") {
				t.Fatalf("pi present = %v", status.Pi != nil)
			}
			if pi := status.Pi; pi != nil {
				if pi.Faults == nil {
					t.Error("pi.faults must be an array, not null")
				}
				for _, fault := range pi.Faults {
					if !knownPiFault(fault) {
						t.Errorf("unknown pi fault %q", fault)
					}
				}
				if (pi.Pwm.Raw == nil) != (pi.Pwm.Percent == nil) {
					t.Errorf("pi.pwm = %+v, raw and percent must be known together", pi.Pwm)
				}
				if pi.Pwm.Raw != nil && *pi.Pwm.Percent != (*pi.Pwm.Raw*100+piPwmMax/2)/piPwmMax {
					t.Errorf("pi.pwm percent %d does not follow from raw %d", *pi.Pwm.Percent, *pi.Pwm.Raw)
				}
			}

			// Re-encoding must give back the same document: a field missing
			// from the fixture would show up here as an added null or zero.
			var want, got interface{}
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("unmarshal fixture: %v", err)
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatalf("unmarshal encoded: %v", err)
			}
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if !bytes.Equal(wantJSON, gotJSON) {
				t.Errorf("fixture does not round-trip through Status\nfixture: %s\nstatus:  %s", wantJSON, gotJSON)
			}
		})
	}
}

func knownFault(name string) bool {
	switch name {
	case FaultControllerOffline, FaultStarting, FaultProbeUnavailable,
		FaultFanStalled, FaultFanNoSignal, FaultDataStale:
		return true
	}
	return false
}

func knownPiFault(name string) bool {
	switch name {
	case FaultPiUnavailable, FaultPiCpuHot, FaultPiCpuNoReading, FaultPiFanStalled, FaultPiFanNoSignal, FaultPiCpuWarm:
		return true
	}
	return false
}
