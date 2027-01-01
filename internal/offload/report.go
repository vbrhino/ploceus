package offload

// KeptNothing is the line of an exec follow that leaves the folder of the run to another process, so that its object
// has no tests, reports or log.
func KeptNothing(run string) string {
	return "another ploceus on this machine follows run " + run + ": this follow keeps nothing"
}

// RunReport is what --json gives of a run. T is the type of the texts that somebody else can have written, so that a
// reader of the object can give them a mark.
type RunReport[T ~string] struct {
	ID          string       `json:"id,omitempty"`
	Environment string       `json:"environment"`
	State       string       `json:"state"`
	Exit        int          `json:"exit"`
	Reason      T            `json:"reason"`
	Seconds     *int64       `json:"seconds,omitempty"`
	Tests       *RunTests[T] `json:"tests,omitempty"`
	Reports     string       `json:"reports,omitempty"`
	Log         string       `json:"log,omitempty"`
}

// RunTests is what the reports of a run say of its tests.
type RunTests[T ~string] struct {
	Ran      int             `json:"ran"`
	Failed   int             `json:"failed"`
	Skipped  int             `json:"skipped"`
	Failures []RunFailure[T] `json:"failures"`
	Remarks  []T             `json:"remarks"`
}

// RunFailure is a test that failed.
type RunFailure[T ~string] struct {
	Suite T `json:"suite"`
	Name  T `json:"name"`
	Why   T `json:"why"`
}
