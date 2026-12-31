package machine

import (
	"strings"
	"testing"
)

const (
	whole4 = `"169.254.0.0/16","168.63.129.16/32"`
	whole6 = `"fe80::/10","fd00:ec2::254/128","fd00:ec2::23/128","fd00:c1::a9fe:a9fe/128","fd20:ce::254/128"`
)

func egressOf(rules string) []byte {
	return []byte(`{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","spec":{"podSelector":{},"egress":[` + rules + `]}}`)
}

// Catches: a policy that opens a closed address and passes, and one that doesn't and is refused.
func TestWhatLetsOutToAClosedAddressIsRefused(t *testing.T) {
	s, err := Parse("", "169.254.10.11,168.63.129.16")
	if err != nil {
		t.Fatal(err)
	}
	to := func(cidr, except string) string {
		return `{"to":[{"ipBlock":{"cidr":"` + cidr + `","except":[` + except + `]}}]}`
	}
	dns := func(ports string) string {
		return `{"to":[{"ipBlock":{"cidr":"169.254.10.11/32"}}],"ports":[` + ports + `]}`
	}
	const pods = `{"to":[{"podSelector":{}}]}`
	for name, c := range map[string]struct{ rules, refused string }{
		"nothing":                   {``, ""},
		"no to":                     {`{}`, "spec.egress[0] lets out to 169.254.0.0/16"},
		"an empty to":               {`{"to":[]}`, "169.254.0.0/16"},
		"a null to":                 {`{"to":null}`, "169.254.0.0/16"},
		"no to on one port":         {`{"ports":[{"port":443}]}`, "169.254.0.0/16"},
		"no to on port 53":          {`{"ports":[{"port":53,"protocol":"UDP"}]}`, "169.254.0.0/16"},
		"everything":                {to("0.0.0.0/0", ""), "169.254.0.0/16"},
		"the whole list left out":   {to("0.0.0.0/0", whole4), ""},
		"one of them missing":       {to("0.0.0.0/0", `"169.254.0.0/16"`), "168.63.129.16/32"},
		"the other one missing":     {to("0.0.0.0/0", `"168.63.129.16/32"`), "169.254.0.0/16"},
		"wider exceptions":          {to("0.0.0.0/0", `"169.0.0.0/8","168.0.0.0/8"`), ""},
		"left out in two halves":    {to("0.0.0.0/0", `"169.254.0.0/17","169.254.128.0/17","168.63.129.16/32"`), ""},
		"left out half":             {to("0.0.0.0/0", `"169.254.0.0/17","168.63.129.16/32"`), "169.254.0.0/16"},
		"the lower half":            {to("0.0.0.0/1", ""), ""},
		"the upper half":            {to("128.0.0.0/1", ""), "169.254.0.0/16"},
		"two halves":                {to("0.0.0.0/1", "") + "," + to("128.0.0.0/1", ""), "spec.egress[1]"},
		"all of IPv6":               {to("::/0", ""), "fe80::/10"},
		"IPv6 without the list":     {to("::/0", whole6), ""},
		"IPv6 with one missing":     {to("::/0", strings.Replace(whole6, `,"fd00:ec2::23/128"`, "", 1)), "fd00:ec2::23/128"},
		"an address of the list":    {to("168.63.129.16/32", ""), "168.63.129.16/32"},
		"one inside the list":       {to("169.254.169.254/32", ""), "169.254.0.0/16"},
		"the same as IPv6":          {to("::ffff:169.254.169.254/128", ""), "169.254.0.0/16"},
		"a public range":            {to("8.8.8.0/24", ""), ""},
		"a pod selector":            {pods, ""},
		"a namespace selector":      {`{"to":[{"namespaceSelector":{"matchLabels":{"a":"b"}}}]}`, ""},
		"the second rule":           {pods + "," + to("0.0.0.0/0", ""), "spec.egress[1]"},
		"the second peer":           {`{"to":[{"podSelector":{}},{"ipBlock":{"cidr":"169.254.169.254/32"}}]}`, "169.254.0.0/16"},
		"DNS on 53":                 {dns(`{"port":53,"protocol":"UDP"},{"port":53,"protocol":"TCP"}`), ""},
		"DNS on 80":                 {dns(`{"port":80}`), "169.254.0.0/16"},
		"DNS on 53 and 80":          {dns(`{"port":53},{"port":80}`), "169.254.0.0/16"},
		"DNS on a range from 53":    {dns(`{"port":53,"endPort":80}`), "169.254.0.0/16"},
		"DNS on a named port":       {dns(`{"port":"dns"}`), "169.254.0.0/16"},
		"DNS on every port":         {dns(``), "169.254.0.0/16"},
		"DNS on a protocol":         {dns(`{"protocol":"UDP"}`), "169.254.0.0/16"},
		"more than DNS on 53":       {`{"to":[{"ipBlock":{"cidr":"169.254.10.0/24"}}],"ports":[{"port":53}]}`, "169.254.0.0/16"},
		"no range":                  {to("169.254.0.0", ""), "can't read"},
		"an unreadable exception":   {to("0.0.0.0/0", whole4+`,"x"`), "can't read"},
		"an empty peer":             {`{"to":[{}]}`, "can't read"},
		"a null peer":               {`{"to":[null]}`, "can't read"},
		"a rule of another shape":   {`"all"`, "can't read"},
		"an except of another kind": {to("0.0.0.0/0", `1`), "can't read"},
	} {
		err := Refuse(s, egressOf(c.rules))
		if c.refused == "" && err != nil || c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)) {
			t.Errorf("%s: %v, want %q", name, err, c.refused)
		}
	}
}

