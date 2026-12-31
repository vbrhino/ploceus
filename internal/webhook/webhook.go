package webhook

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/machine"
)

const generateHost = "ploceus.dev/generate-host"

// The files of the certificate, which the Secret that the chart names holds under the same names.
const (
	CertFile = "/tls/tls.crt"
	KeyFile  = "/tls/tls.key"
)

type review struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Request    *request  `json:"request,omitempty"`
	Response   *response `json:"response,omitempty"`
}

type request struct {
	UID       string         `json:"uid"`
	Namespace string         `json:"namespace"`
	Operation string         `json:"operation"`
	Object    map[string]any `json:"object"`
	OldObject map[string]any `json:"oldObject"`
}

type response struct {
	UID       string `json:"uid"`
	Allowed   bool   `json:"allowed"`
	PatchType string `json:"patchType,omitempty"`
	Patch     []byte `json:"patch,omitempty"`
	// Status says why a request is refused.
	Status *status `json:"status,omitempty"`
}

type status struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

type operation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

func fields(v any) map[string]any { o, _ := v.(map[string]any); return o }
func items(v any) []any           { l, _ := v.([]any); return l }

// The capability that raw packets take, which read and redirect what the neighbours of a pod send.
const netRaw = "NET_RAW"

// dropNetRaw adds NET_RAW to what every container drops: of a new pod all of them, of an update of the ephemeral
// containers only the new ones, as the API server refuses any change of one that is there.
func dropNetRaw(op string, spec, old map[string]any) (ops []operation) {
	lists := []string{"containers", "initContainers", "ephemeralContainers"}
	there := map[any]bool{}
	if op == "UPDATE" {
		lists = []string{"ephemeralContainers"}
		for _, c := range items(old["ephemeralContainers"]) {
			there[fields(c)["name"]] = true
		}
	}
	for _, list := range lists {
		for i, c := range items(spec[list]) {
			if !there[fields(c)["name"]] {
				ops = append(ops, drop(fmt.Sprintf("/spec/%s/%d", list, i), fields(c))...)
			}
		}
	}
	return ops
}

// drop makes what is absent or null on the way to the list of dropped capabilities, and changes nothing else.
func drop(path string, container map[string]any) []operation {
	security := fields(container["securityContext"])
	capabilities := fields(security["capabilities"])
	dropped := items(capabilities["drop"])
	value := []any{netRaw}
	switch {
	case slices.Contains(dropped, any(netRaw)) || slices.Contains(dropped, any("ALL")):
		return nil
	case security == nil:
		return []operation{{"add", path + "/securityContext", map[string]any{"capabilities": map[string]any{"drop": value}}}}
	case capabilities == nil:
		return []operation{{"add", path + "/securityContext/capabilities", map[string]any{"drop": value}}}
	case dropped == nil:
		return []operation{{"add", path + "/securityContext/capabilities/drop", value}}
	}
	return []operation{{"add", path + "/securityContext/capabilities/drop/-", netRaw}}
}

// mutate fills in the ingress host and the volume storage class, and takes NET_RAW from a pod. A request for the
// ephemeral containers of a pod is one for a Pod too.
func mutate(in request, storageClass string) (ops []operation) {
	ns, obj := in.Namespace, in.Object
	meta := fields(obj["metadata"])
	spec := fields(obj["spec"])
	switch obj["kind"] {
	case "Pod":
		return dropNetRaw(in.Operation, spec, fields(in.OldObject["spec"]))
	case "Ingress":
		prefix, _ := fields(meta["annotations"])[generateHost].(string)
		// One that is being deleted keeps its host: with another domain since, a new one changes the spec, which the
		// policy then judges as a whole, and its finalizer could never be taken off.
		if prefix == "" || prefix == "false" || meta["deletionTimestamp"] != nil {
			return nil
		}
		if prefix == "true" {
			prefix = fmt.Sprint(meta["name"])
		}
		for i := range items(spec["rules"]) {
			ops = append(ops, operation{"add", fmt.Sprintf("/spec/rules/%d/host", i), prefix + "-" + ns + "." + config.Domain})
		}
	case "PersistentVolumeClaim":
		if spec["storageClassName"] != storageClass {
			ops = append(ops, operation{"add", "/spec/storageClassName", storageClass})
		}
	}
	return ops
}

// validate refuses a NetworkPolicy that lets out to a closed address. An update that leaves the spec as it was passes,
// or one from before the rule could never lose its finalizer, and its environment could not be deleted.
func validate(in request, s machine.Settings) *response {
	if in.Operation == "UPDATE" && in.Object["spec"] != nil && reflect.DeepEqual(in.Object["spec"], in.OldObject["spec"]) {
		return &response{Allowed: true}
	}
	raw, err := json.Marshal(in.Object)
	if err == nil {
		err = machine.Refuse(s, raw)
	}
	if err != nil {
		return &response{Status: &status{err.Error(), http.StatusForbidden}}
	}
	return &response{Allowed: true}
}

func Serve() error {
	server, err := newServer(newCertificate(CertFile, KeyFile))
	if err != nil {
		return err
	}
	server.Addr = ":8443"
	return server.ListenAndServeTLS("", "")
}

// newServer is the webhook with the certificate of these files, which it can't be without at its start.
func newServer(c *certificate) (*http.Server, error) {
	if err := c.load(); err != nil {
		return nil, err
	}
	c.looked = time.Now()
	storageClass := config.Env("PLOCEUS_STORAGE_CLASS", "ploceus")
	// Only network.dns matters to what is refused.
	closed, err := machine.Parse("", os.Getenv(machine.DNSSetting))
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/mutate", admit(func(in request) *response {
		res := &response{Allowed: true}
		if ops := mutate(in, storageClass); len(ops) > 0 {
			patch, err := json.Marshal(ops)
			if err != nil {
				return &response{Status: &status{err.Error(), http.StatusInternalServerError}}
			}
			res.PatchType, res.Patch = "JSONPatch", patch
		}
		return res
	}))
	mux.HandleFunc("/validate", admit(func(in request) *response { return validate(in, closed) }))
	// No Certificates beside GetCertificate: one there is given to a client without SNI.
	return &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.get}}, nil
}

// admit reads an admission review and answers it.
func admit(answer func(request) *response) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in review
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil || in.Request == nil {
			http.Error(w, "bad admission review", http.StatusBadRequest)
			return
		}
		res := answer(*in.Request)
		res.UID = in.Request.UID
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review{APIVersion: in.APIVersion, Kind: in.Kind, Response: res})
	}
}
