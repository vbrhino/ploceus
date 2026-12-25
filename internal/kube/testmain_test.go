package kube_test

import (
	"os"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

func TestMain(m *testing.M) { os.Exit(kubetest.Run(m)) }
