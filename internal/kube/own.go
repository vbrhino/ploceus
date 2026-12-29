package kube

import (
	"encoding/json"
	"errors"
)

// Endpoint is where a cluster is reached and what proves it, as a kubeconfig names them.
type Endpoint struct {
	Server    string `json:"server"`
	Authority []byte `json:"certificate-authority-data"`
}

// OwnCluster is the address and certificate of the cluster that k talks to, without its credentials.
func OwnCluster(k Cluster) (map[string]any, error) {
	var cfg struct {
		Clusters []struct{ Cluster map[string]any }
	}
	raw, err := k.Run(nil, "config", "view", "--raw", "--minify", "-o", "json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	if len(cfg.Clusters) == 0 {
		return nil, errors.New("the kubeconfig names no cluster")
	}
	return cfg.Clusters[0].Cluster, nil
}
