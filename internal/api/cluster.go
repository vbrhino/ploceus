package api

// What uses the cluster, for global admins. It only reads, and keeps its answers longer than the page waits before it
// asks again: each one costs a list of every pod.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/usage"
)

const (
	useKept       = 10 * time.Second
	volumesKept   = time.Minute // volumes change seldom, and each environment takes a call
	volumesAtOnce = 4
	useWithin     = 15 * time.Second // for the whole answer
)

// keepUse sets how long what is read for the use of the cluster is kept, and how much is read at once.
func (s *Service) keepUse() {
	s.keeping.Do(func() {
		s.used.kept, s.volumes.kept = cmp.Or(s.used.kept, useKept), cmp.Or(s.volumes.kept, volumesKept)
		s.volumes.slots = make(chan struct{}, volumesAtOnce)
	})
}

func (s *Service) clusterUse(ctx context.Context, _ None) (usage.ClusterUse, error) {
	if s.Laptop != nil {
		return usage.ClusterUse{}, onlyOnTheServer
	}
	v, err := s.used.get(ctx, "use", s.readUse)
	use, _ := v.(usage.ClusterUse)
	return use, err
}

func (s *Service) readUse(ctx context.Context) (any, error) {
	ctx, done := context.WithTimeout(ctx, cmp.Or(s.useWithin, useWithin))
	defer done()
	k, err := s.admin(ctx)
	if err != nil {
		return nil, err
	}
	use, err := usage.Read(ctx, k, s.volumesOf)
	if err != nil {
		fmt.Fprintln(os.Stderr, "the use of the cluster:", err)
		return nil, Problem{http.StatusBadGateway, "the environments can't be listed"}
	}
	return use, nil
}

// volumesOf keeps the size of the volumes of one environment; by its UID, as another one can get its name.
func (s *Service) volumesOf(ctx context.Context, n kube.Namespace) (int64, error) {
	v, err := s.volumes.get(ctx, n.Metadata.UID, func(ctx context.Context) (any, error) {
		k, err := s.admin(ctx)
		if err != nil {
			return nil, err
		}
		return usage.VolumesOf(k, n.Metadata.Name)
	})
	size, _ := v.(int64)
	return size, err
}
