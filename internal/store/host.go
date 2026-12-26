package store

import "github.com/intentius/mudflaps/internal/flaps"

// HostSource says who set a host status. The store keeps what each source
// said about every machine and volume, and reports the status that wins in
// their host_status field.
type HostSource int

const (
	// Observed is what the backend sees of a host.
	Observed HostSource = iota
	// Injected is what a client set through mudflaps' control routes. It
	// always wins over what the backend observes.
	Injected
)

// hostStatus is what each source said about one machine's or volume's host;
// "" means that source said nothing.
type hostStatus struct {
	injected, observed flaps.HostStatus
}

func machineHostKey(id string) string { return "machine/" + id }
func volumeHostKey(id string) string  { return "volume/" + id }

// effectiveHost is the status a machine or volume reports: the injected one,
// else the backend's view of every host when that is not ok, else its view of
// this host, else ok. Callers must hold s.mu.
func (s *Store) effectiveHost(h hostStatus) flaps.HostStatus {
	switch {
	case h.injected != "":
		return h.injected
	case s.allHosts != "" && s.allHosts != flaps.HostStatusOK:
		return s.allHosts
	case h.observed != "":
		return h.observed
	}
	return flaps.HostStatusOK
}

// setHost records what src says about a host; "" forgets it. Callers must
// hold s.mu.
func (e *appEntry) setHost(key string, src HostSource, status flaps.HostStatus) hostStatus {
	h := e.hosts[key]
	if src == Injected {
		h.injected = status
	} else {
		h.observed = status
	}
	if h == (hostStatus{}) {
		delete(e.hosts, key)
	} else {
		e.hosts[key] = h
	}
	return h
}

// SetMachineHostStatus records the machine's host status as src sees it (""
// forgets what src said) and returns the machine, whose host_status is now
// the status that wins.
func (s *Store) SetMachineHostStatus(app, id string, src HostSource, status flaps.HostStatus) (flaps.Machine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.lookup(app, id)
	if err != nil {
		return flaps.Machine{}, err
	}
	m.HostStatus = s.effectiveHost(s.apps[app].setHost(machineHostKey(id), src, status))
	return *cloneMachine(m), nil
}

// SetVolumeHostStatus is SetMachineHostStatus for a volume.
func (s *Store) SetVolumeHostStatus(app, id string, src HostSource, status flaps.HostStatus) (flaps.Volume, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.lookupVolume(app, id)
	if err != nil {
		return flaps.Volume{}, err
	}
	v.HostStatus = s.effectiveHost(s.apps[app].setHost(volumeHostKey(id), src, status))
	return *cloneVolume(v), nil
}

// SetAllHostsStatus records the backend's view of every host at once — say, a
// daemon that stopped answering. While it is not ok it wins over what the
// backend observed of each host (injected statuses still win over it), and it
// applies to machines and volumes created meanwhile.
func (s *Store) SetAllHostsStatus(status flaps.HostStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == s.allHosts {
		return
	}
	s.allHosts = status
	for _, e := range s.apps {
		for id, m := range e.machines {
			m.HostStatus = s.effectiveHost(e.hosts[machineHostKey(id)])
		}
		for id, v := range e.volumes {
			v.HostStatus = s.effectiveHost(e.hosts[volumeHostKey(id)])
		}
	}
}
