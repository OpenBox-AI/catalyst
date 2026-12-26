package lms

import "testing"

func TestJevGPUThermalSignal(t *testing.T) {
	if level := jevThermalLevel(); level < 0 || level > 4 {
		t.Fatalf("cannot read macOS thermal pressure: %d", level)
	}
}
