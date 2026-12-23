package main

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

type policy struct {
	sleepAfter  time.Duration // without use
	deleteAfter time.Duration // asleep
	warning     time.Duration // before deletion
}

var defaultPolicy = policy{sleepAfter: 8 * time.Hour, deleteAfter: 7 * 24 * time.Hour, warning: 72 * time.Hour}

func (p *policy) fields() map[string]*time.Duration {
	return map[string]*time.Duration{"sleep-after": &p.sleepAfter, "delete-after": &p.deleteAfter, "warning": &p.warning}
}

func (p policy) validate() error {
	switch {
	case p.sleepAfter < time.Minute:
		return errors.New("sleep-after must be at least 1m")
	case p.deleteAfter < time.Hour:
		return errors.New("delete-after must be at least 1h")
	case p.warning < time.Hour || p.warning == never:
		return errors.New("warning must be at least 1h")
	}
	return nil
}

func (p policy) String() string {
	return fmt.Sprintf("sleep after %s without use, delete after %s asleep, warn %s before", period(p.sleepAfter), period(p.deleteAfter), period(min(p.warning, p.deleteAfter)))
}

// with returns p with the given values in place of its own; every name and value must be valid.
func (p policy) with(values map[string]string) (policy, error) {
	fields := p.fields()
	for _, name := range slices.Sorted(maps.Keys(values)) {
		field, known := fields[name]
		if !known {
			return p, fmt.Errorf("unknown setting %q", name)
		}
		d, err := parsePeriod(values[name])
		if err != nil {
			return p, fmt.Errorf("%s: %w", name, err)
		}
		*field = d
	}
	return p, p.validate()
}

// parsePeriod also reads whole days, such as 3d, and never.
func parsePeriod(text string) (time.Duration, error) {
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

func period(d time.Duration) string {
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

// readPolicy fails on anything it can't read, so that a mistake never deletes an environment too early.
func readPolicy(k kube.Cluster) (policy, error) {
	data, err := policyData(k)
	if err != nil {
		return policy{}, err
	}
	p, err := defaultPolicy.with(data)
	if err != nil {
		return p, fmt.Errorf("%s: %w; set it again with: ploceus policy set", policyName, err)
	}
	return p, nil
}

// of returns the policy for one environment: an admin can give it other times.
func (p policy) of(n kube.Namespace) (policy, error) {
	own := map[string]string{}
	for name, key := range map[string]string{"sleep-after": kube.SleepAnnotation, "delete-after": kube.DeleteAnnotation} {
		if text, ok := n.Metadata.Annotations[key]; ok {
			own[name] = text
		}
	}
	return p.with(own)
}

func policyShow(out io.Writer) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	p, err := readPolicy(k)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, p)
	return nil
}

func policySet(out io.Writer, changes map[string]string) error {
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
	for name := range defaultPolicy.fields() { // drops names that don't exist
		if text, ok := changes[name]; ok {
			merged[name] = text
		} else if text, ok := data[name]; ok {
			merged[name] = text
		}
	}
	p, err := defaultPolicy.with(merged)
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
