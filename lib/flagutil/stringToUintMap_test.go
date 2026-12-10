package flagutil

import (
	"testing"
)

func TestStringToUintMap(t *testing.T) {
	var m StringToUintMap
	if err := m.Set("GetUpdates:4,GetMachineInfo:0"); err != nil {
		t.Fatal(err)
	}
	if m["GetUpdates"] != 4 || m["GetMachineInfo"] != 0 || len(m) != 2 {
		t.Errorf("unexpected map: %v", m)
	}
	if got := m.String(); got != "GetMachineInfo:0,GetUpdates:4" {
		t.Errorf("String() = %q", got)
	}
	for _, value := range []string{"GetUpdates", "GetUpdates:-1", "a:1:2"} {
		if err := m.Set(value); err == nil {
			t.Errorf("Set(%q) did not fail", value)
		}
	}
}
