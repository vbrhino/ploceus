package kube

import (
	"encoding/json"
	"errors"
)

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