// Catches: a policy that says nothing of policyTypes, or names Ingress alone, and is taken to let nothing out; and
// something that is no policy and passes.
func TestARuleCountsWhateverThePolicyTypesSay(t *testing.T) {
	for _, types := range []string{``, `,"policyTypes":["Ingress"]`, `,"policyTypes":["Egress"]`} {
		if err := Refuse(Settings{}, []byte(`{"kind":"NetworkPolicy","spec":{"podSelector":{},"egress":[{}]`+types+`}}`)); err == nil {
			t.Errorf("%q passes", types)
		}
	}
	for _, not := range []string{`null`, `{}`, `{"kind":"NetworkPolicy"}`, `{"kind":"Pod","spec":{}}`, `[`} {
		if err := Refuse(Settings{}, []byte(not)); err == nil || !strings.Contains(err.Error(), "can't read") {
			t.Errorf("%s: %v", not, err)
		}
	}
}

// Catches: a refusal that doesn't say what to write, or that names an except which Kubernetes refuses: one that isn't a
// smaller range inside its cidr.
func TestTheRefusalSaysWhatToWrite(t *testing.T) {
	to := func(cidr string) string { return `{"to":[{"ipBlock":{"cidr":"` + cidr + `"}}]}` }
	const remove = "remove the block, and the whole rule when its to has no other"
	for name, c := range map[string]struct{ rule, todo string }{
		"no to":          {`{}`, "leave 169.254.0.0/16, 168.63.129.16/32 out with except in the ipBlock, or write no such rule at all"},
		"everything":     {to("0.0.0.0/0"), "leave 169.254.0.0/16, 168.63.129.16/32 out with except"},
		"one of the two": {to("169.0.0.0/8"), "; leave 169.254.0.0/16 out with except"},
		"one of IPv6":    {to("fd00:ec2::/64"), "; leave fd00:ec2::254/128, fd00:ec2::23/128 out with except"},
		"inside":         {to("169.254.169.254/32"), "its ipBlock 169.254.169.254/32 has nothing else: " + remove},
		"the same range": {to("168.63.129.16/32"), remove},
	} {
		err := Refuse(Settings{}, egressOf(c.rule))
		if err == nil || !strings.Contains(err.Error(), "spec.egress[0] lets out to ") || !strings.Contains(err.Error(), c.todo) ||
			strings.Contains(c.todo, remove) && strings.Contains(err.Error(), "except") {
			t.Errorf("%s: %v, want %q", name, err, c.todo)
		}
	}
}

// Catches: a policy of the server that the webhook refuses, so that no environment gets it.
func TestThePolicyOfTheServerPasses(t *testing.T) {
	for _, c := range []struct{ at, dns string }{
		{"", ""}, {"192.168.65.254:18088", ""}, {"", "169.254.10.11,10.0.0.1"}, {"192.168.65.254:18088", "169.254.10.11,168.63.129.16"},
	} {
		s, err := Parse(c.at, c.dns)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := Object("demo", s)
		if err != nil {
			t.Fatal(err)
		}
		// As the webhook reads it: of the settings it only has network.dns.
		only, err := Parse("", c.dns)
		if err != nil {
			t.Fatal(err)
		}
		if err := Refuse(only, raw); err != nil {
			t.Errorf("%q %q: %v", c.at, c.dns, err)
		}
	}
}
