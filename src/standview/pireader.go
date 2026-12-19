package standview

// Package: standview
// License: GPL-3.0 or later

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PiHwmonRoot is where Linux lists hardware monitoring devices.
const PiHwmonRoot = "/sys/class/hwmon"

const (
	piCpuDevice = "cpu_thermal" // temp1_input, millidegrees Celsius
	piFanDevice = "pwmfan"      // fan1_input, RPM; pwm1, 0-255
	piPwmMax    = 255

	// Anything outside these is a broken read, not a reading.
	piTempMinMilli = -40000
	piTempMaxMilli = 150000
	piRpmMax       = 30000
)

// PiReading is one pass over the Raspberry Pi's own sensors. A nil value was
// not readable in this pass; a fan speed of 0 is a real reading.
type PiReading struct {
	Host   bool     // a cpu_thermal or pwmfan device exists, readable or not
	TempC  *float64 // CPU temperature, one decimal
	Rpm    *int
	PwmRaw *int // 0-255
}

// PiReader reads the Pi's CPU temperature and fan from hwmon. It only ever
// reads files. It is not safe for concurrent use.
type PiReader struct {
	root string
	dirs map[string]string // device name -> directory it was last found in
}

// NewPiReader returns a reader for the hwmon tree at root.
func NewPiReader(root string) *PiReader {
	return &PiReader{root: root, dirs: map[string]string{}}
}

// Read makes one pass. ok is false when no value could be read at all, as on
// a host that has neither device. Host is set either way when a device is
// there.
func (r *PiReader) Read() (reading PiReading, ok bool) {
	if dir, found := r.find(piCpuDevice); found {
		reading.Host = true
		milli, valid := readInt(filepath.Join(dir, "temp1_input"))
		if valid && milli >= piTempMinMilli && milli <= piTempMaxMilli {
			temp := math.Round(float64(milli)/100) / 10
			reading.TempC = &temp
		}
	}

	if dir, found := r.find(piFanDevice); found {
		reading.Host = true
		if rpm, valid := readInt(filepath.Join(dir, "fan1_input")); valid && rpm >= 0 && rpm <= piRpmMax {
			reading.Rpm = &rpm
		}
		if pwm, valid := readInt(filepath.Join(dir, "pwm1")); valid && pwm >= 0 && pwm <= piPwmMax {
			reading.PwmRaw = &pwm
		}
	}

	ok = reading.TempC != nil || reading.Rpm != nil || reading.PwmRaw != nil
	return reading, ok
}

// find returns the directory of the hwmon device with the given name. The
// hwmonN numbers change across boots and driver reloads, so a directory is
// trusted only while its name file still says the same.
func (r *PiReader) find(device string) (string, bool) {
	if dir, cached := r.dirs[device]; cached {
		if hwmonName(dir) == device {
			return dir, true
		}
		delete(r.dirs, device)
	}

	entries, err := os.ReadDir(r.root)
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		dir := filepath.Join(r.root, entry.Name())
		if hwmonName(dir) == device {
			r.dirs[device] = dir
			return dir, true
		}
	}
	return "", false
}

func hwmonName(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "name"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func readInt(path string) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, false
	}
	return value, true
}
