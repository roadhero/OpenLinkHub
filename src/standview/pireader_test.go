package standview

import (
	"os"
	"path/filepath"
	"testing"
)

// hwmonTree is a hand-built copy of /sys/class/hwmon in a temp directory.
type hwmonTree struct {
	t    *testing.T
	root string
}

func newHwmonTree(t *testing.T) *hwmonTree {
	t.Helper()
	return &hwmonTree{t: t, root: t.TempDir()}
}

// device creates hwmon<index> with the given name and files.
func (h *hwmonTree) device(index string, name string, files map[string]string) {
	h.t.Helper()
	dir := filepath.Join(h.root, "hwmon"+index)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatalf("mkdir: %v", err)
	}
	h.write(index, "name", name+"\n")
	for file, content := range files {
		h.write(index, file, content)
	}
}

func (h *hwmonTree) write(index string, file string, content string) {
	h.t.Helper()
	path := filepath.Join(h.root, "hwmon"+index, file)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		h.t.Fatalf("write %s: %v", path, err)
	}
}

func (h *hwmonTree) remove(index string) {
	h.t.Helper()
	if err := os.RemoveAll(filepath.Join(h.root, "hwmon"+index)); err != nil {
		h.t.Fatalf("remove: %v", err)
	}
}

// newPiTree is the layout measured on the Pi: cpu_thermal and pwmfan among
// unrelated devices, some of which also have a temp1_input.
func newPiTree(t *testing.T) *hwmonTree {
	tree := newHwmonTree(t)
	tree.device("0", "cpu_thermal", map[string]string{"temp1_input": "57850\n"})
	tree.device("1", "rpi_volt", map[string]string{"in0_input": "5000\n"})
	tree.device("2", "rp1_adc", map[string]string{"temp1_input": "47918\n"})
	tree.device("3", "pwmfan", map[string]string{"fan1_input": "841\n", "pwm1": "75\n", "pwm1_enable": "1\n"})
	tree.device("4", "hidpp_battery_8", nil)
	return tree
}

func wantPiReading(t *testing.T, got PiReading, tempC float64, rpm int, pwm int) {
	t.Helper()
	if got.TempC == nil || *got.TempC != tempC {
		t.Fatalf("tempC = %v, want %v", got.TempC, tempC)
	}
	if got.Rpm == nil || *got.Rpm != rpm {
		t.Fatalf("rpm = %v, want %d", got.Rpm, rpm)
	}
	if got.PwmRaw == nil || *got.PwmRaw != pwm {
		t.Fatalf("pwm = %v, want %d", got.PwmRaw, pwm)
	}
}

func TestPiReaderFindsDevicesByName(t *testing.T) {
	tree := newPiTree(t)
	reading, ok := NewPiReader(tree.root).Read()
	if !ok {
		t.Fatal("Read reported nothing readable")
	}
	// 57850 millidegrees rounds to one decimal; rp1_adc's 47.9 is not the CPU.
	wantPiReading(t, reading, 57.9, 841, 75)
}

func TestPiReaderFollowsChangedIndices(t *testing.T) {
	tree := newPiTree(t)
	reader := NewPiReader(tree.root)
	if _, ok := reader.Read(); !ok {
		t.Fatal("first Read reported nothing readable")
	}

	// As after a reboot or a driver reload: same devices, other numbers, and
	// an unrelated device now sits where the fan was.
	tree.remove("0")
	tree.remove("3")
	tree.device("3", "rp1_adc", map[string]string{"temp1_input": "40000\n"})
	tree.device("7", "pwmfan", map[string]string{"fan1_input": "1200\n", "pwm1": "128\n"})
	tree.device("9", "cpu_thermal", map[string]string{"temp1_input": "61000\n"})

	reading, ok := reader.Read()
	if !ok {
		t.Fatal("Read after the change reported nothing readable")
	}
	wantPiReading(t, reading, 61.0, 1200, 128)
}

func TestPiReaderValidZeroRpmIsAReading(t *testing.T) {
	tree := newPiTree(t)
	tree.write("3", "fan1_input", "0\n")
	tree.write("3", "pwm1", "0\n")

	reading, ok := NewPiReader(tree.root).Read()
	if !ok {
		t.Fatal("Read reported nothing readable")
	}
	wantPiReading(t, reading, 57.9, 0, 0)
}

func TestPiReaderWithoutFanDevice(t *testing.T) {
	tree := newPiTree(t)
	tree.remove("3")

	reading, ok := NewPiReader(tree.root).Read()
	if !ok {
		t.Fatal("the temperature alone is a reading")
	}
	if reading.TempC == nil || *reading.TempC != 57.9 {
		t.Fatalf("tempC = %v, want 57.9", reading.TempC)
	}
	if reading.Rpm != nil || reading.PwmRaw != nil {
		t.Fatalf("reading = %+v, want no fan and nulls", reading)
	}
}

