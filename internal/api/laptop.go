package api

// Laptop is what only the machine of the person who asks can do. The server has none.
type Laptop interface {
	Catalog() ([]Item, error) // with why one can't be deployed from here
	// KnowsRef says whether git on this machine knows that name in the checkout of that repository. It answers before a
	// job starts, so what nobody can deploy is refused without one.
	KnowsRef(repo, ref string) error
	Local(ns string) Local
	Connect(ns string, on bool) error
	// Start runs a deploy or a destroy of a repository in a process of its own, with extra arguments. It gives the id of the job.
	Start(ns, repo, kind string, extra ...string) (string, error)
	Jobs() []Job
	JobLog(id string, from int) (JobLog, error)
	// Cancel asks a job to stop after the step it is in.
	Cancel(ns, id string) error
	DeployLog(ns, repo string) string // empty when there was none here
}

// Item is one repository of the catalog.
type Item struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Owner       string   `json:"owner"`
	Repository  string   `json:"repository"`
	Needs       []string `json:"needs"`
	Version     string   `json:"version"`
	Branch      string   `json:"branch,omitempty" doc:"the branch to deploy when nobody names one: that of the catalog of the server, else what the checkout has as its own"`
	Blocker     string   `json:"blocker"`
	Teams       []string `json:"teams,omitempty" doc:"on the server: the teams that may deploy it, or all; who is no global admin gets all and their own"`
}

// Organisation is one of those whose public repositories the server lists in the catalog, for every team or for some.
type Organisation struct {
	Name         string `json:"name"`
	Repositories int    `json:"repositories" doc:"how many the last list had"`
	ReadAt       string `json:"readAt,omitempty" doc:"when that list was read"`
	Problem      string `json:"problem,omitempty"`
	NextAt       string `json:"nextAt,omitempty" doc:"when it is asked again"`
	// Only a global admin hears which team chose what.
	Teams []string `json:"teams,omitempty" doc:"for a global admin: the teams that chose it, or repositories of it"`
}

// Local says which services are on localhost, and whether this UI or a command in a terminal keeps them there.
type Local struct {
	On    bool           `json:"on"`
	Here  bool           `json:"here"`
	Ports map[string]int `json:"ports"`
}

// Job is one deploy or removal, without its output.
type Job struct {
	ID      string `json:"id"`
	UID     string `json:"uid,omitempty" doc:"of this Job, on the server; send it back with a cancel"`
	Repo    string `json:"repo"`
	NS      string `json:"ns"`
	Kind    string `json:"kind" enum:"deploy,destroy"`
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	Started string `json:"started" doc:"only of a deploy"`
	Began   bool   `json:"began" doc:"the deploy got far enough for the environment to remember it"`

	By          string `json:"by,omitempty" doc:"who started it, on the server"`
	Waiting     string `json:"waiting,omitempty" doc:"why it hasn't started"`
	Cancelled   bool   `json:"cancelled,omitempty" doc:"somebody cancelled it; while running it stops after its step"`
	CancelledBy string `json:"cancelledBy,omitempty" doc:"on the server"`
	Reason      string `json:"reason,omitempty" doc:"why a removal failed, on the server"`
}

// JobLog is the output of a job from a position on.
type JobLog struct {
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	Next    int    `json:"next" doc:"give this as from"`
	Text    string `json:"text"`
}
