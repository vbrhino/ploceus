package machine

// The loop: it brings the policy to the environments that exist, and puts right what was changed by hand.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const every = 15 * time.Second

// change is what an environment needs: a new policy, or its own put right as it was read.
type change struct {
	ns, version string
	create      bool
}

// Tend writes until ctx ends. What it wrote and what goes wrong is said once, not every round. Without a way round
// there is nothing to write, and what was written stays.
func Tend(ctx context.Context, log io.Writer, at netip.AddrPort) {
	said := map[string]bool{}
	for at.IsValid() {
		k, err := kube.Admin()
		k.Steady, k.OwnClock = true, true
		k.Limit = kube.RunLimit
		var lines []string
		if err == nil {
			lines = round(k, at)
		} else {
			lines = []string{err.Error()}
		}
		said = say(log, said, lines)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// say writes the lines that the round before didn't have, and gives those of this one.
func say(log io.Writer, before map[string]bool, lines []string) map[string]bool {
	now := map[string]bool{}
	for _, line := range lines {
		if !before[line] && !now[line] {
			fmt.Fprintln(log, "machine:", line)
		}
		now[line] = true
	}
	return now
}

// round reads once for all environments and writes where the policy is missing or differs. It gives what to say.
func round(k kube.Cluster, at netip.AddrPort) (lines []string) {
	envs, err := k.Environments()
	if err != nil {
		return []string{err.Error()}
	}
	var list struct{ Items []Policy }
	if err := k.Get(&list, ListArgs()...); err != nil {
		return []string{err.Error()}
	}
	for _, c := range plan(envs, list.Items, at) {
		switch err := write(k, c, at); {
		case err == nil:
			lines = append(lines, "networkpolicy "+Name+" of "+c.ns+" written")
		// Somebody else wrote it meanwhile: the next round reads it again.
		case strings.Contains(err.Error(), "(Conflict)") || strings.Contains(err.Error(), "(AlreadyExists)"):
		default:
			lines = append(lines, c.ns+": "+err.Error())
		}
	}
	return lines
}

// plan is what the environments need, without those that are right or being deleted.
func plan(envs []kube.Namespace, have []Policy, at netip.AddrPort) (changes []change) {
	by := map[string]Policy{}
	for _, p := range have {
		by[p.Metadata.Namespace] = p
	}
	for _, n := range envs {
		if !n.Managed() || n.Metadata.DeletionTimestamp != nil {
			continue
		}
		p, has := by[n.Metadata.Name]
		if !has || p.Differs(at) {
			changes = append(changes, change{n.Metadata.Name, p.Metadata.ResourceVersion, !has})
		}
	}
	return changes
}

// write makes the policy, or replaces its whole spec: a merge would leave what somebody added to a selector.
func write(k kube.Cluster, c change, at netip.AddrPort) error {
	if c.create {
		object, err := Object(c.ns, at)
		if err != nil {
			return err
		}
		_, err = k.Run(object, "create", "-f", "-")
		return err
	}
	patch, err := json.Marshal([]any{
		map[string]any{"op": "replace", "path": "/metadata/resourceVersion", "value": c.version},
		map[string]any{"op": "replace", "path": "/spec", "value": spec(at)},
	})
	if err != nil {
		return err
	}
	_, err = k.In(c.ns).Run(nil, "patch", "networkpolicy", Name, "--type=json", "-p", string(patch))
	return err
}
