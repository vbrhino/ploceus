package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
)

const generateHost = "ploceus.dev/generate-host"

type review struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Request    *request  `json:"request,omitempty"`
	Response   *response `json:"response,omitempty"`
}

type request struct {
	UID       string         `json:"uid"`
	Namespace string         `json:"namespace"`
	Object    map[string]any `json:"object"`
}

type response struct {
	UID       string `json:"uid"`
	Allowed   bool   `json:"allowed"`
	PatchType string `json:"patchType,omitempty"`
	Patch     []byte `json:"patch,omitempty"`
}

type operation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// mutate fills in the ingress host and the volume storage class.
func mutate(ns string, obj map[string]any, storageClass string) (ops []operation) {
	meta := object(obj["metadata"])
	spec := object(obj["spec"])
	switch obj["kind"] {
	case "Ingress":
		prefix, _ := object(meta["annotations"])[generateHost].(string)
		if prefix == "" || prefix == "false" {
			return nil
		}
		if prefix == "true" {
			prefix = fmt.Sprint(meta["name"])
		}
		for i := range list(spec["rules"]) {
			ops = append(ops, operation{"add", fmt.Sprintf("/spec/rules/%d/host", i), prefix + "-" + ns + "." + config.Domain})
		}
	case "PersistentVolumeClaim":
		if spec["storageClassName"] != storageClass {
			ops = append(ops, operation{"add", "/spec/storageClassName", storageClass})
		}
	}
	return ops
}

func webhook() error {
	storageClass := config.Env("PLOCEUS_STORAGE_CLASS", "ploceus")
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/mutate", func(w http.ResponseWriter, r *http.Request) {
		var in review
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil || in.Request == nil {
			http.Error(w, "bad admission review", http.StatusBadRequest)
			return
		}
		res := &response{UID: in.Request.UID, Allowed: true}
		if ops := mutate(in.Request.Namespace, in.Request.Object, storageClass); len(ops) > 0 {
			patch, err := json.Marshal(ops)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			res.PatchType, res.Patch = "JSONPatch", patch
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review{APIVersion: in.APIVersion, Kind: in.Kind, Response: res})
	})
	server := &http.Server{Addr: ":8443", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServeTLS("/tls/tls.crt", "/tls/tls.key")
}
