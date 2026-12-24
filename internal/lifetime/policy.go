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

// The policy holds for every environment without times of its own. Only a cluster admin can write to its namespace.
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
			d = time.Duration(min(max(n, -1), 36500)) * 24 * time.Hour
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

func policyData(k kube.Cluster) (map[string]string, error) {
	var cm struct{ Data map[string]string }
	err := k.In(platformNS).Get(&cm, "configmap", policyName)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return nil, nil
	}
	return cm.Data, err
}

// ReadPolicy fails on anything it can't read, so that a mistake never deletes an environment too early.
func ReadPolicy(k kube.Cluster) (Policy, error) {
	data, err := policyData(k)
	if err != nil {
		return Policy{}, err
	}
	p, err := DefaultPolicy.with(data)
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
	for name, key := range map[string]string{"sleep-after": kube.SleepAnnotation, "delete-after": kube.DeleteAnnotation} {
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
	data, err := policyData(k)
	if err != nil {
		return err
	}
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
