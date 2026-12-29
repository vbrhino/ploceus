package lifetime

import (
	"cmp"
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
// the server for a global admin. A time that the values of the chart give wins over it: only the chart writes those.
const (
	platformNS   = "ploceus-system"
	policyName   = "ploceus-policy"
	defaultsName = "ploceus-defaults"

	never = 100 * 365 * 24 * time.Hour
)

// settings are the three times, in the order in which they are told: their names in the ConfigMaps, and in the values of
// the chart and the API.
var settings = []struct{ name, value string }{{"sleep-after", "sleepAfter"}, {"delete-after", "deleteAfter"}, {"warning", "warning"}}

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

// StoredPolicy is the ConfigMap of the policy as it was read, with the times that the values of the chart give.
type StoredPolicy struct {
	// Missing means that there is none: the default holds, and only a cluster admin can make it.
	Missing bool
	data    map[string]string
	version string
	given   map[string]string // by the values of the chart
}

// FetchPolicy fails only when the cluster gives no answer: what the ConfigMaps say is judged by Policy.
func FetchPolicy(k kube.Cluster) (StoredPolicy, error) {
	var stored StoredPolicy
	data, version, found, err := fetch(k, policyName)
	if err != nil {
		return stored, err
	}
	stored.Missing, stored.data, stored.version = !found, data, version
	// A chart without the setting makes no such object. Names that this version doesn't know are passed over.
	given, _, _, err := fetch(k, defaultsName)
	if err != nil {
		return stored, err
	}
	stored.given = map[string]string{}
	for _, s := range settings {
		if text, ok := given[s.name]; ok {
			stored.given[s.name] = text
		}
	}
	return stored, nil
}

// Stored are the times that the ConfigMap holds, as they are written there, whatever the values of the chart give;
// and the names of those that can't be used, and of the keys that are no time that this version knows.
func (s StoredPolicy) Stored() (times map[string]string, unreadable, unknown []string) {
	times = map[string]string{}
	fields := DefaultPolicy.Fields()
	for _, name := range slices.Sorted(maps.Keys(s.data)) {
		if _, known := fields[name]; !known {
			unknown = append(unknown, name)
		} else if _, err := DefaultPolicy.with(map[string]string{name: s.data[name]}); err != nil {
			unreadable = append(unreadable, name)
		} else {
			times[name] = s.data[name]
		}
	}
	return times, unreadable, unknown
}

// InObject is one time as the ConfigMap holds it.
func (s StoredPolicy) InObject(name string) (string, bool) {
	text, is := s.data[name]
	return text, is
}

// InValues is one time as the values of the chart give it.
func (s StoredPolicy) InValues(name string) (string, bool) {
	text, is := s.given[name]
	return text, is
}

// Unreadable says what repairs a policy that can't be read, with the flags to give; empty when it can be read. It quotes
// no value.
func (s StoredPolicy) Unreadable() string {
	var inValues wrongValue
	_, err := s.Policy()
	switch {
	case err == nil:
		return ""
	case errors.As(err, &inValues):
		return "correct policy." + inValues.value + " in the values of the chart and upgrade"
	}
	_, unreadable, _ := s.Stored()
	var flags []string
	other := "" // for keys that are no time: any flag takes those away
	for _, set := range settings {
		if _, given := s.given[set.name]; given {
			continue
		}
		if slices.Contains(unreadable, set.name) {
			flags = append(flags, "--"+set.name)
		}
		other = cmp.Or(other, "--"+set.name)
	}
	if len(flags) == 0 {
		flags = []string{cmp.Or(other, "--"+settings[0].name)}
	}
	return "ploceus policy set repairs it, with " + strings.Join(flags, " and ")
}

// Time reads one time of the policy, by the checks of the ConfigMap; an error too for a name that is none.
func Time(name, text string) (time.Duration, error) {
	p, err := DefaultPolicy.with(map[string]string{name: text})
	if err != nil {
		return 0, err
	}
	return *p.Fields()[name], nil
}

// Write sets these times, and makes the ConfigMap where there is none; kube.ErrChanged as Set gives it.
func (s StoredPolicy) Write(k kube.Cluster, values map[string]string) error {
	if s.Missing {
		return s.create(k, values)
	}
	return s.Set(k, values)
}

// Defaults is what the values of the chart give; nil when there is no such object.
func Defaults(k kube.Cluster) (map[string]string, error) {
	data, _, _, err := fetch(k, defaultsName)
	return data, err
}

func fetch(k kube.Cluster, name string) (data map[string]string, version string, found bool, err error) {
	var cm struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	err = k.In(platformNS).Get(&cm, "configmap", name)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return nil, "", false, nil
	}
	return cm.Data, cm.Metadata.ResourceVersion, err == nil, err
}

// wrongValue is a time in the values of the chart that can't be used: "ploceus policy set" can't repair it.
type wrongValue struct {
	value string
	err   error
}

func (w wrongValue) Error() string {
	return fmt.Sprintf("policy.%s in the values of the chart: %v; correct it there and upgrade", w.value, w.err)
}

// checkGiven judges each time of the values alone, so that the message names the one that is wrong.
func (s StoredPolicy) checkGiven() error {
	for _, set := range settings {
		if text, ok := s.given[set.name]; ok {
			if _, err := DefaultPolicy.with(map[string]string{set.name: text}); err != nil {
				return wrongValue{set.value, err}
			}
		}
	}
	return nil
}

