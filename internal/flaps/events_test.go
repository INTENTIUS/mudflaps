package flaps

import (
	"fmt"
	"testing"
)

func TestAddEventKeepsNewestFirstAndBounded(t *testing.T) {
	var m Machine
	for i := range MaxMachineEvents + 5 {
		m.AddEvent(MachineEvent{ID: fmt.Sprint(i), Type: EventStart})
	}
	if len(m.Events) != MaxMachineEvents {
		t.Fatalf("kept %d events, want %d", len(m.Events), MaxMachineEvents)
	}
	if m.Events[0].ID != fmt.Sprint(MaxMachineEvents+4) || m.Events[MaxMachineEvents-1].ID != "5" {
		t.Fatalf("events = %v…%v, want the newest first and the oldest dropped", m.Events[0], m.Events[MaxMachineEvents-1])
	}
}
