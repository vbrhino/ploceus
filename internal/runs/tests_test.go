package runs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: the tests of a run not read from its pod, or a message that the command
// wrote shown without limits.
func TestTheTestsOfARunComeFromItsMessageAsTextOfSomebodyElse(t *testing.T) {
	long := strings.Repeat("x", 300)
	many := `{"tests":{"ran":1000,"failed":1000,"skipped":0,"failures":[` + strings.Repeat(`{"name":"n"},`, 999) + `{"name":"n"}]}}`
	twenty := make([]FailedTest, 20)
	for i := range twenty {
		twenty[i].Name = "n"
	}
	for name, c := range map[string]struct {
		message string
		want    *Tests
	}{
		"of the runner": {`{"tests":{"ran":3,"failed":1,"skipped":1,"failures":[{"suite":"s","name":"n","why":"w"}]}}`,
			&Tests{3, 1, 1, false, []FailedTest{{"s", "n", "w"}}}},
		"of a part":  {`{"tests":{"ran":2,"failed":0,"skipped":0,"partial":true,"failures":[]}}`, &Tests{2, 0, 0, true, []FailedTest{}}},
		"all passed": {`{"tests":{"ran":2,"failed":0,"skipped":0,"failures":[]}}`, &Tests{2, 0, 0, false, []FailedTest{}}},
		"line ends and control characters": {`{"tests":{"ran":1,"failed":1,"failures":[{"suite":"a\nb","name":"\u001b[31mred\u0000","why":"` + long + `"}]}}`,
			&Tests{1, 1, 0, false, []FailedTest{{"a b", "[31mred", long[:197] + "…"}}}},
		"a thousand failures":     {many, &Tests{1000, 1000, 0, false, twenty}},
		"empty":                   {"", nil},
		"not JSON":                {"kubectl delete failed", nil},
		"cut off":                 {`{"tests":{"ran":3`, nil},
		"another form":            {`{"tests":[1,2]}`, nil},
		"another object":          {`{"ran":3}`, nil},
		"nothing in it":           {`{"tests":{}}`, nil},
		"a number as text":        {`{"tests":{"ran":"3"}}`, nil},
		"ran below zero":          {`{"tests":{"ran":-1}}`, nil},
		"skipped below zero":      {`{"tests":{"ran":1,"skipped":-1}}`, nil},
		"failed below zero":       {`{"tests":{"ran":1,"failed":-1}}`, nil},
		"fewer failed than named": {`{"tests":{"ran":2,"failed":0,"failures":[{"name":"n"}]}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var j Job
			j.Metadata.UID = "u"
			message, _ := json.Marshal(c.message)
			var pod kube.Pod
			if err := json.Unmarshal([]byte(`{"metadata":{"ownerReferences":[{"uid":"u"}]},"status":{"containerStatuses":[{"name":"run",
				"state":{"terminated":{"exitCode":1,"message":`+string(message)+`}}}]}}`), &pod); err != nil {
				t.Fatal(err)
			}
			if got := From([]Job{j}, []kube.Pod{pod}, time.Now())[0].Tests; !reflect.DeepEqual(got, c.want) {
				t.Errorf("tests = %+v, want %+v", got, c.want)
			}
		})
	}
}
