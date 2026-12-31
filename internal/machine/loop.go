package machine

// The loop: it brings the policy to the environments that exist, and puts right what was changed by hand.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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

// Tend writes until ctx ends. Every write is said; what goes wrong is said once, not every round.
func Tend(ctx context.Context, log io.Writer, s Settings) {
	said := map[string]bool{}
	for {
		k, err := kube.Admin()
		k.Steady, k.OwnClock = true, true
		k.Limit = kube.RunLimit
		var written, failed []string
		if err == nil {
			written, failed = round(k, s)
		} else {
			failed = []string{err.Error()}
		}
		said = say(log, said, written, failed)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// say writes every write, so that one that repeats shows, and the failures that the round before didn't have. It gives
// those of this one.
func say(log io.Writer, before map[string]bool, written, failed []string) map[string]bool {
	for _, line := range written {
		fmt.Fprintln(log, "machine:", line)
	}
	now := map[string]bool{}
	for _, line := range failed {
		if !before[line] && !now[line] {
			fmt.Fprintln(log, "machine:", line)
		}
		now[line] = true
	}
	return now
}

// round reads once for all environments and writes where the policy is missing or differs. It gives what it wrote and
// what failed.
func round(k kube.Cluster, s Settings) (written, failed []string) {
	envs, err := k.Environments()
	if err != nil {
		return nil, []string{err.Error()}
	}
	var list struct{ Items []Policy }
	if err := k.Get(&list, ListArgs()...); err != nil {
		return nil, []string{err.Error()}
	}
	for _, c := range plan(envs, list.Items, s) {
		switch err := write(k, c, s); {
		case err == nil:
			written = append(written, "networkpolicy "+Name+" of "+c.ns+" written")
		// Somebody else wrote it meanwhile: the next round reads it again.
		case strings.Contains(err.Error(), "(Conflict)") || strings.Contains(err.Error(), "(AlreadyExists)"):
		default:
			failed = append(failed, c.ns+": "+err.Error())
		}
	}
	return written, failed
}

// plan is what the environments need, without those that are right or being deleted.
func plan(envs []kube.Namespace, have []Policy, s Settings) (changes []change) {
	by := map[string]Policy{}
	for _, p := range have {
		by[p.Metadata.Namespace] = p
	}
	for _, n := range envs {
		if !n.Managed() || n.Metadata.DeletionTimestamp != nil {
			continue
		}
		p, has := by[n.Metadata.Name]
		if !has || p.Differs(s) {
			changes = append(changes, change{n.Metadata.Name, p.Metadata.ResourceVersion, !has})
		}
	}
	return changes
}

// write makes the policy, or replaces its whole spec: a merge would leave what somebody added to a selector.
func write(k kube.Cluster, c change, s Settings) error {
	if c.create {
		object, err := Object(c.ns, s)
		if err != nil {
			return err
		}
		_, err = k.Run(object, "create", "-f", "-")
		return err
	}
	patch, err := json.Marshal([]any{
		map[string]any{"op": "replace", "path": "/metadata/resourceVersion", "value": c.version},
		map[string]any{"op": "replace", "path": "/spec", "value": spec(s)},
	})
	if err != nil {
		return err
	}
	_, err = k.In(c.ns).Run(nil, "patch", "networkpolicy", Name, "--type=json", "-p", string(patch))
	return err
}
