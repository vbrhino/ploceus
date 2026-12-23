package kube

import "slices"

type Event struct {
	Type, Reason, Message string
	Count                 int
	InvolvedObject        struct{ Kind, Name, UID string }
	FirstTimestamp        string
	LastTimestamp         string
	EventTime             string
	Metadata              struct{ CreationTimestamp string }
	Series                *struct{ LastObservedTime string }
}

// At is when it happened last; which field holds that depends on who wrote the event.
func (e Event) At() string {
	at := max(e.LastTimestamp, e.EventTime, e.Metadata.CreationTimestamp)
	if e.Series != nil {
		at = max(at, e.Series.LastObservedTime)
	}
	return at
}

// Events gives the newest first.
func (k Cluster) Events() ([]Event, error) {
	var l struct{ Items []Event }
	err := k.Get(&l, "events")
	slices.SortStableFunc(l.Items, func(a, b Event) int {
		switch {
		case a.At() > b.At():
			return -1
		case a.At() < b.At():
			return 1
		}
		return 0
	})
	return l.Items, err
}