// Policy is what the values of the chart give, else what the ConfigMap says, else the default.
func (s StoredPolicy) Policy() (Policy, error) {
	if err := s.checkGiven(); err != nil {
		return DefaultPolicy, err
	}
	holds := map[string]string{}
	maps.Copy(holds, s.data)
	maps.Copy(holds, s.given) // before anything is read: what stands under a time of the values does no harm
	return DefaultPolicy.with(holds)
}

// Managed names the times that the values of the chart give, as the values and the API do.
func (s StoredPolicy) Managed() []string {
	var names []string
	for _, set := range settings {
		if _, ok := s.given[set.name]; ok {
			names = append(names, set.value)
		}
	}
	return names
}

// Given are the times of the values as Period writes them; empty for one that they leave out or that can't be used.
func (s StoredPolicy) Given() (sleepAfter, deleteAfter, warning string) {
	text := func(name string) string {
		p, err := DefaultPolicy.with(map[string]string{name: s.given[name]})
		if _, ok := s.given[name]; !ok || err != nil {
			return ""
		}
		return Period(*p.Fields()[name])
	}
	return text("sleep-after"), text("delete-after"), text("warning")
}

// Refuse fails on another value for a time that the values of the chart give, and on any change while one of those can't
// be used. The same time, however it is written, is no change.
func (s StoredPolicy) Refuse(changes map[string]string) error {
	if err := s.checkGiven(); err != nil {
		return err
	}
	for _, set := range settings {
		text, changed := changes[set.name]
		held, managed := s.given[set.name]
		if !changed || !managed {
			continue
		}
		to, err := ParsePeriod(text)
		if err != nil {
			return fmt.Errorf("%s: %w", set.name, err)
		}
		if is, _ := ParsePeriod(held); to != is { // checked above
			return fmt.Errorf("%s is given by the values of the chart; change policy.%s there and upgrade", set.name, set.value)
		}
	}
	return nil
}

// writes is what of these values is written: not the times that the values of the chart give.
func (s StoredPolicy) writes(values map[string]string) map[string]any {
	data := map[string]any{}
	for name, text := range values {
		if _, managed := s.given[name]; !managed {
			data[name] = text
		}
	}
	return data
}

// Set writes these values on the ConfigMap as it was read; kube.ErrChanged when somebody else wrote since. A setting
// that has no name goes, or the policy would stay unreadable. A time that the values of the chart give stays as it is.
func (s StoredPolicy) Set(k kube.Cluster, values map[string]string) error {
	data := s.writes(values)
	for name := range s.data {
		if _, known := DefaultPolicy.Fields()[name]; !known {
			data[name] = nil
		}
	}
	if len(data) == 0 {
		return nil
	}
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": s.version}, "data": data})
	if err != nil {
		return err
	}
	// On stdin: an argument has a limit, and nothing bounds how long a time is written.
	_, err = k.In(platformNS).Run(raw, "patch", "configmap", policyName, "--type=merge", "--patch-file=/dev/stdin")
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}

// create makes the ConfigMap where there is none; kube.ErrChanged when there is one by now.
func (s StoredPolicy) create(k kube.Cluster, values map[string]string) error {
	data := s.writes(values)
	if len(data) == 0 {
		return nil
	}
	doc, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": data,
		"metadata": map[string]any{"name": policyName, "namespace": platformNS}})
	if err != nil {
		return err
	}
	_, err = k.Run(doc, "create", "-f", "-")
	if err != nil && strings.Contains(err.Error(), "AlreadyExists") {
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
	return stored.read()
}

// read is Policy with a message that says where to repair it.
func (s StoredPolicy) read() (Policy, error) {
	p, err := s.Policy()
	var inValues wrongValue
	if err != nil && !errors.As(err, &inValues) {
		return p, fmt.Errorf("%s: %w; set it again with: ploceus policy set", policyName, err)
	}
	return p, err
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
	stored, err := FetchPolicy(k)
	if err != nil {
		return err
	}
	return stored.show(out)
}

// show tells what holds, and which of it the values of the chart give.
func (s StoredPolicy) show(out io.Writer) error {
	p, err := s.read()
	if err != nil {
		return err
	}
	fmt.Fprintln(out, p)
	if managed := s.Managed(); len(managed) > 0 {
		fmt.Fprintf(out, "given by the values of the chart: policy.%s\n", strings.Join(managed, ", policy."))
	}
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
	next, err := stored.With(changes)
	if err != nil {
		return err
	}
	err = stored.Write(k, changes)
	if errors.Is(err, kube.ErrChanged) {
		return errors.New("the policy changed meanwhile; run it again")
	}
	if err != nil {
		return err
	}
	return next.show(out)
}

// With is the policy as it would be after these changes, when they are allowed and it can be read then.
func (s StoredPolicy) With(changes map[string]string) (StoredPolicy, error) {
	if err := s.Refuse(changes); err != nil {
		return s, err
	}
	data := map[string]string{}
	for name := range DefaultPolicy.Fields() { // drops names that don't exist
		if text, ok := s.data[name]; ok {
			data[name] = text
		}
	}
	maps.Copy(data, changes)
	s.data = data
	_, err := s.Policy()
	return s, err
}
