package flaps

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Health-check statuses, as Consul names them.
const (
	CheckPassing  = "passing"
	CheckWarning  = "warning"
	CheckCritical = "critical"
)

// CheckStatus is the state of one health check on a machine (the spec's
// CheckStatus; fly-go's MachineCheckStatus).
type CheckStatus struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Output    string `json:"output,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// checkStatuses derives the checks a machine reports from its config: the
// top-level config.checks by name (sorted), then each service's checks as
// "servicecheck-NN-<type>-<port>" — the prefix is the one fly-go relies on to
// tell service checks apart. mudflaps runs no check: they pass while the
// machine is started and stay in warning, the state of a check that has not
// run yet, otherwise.
func checkStatuses(c *MachineConfig, state MachineState, updatedAt string) []CheckStatus {
	if c == nil {
		return nil
	}
	status := CheckWarning
	if state == StateStarted {
		status = CheckPassing
	}
	var out []CheckStatus
	var named map[string]json.RawMessage
	if json.Unmarshal(c.Extra["checks"], &named) == nil {
		names := make([]string, 0, len(named))
		for name := range named {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			out = append(out, CheckStatus{Name: name, Status: status, UpdatedAt: updatedAt})
		}
	}
	n := 0
	for _, svc := range c.Services {
		var checks []struct {
			Type string `json:"type"`
			Port int    `json:"port"`
		}
		if json.Unmarshal(svc.Extra["checks"], &checks) != nil {
			continue
		}
		for _, chk := range checks {
			typ := strings.ToLower(chk.Type)
			if typ == "" {
				typ = "tcp"
			}
			port := chk.Port
			if port == 0 {
				port = svc.InternalPort
			}
			out = append(out, CheckStatus{
				Name:      fmt.Sprintf("servicecheck-%02d-%s-%d", n, typ, port),
				Status:    status,
				UpdatedAt: updatedAt,
			})
			n++
		}
	}
	return out
}
