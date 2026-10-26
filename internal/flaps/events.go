package flaps

// MachineEvent is one entry of a machine's event history (the spec's
// MachineEvent). Timestamp is in Unix milliseconds.
type MachineEvent struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	Source    string `json:"source"`
	Timestamp int64  `json:"timestamp"`
}

// The event types mudflaps records: the operation that brought the machine to
// the event's status, or "exit" when its main process ended on its own.
const (
	EventLaunch  = "launch"
	EventStart   = "start"
	EventStop    = "stop"
	EventRestart = "restart"
	EventSuspend = "suspend"
	EventUpdate  = "update"
	EventExit    = "exit"
)

// EventSourceFlyd is the source of events a backend records: the component
// that runs the machine, as flyd does on Fly.
const EventSourceFlyd = "flyd"

// MaxMachineEvents bounds how many events a machine keeps.
const MaxMachineEvents = 20

// AddEvent records ev as the machine's newest event. Events are kept newest
// first, as flaps lists them, and only the latest MaxMachineEvents survive.
func (m *Machine) AddEvent(ev MachineEvent) {
	m.Events = append([]MachineEvent{ev}, m.Events...)
	if len(m.Events) > MaxMachineEvents {
		m.Events = m.Events[:MaxMachineEvents]
	}
}
