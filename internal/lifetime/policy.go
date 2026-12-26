package lifetime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// The policy holds for every environment without times of its own. Its ConfigMap is written by a cluster admin, and by
// the server for a global admin.
const (
	platformNS = "ploceus-system"
	policyName = "ploceus-policy"

	never = 100 * 365 * 24 * time.Hour
)

type Policy struct {
	SleepAfter  time.Duration // without use
	DeleteAfter time.Duration // asleep
	warning     time.Duration // before deletion
}

var DefaultPolicy = Policy{SleepAfter: 8 * time.Hour, DeleteAfter: 7 * 24 * time.Hour, warning: 72 * time.Hour}

func (p *Policy) Fields() map[string]*time.Duration {
	return map[string]*time.Duration{"sleep-after": &p.SleepAfter, "delete-after": &p.DeleteAfter, "warning": &p.warning}
}

func (p Policy) validate() error {
	switch {
	case p.SleepAfter < time.Minute:
		return errors.New("sleep-after must be at least 1m")
	case p.DeleteAfter < time.Hour:
		return errors.New("delete-after must be at least 1h")
	case p.warning < time.Hour || p.warning == never:
		return errors.New("warning must be at least 1h")
	}
	return nil
}

func (p Policy) String() string {
	return fmt.Sprintf("sleep after %s without use, delete after %s asleep, warn %s before", Period(p.SleepAfter), Period(p.DeleteAfter), Period(min(p.warning, p.DeleteAfter)))
}

// with returns p with the given values in place of its own; every name and value must be valid.
func (p Policy) with(values map[string]string) (Policy, error) {
	fields := p.Fields()
	for _, name := range slices.Sorted(maps.Keys(values)) {
		field, known := fields[name]
		if !known {
			return p, fmt.Errorf("unknown setting %q", name)
		}
		d, err := ParsePeriod(values[name])
		if err != nil {
			return p, fmt.Errorf("%s: %w", name, err)
		}
		*field = d
	}
	return p, p.validate()
}

// ParsePeriod also reads whole days, such as 3d, and never.
func ParsePeriod(text string) (time.Duration, error) {
	if text == "never" {
		return never, nil
	}
	d, err := time.ParseDuration(text)
	if days, ok := strings.CutSuffix(text, "d"); ok {
		var n int
		if n, err = strconv.Atoi(days); err == nil {
			d = time.Duration(min(max(n, -1), 36501)) * 24 * time.Hour
		}
	}
	if err != nil || d > never {
		return 0, fmt.Errorf("%q is not a period such as 8h, 3d or never", text)
	}
	return d, nil
}

func Period(d time.Duration) string {
	if d == never {
		return "never"
	}
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	text := d.String()
	if d%time.Minute == 0 {
		text = strings.TrimSuffix(text, "0s")
	}
	if d%time.Hour == 0 {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// StoredPolicy is the ConfigMap of the policy as it was read.
type StoredPolicy struct {
	// Missing means that there is none: the default holds, and only a cluster admin can make it.
	Missing bool
	data    map[string]string
	version string
}

// FetchPolicy fails only when the cluster gives no answer: what the ConfigMap says is judged by Policy.
func FetchPolicy(k kube.Cluster) (StoredPolicy, error) {
	var cm struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	err := k.In(platformNS).Get(&cm, "configmap", policyName)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return StoredPolicy{Missing: true}, nil
	}
	return StoredPolicy{data: cm.Data, version: cm.Metadata.ResourceVersion}, err
}

// Policy is what the ConfigMap says, and the default for what it leaves out.
func (s StoredPolicy) Policy() (Policy, error) {
	return DefaultPolicy.with(s.data)
}

// Set writes the three values of p on the ConfigMap as it was read; kube.ErrChanged when somebody else wrote since. A
// setting that has no name goes, or the policy would stay unreadable.
func (s StoredPolicy) Set(k kube.Cluster, values map[string]string) error {
	data := map[string]any{}
	for name := range s.data {
		data[name] = nil
	}
	for name := range DefaultPolicy.Fields() {
		data[name] = values[name]
	}
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": s.version}, "data": data})
	if err != nil {
		return err
	}
	_, err = k.In(platformNS).Run(nil, "patch", "configmap", policyName, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}

// Values names the three settings as the command and the ConfigMap do.
func Values(sleepAfter, deleteAfter, warning string) map[string]string {
	return map[string]string{"sleep-after": sleepAfter, "delete-after": deleteAfter, "warning": warning}
}

// PolicyOf reads three values by the checks of the command: every one has to be given.
func PolicyOf(sleepAfter, deleteAfter, warning string) (Policy, error) {
	return DefaultPolicy.with(Values(sleepAfter, deleteAfter, warning))
}

// Texts are the three values as they are written.
func (p Policy) Texts() (sleepAfter, deleteAfter, warning string) {
	return Period(p.SleepAfter), Period(p.DeleteAfter), Period(p.warning)
}

// ReadPolicy fails on anything it can't read, so that a mistake never deletes an environment too early.
func ReadPolicy(k kube.Cluster) (Policy, error) {
	stored, err := FetchPolicy(k)
	if err != nil {
		return Policy{}, err
	}
	p, err := stored.Policy()
	if err != nil {
		return p, fmt.Errorf("%s: %w; set it again with: ploceus policy set", policyName, err)
	}
	return p, nil
}

// Of returns the policy for one environment: an admin can give it other times.
func (p Policy) Of(n kube.Namespace) (Policy, error) {
	return p.with(ownTimes(n))
}

// ownTimes are the times that an environment was given for itself.
func ownTimes(n kube.Namespace) map[string]string {
	own := map[string]string{}
	for name, key := range timeKeys {
		if text, ok := n.Metadata.Annotations[key]; ok {
			own[name] = text
		}
	}
	return own
}

func ShowPolicy(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	p, err := ReadPolicy(k)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, p)
	return nil
}

func SetPolicy(out io.Writer, changes map[string]string) error {
	if len(changes) == 0 {
		return errors.New("policy set needs --sleep-after, --delete-after or --warning")
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	stored, err := FetchPolicy(k)
	if err != nil {
		return err
	}
	data := stored.data
	merged := map[string]string{}
	for name := range DefaultPolicy.Fields() { // drops names that don't exist
		if text, ok := changes[name]; ok {
			merged[name] = text
		} else if text, ok := data[name]; ok {
			merged[name] = text
		}
	}
	p, err := DefaultPolicy.with(merged)
	if err != nil {
		return err
	}
	doc, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": merged,
		"metadata": map[string]any{"name": policyName, "namespace": platformNS}})
	if err != nil {
		return err
	}
	if _, err := k.Run(doc, "apply", "-f", "-"); err != nil {
		return err
	}
	fmt.Fprintln(out, p)
	return nil
}
