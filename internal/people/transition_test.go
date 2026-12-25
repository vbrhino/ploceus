package people

import (
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

// crowd is a cluster with alice as global admin, and that many who wait.
func crowd(waiting int) cluster {
	c := standing(Approved)
	for i := range waiting {
		name, p := person(GitHub, strconv.Itoa(100+i), Waiting)
		c.Objects[name] = p
	}
	return c
}

// Catches: two who ask at once and both find room for one more: their objects differ, so no write conflicts.
func TestTheLimitHoldsForThoseWhoAskAtOnce(t *testing.T) {
	k, _, _ := fake(t, crowd(openRequests-1))
	var wg sync.WaitGroup
	got := make(chan error, 8)
	for i := range cap(got) {
		wg.Go(func() {
			_, err := NewSession(t.Context(), k, GitHub, strconv.Itoa(900+i), "eve", true, now)
			got <- err
		})
	}
	wg.Wait()
	close(got)
	in := 0
	for err := range got {
		switch {
		case err == nil:
			in++
		case !errors.Is(err, ErrFull):
			t.Error(err)
		}
	}
	if in != 1 {
		t.Error(in, "more may wait")
	}
}

// Catches: an approval that ends the session, lets in who doesn't wait, goes to a name that the admin didn't see, or makes
// a global admin of who is still named one; and a refusal that doesn't say what happened.
func TestApprove(t *testing.T) {
	bob := Key(GitHub, "2")
	named := standing(Waiting)
	named.Objects[kindAdmins] = admins("1001", "2")
	decided := standing(Approved)
	p := decided.Objects["person-"+bob]
	p.Data["by"], p.Data["decided"] = Key(GitHub, "1001"), "2030-05-01T00:00:00Z"
	for name, c := range map[string]struct {
		in         cluster
		key, login string
		want       string
	}{
		"who waits":      {standing(Waiting), bob, "bob", ""},
		"nobody":         {standing(Waiting), "0123456789abcdef0123", "bob", "there is no such person"},
		"another name":   {standing(Waiting), bob, "rob", "the name of this account is bob now, not rob; look at the list again"},
		"approved":       {decided, bob, "bob", "bob was approved by alice on 2030-05-01T00:00:00Z"},
		"blocked":        {standing(Blocked), bob, "bob", "bob was blocked by somebody on 2000-01-02T03:04:05Z; Unblock is the way to let them in again"},
		"an entry there": {named, bob, "bob", "bob is still named a global admin in configmap admins of ploceus-people, so approving would make them one: remove the entry \"" + bob + "\" there first"},
	} {
		if d, ok := c.in.Objects["person-"+Key(GitHub, "1001")]; ok {
			d.Data["login"] = "alice"
		}
		if d, ok := c.in.Objects["person-"+bob]; ok {
			d.Data["login"] = "bob"
		}
		k, state, _ := fake(t, c.in)
		err := Decide(t.Context(), k, byAlice(Approve, c.key, c.login), now.Add(time.Minute))
		got := state().Objects["person-"+bob].Data
		if c.want != "" {
			var denied Denial
			if !errors.As(err, &denied) || err.Error() != c.want || state().Writes != 0 {
				t.Errorf("%s: %v, %d writes", name, err, state().Writes)
			}
		} else if err != nil || got["state"] != Approved || got["by"] != Key(GitHub, "1001") || got["decided"] != "2030-05-06T07:01:00Z" || got["login"] != "bob" {
			t.Errorf("%s: %v %v", name, err, got)
		}
	}
}

// Catches: a session that the approval ends, so that who waited has to sign in again.
func TestApprovalKeepsTheSession(t *testing.T) {
	k, _, _ := fake(t, standing(Approved))
	token, err := NewSession(t.Context(), k, GitHub, "666", "eve", true, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := Decide(t.Context(), k, byAlice(Approve, Key(GitHub, "666"), "eve"), now); err != nil {
		t.Fatal(err)
	}
	d, err := Read(k)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := d.Who(GitHub, token, now); !ok || p.State != Approved {
		t.Error(p, ok)
	}
}
