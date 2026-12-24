package lifetime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
)

// peopleNS holds an account for every invited person, and nothing runs there.
const peopleNS = "ploceus-people"

// Invite makes an account for a person who may open the server, and writes their kubeconfig: that and nothing else.
func Invite(out io.Writer, name string) error {
	if !kube.NamePattern.MatchString(name) {
		return errors.New("server invite needs a <name> of lowercase letters, digits and hyphens")
	}
	if strings.HasPrefix(name, "person-") {
		return errors.New(`names that start with "person-" are those of people who signed in; choose another one`)
	}
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	account, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": name, "namespace": peopleNS}})
	if err != nil {
		return err
	}
	if _, err := k.Run(account, "apply", "-f", "-"); err != nil {
		return err
	}
	token, err := k.In(peopleNS).Run(nil, "create", "token", name, "--duration=720h")
	if err != nil {
		return err
	}
	cluster, err := kube.OwnCluster(k)
	if err != nil {
		return err
	}
	b, err := kubeconfig("ploceus-server", platformNS, cluster, token)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(b)))
	return err
}
