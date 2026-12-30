package api

// How the copies of the backup stand, which the pod of the copies writes in its note; the page only shows the sentence.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/backup"
	"github.com/vbrhino/ploceus/internal/kube"
)

// copiesLate is what counts as too long without a copy: the pod writes its note at most every ten minutes, so a round
// that never comes shows within three of them.
const copiesLate = 30 * time.Minute

// CopiesSaid is what the page may tell of the copies: one sentence, or empty when all is well.
type CopiesSaid struct {
	Trouble string `json:"trouble" doc:"one sentence, or empty when all is well"`
}

// copiesTrouble is what the note says at now. The first sentence that fits is the one: what the pod itself found wrong
// stands over a time that is old, which that problem explains.
func copiesTrouble(note map[string]string, now time.Time) string {
	if problem := note["problem"]; problem != "" {
		return kube.OneLine("Copies of the backup: "+problem, 300)
	}
	checked, is := note["checked"]
	if !is {
		return "No copy of the backup was made yet"
	}
	at, err := time.Parse(time.RFC3339, checked)
	if err != nil {
		return "How the copies of the backup stand can't be read"
	}
	if now.Sub(at) > copiesLate { // a time ahead of this clock is no trouble: the note of a pod is written on its node
		return "No copy of the backup was made since " + at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return ""
}

func (s *Service) copies(context.Context, None) (CopiesSaid, error) {
	if s.Laptop != nil || !s.Copies {
		return CopiesSaid{}, nil
	}
	k, err := s.keeper()
	if err != nil {
		return CopiesSaid{}, err
	}
	var note struct{ Data map[string]string }
	err = k.In(backup.CopiesNamespace).Get(&note, "configmap", backup.CopiesNote)
	if err != nil {
		if !strings.Contains(err.Error(), "NotFound") {
			return CopiesSaid{}, err
		}
		said := fmt.Sprintf("How the copies of the backup stand isn't known: the ConfigMap %s is missing", backup.CopiesNote)
		return CopiesSaid{Trouble: said}, nil
	}
	return CopiesSaid{Trouble: copiesTrouble(note.Data, k.TimeOrLocal())}, nil
}
