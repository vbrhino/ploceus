// Package visit wakes an environment whose address somebody opens.
package visit

const (
	HostsMap = "ploceus-door-hosts" // written by the waker: which hosts sleep
	HostsKey = "hosts"
	AsksMap  = "ploceus-door-asks" // written by the door: environment -> when somebody asked
)

// The states of a host.
const (
	Asleep   = "asleep"
	Queued   = "queued"
	Starting = "starting"
	Slow     = "slow" // starts for longer than a start takes
)

// Host is what the door knows of one.
type Host struct {
	Environment string `json:"environment"`
	State       string `json:"state"`
}