func TestPiReaderUnreadableValuesAreNull(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		content string
	}{
		{"empty tach", "fan1_input", ""},
		{"garbage tach", "fan1_input", "n/a\n"},
		{"negative tach", "fan1_input", "-1\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tree := newPiTree(t)
			tree.write("3", test.file, test.content)

			reading, ok := NewPiReader(tree.root).Read()
			if !ok {
				t.Fatal("the other values are still a reading")
			}
			if reading.Rpm != nil {
				t.Fatalf("rpm = %d, want null", *reading.Rpm)
			}
			if reading.PwmRaw == nil || *reading.PwmRaw != 75 {
				t.Fatalf("reading = %+v, want pwm 75", reading)
			}
		})
	}

	t.Run("pwm out of range", func(t *testing.T) {
		tree := newPiTree(t)
		tree.write("3", "pwm1", "256\n")
		reading, _ := NewPiReader(tree.root).Read()
		if reading.PwmRaw != nil {
			t.Fatalf("pwm = %d, want null", *reading.PwmRaw)
		}
	})

	t.Run("garbage temperature", func(t *testing.T) {
		tree := newPiTree(t)
		tree.write("0", "temp1_input", "\n")
		reading, ok := NewPiReader(tree.root).Read()
		if !ok || reading.TempC != nil {
			t.Fatalf("reading = %+v ok %v, want a null temperature and the fan values", reading, ok)
		}
	})
}

func TestPiReaderOnAHostWithoutTheDevices(t *testing.T) {
	t.Run("other devices only", func(t *testing.T) {
		tree := newHwmonTree(t)
		tree.device("0", "coretemp", map[string]string{"temp1_input": "40000\n"})
		tree.device("1", "nvme", map[string]string{"temp1_input": "35000\n"})
		if reading, ok := NewPiReader(tree.root).Read(); ok {
			t.Fatalf("Read = %+v, want nothing readable", reading)
		}
	})

	t.Run("no hwmon directory", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "missing")
		if reading, ok := NewPiReader(root).Read(); ok {
			t.Fatalf("Read = %+v, want nothing readable", reading)
		}
	})
}

func TestPiReaderNeverWrites(t *testing.T) {
	tree := newPiTree(t)
	reader := NewPiReader(tree.root)
	reader.Read()
	reader.Read()

	for file, want := range map[string]string{"pwm1": "75\n", "pwm1_enable": "1\n", "fan1_input": "841\n"} {
		got, err := os.ReadFile(filepath.Join(tree.root, "hwmon3", file))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want it untouched", file, got, err)
		}
	}
}

// A value no Pi can produce is a broken read, not a reading: it must not be
// shown and must not raise a temperature or fan fault.
func TestPiReaderRejectsImplausibleValues(t *testing.T) {
	tests := []struct {
		name     string
		index    string
		file     string
		content  string
		wantTemp bool
		wantRpm  bool
	}{
		{"temperature below -40", "0", "temp1_input", "-40001\n", false, true},
		{"temperature above 150", "0", "temp1_input", "150001\n", false, true},
		{"temperature at -40", "0", "temp1_input", "-40000\n", true, true},
		{"temperature at 150", "0", "temp1_input", "150000\n", true, true},
		{"tach above 30000", "3", "fan1_input", "30001\n", true, false},
		{"tach at 30000", "3", "fan1_input", "30000\n", true, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tree := newPiTree(t)
			tree.write(test.index, test.file, test.content)

			reading, _ := NewPiReader(tree.root).Read()
			if (reading.TempC != nil) != test.wantTemp {
				t.Fatalf("tempC = %v, want readable %v", reading.TempC, test.wantTemp)
			}
			if (reading.Rpm != nil) != test.wantRpm {
				t.Fatalf("rpm = %v, want readable %v", reading.Rpm, test.wantRpm)
			}
		})
	}
}

func TestPiReaderReportsThePiHost(t *testing.T) {
	t.Run("devices present but unreadable", func(t *testing.T) {
		tree := newHwmonTree(t)
		tree.device("0", "cpu_thermal", nil)
		tree.device("1", "pwmfan", map[string]string{"fan1_input": "", "pwm1": "x\n"})
		reading, ok := NewPiReader(tree.root).Read()
		if ok || !reading.Host {
			t.Fatalf("reading = %+v ok %v, want a Pi host with nothing readable", reading, ok)
		}
	})

	t.Run("fan device only", func(t *testing.T) {
		tree := newHwmonTree(t)
		tree.device("4", "pwmfan", map[string]string{"fan1_input": "900\n", "pwm1": "80\n"})
		reading, ok := NewPiReader(tree.root).Read()
		if !ok || !reading.Host {
			t.Fatalf("reading = %+v ok %v, want a Pi host with fan values", reading, ok)
		}
	})

	t.Run("neither device", func(t *testing.T) {
		tree := newHwmonTree(t)
		tree.device("0", "coretemp", map[string]string{"temp1_input": "40000\n"})
		reading, ok := NewPiReader(tree.root).Read()
		if ok || reading.Host {
			t.Fatalf("reading = %+v ok %v, want no Pi host", reading, ok)
		}
	})
}
