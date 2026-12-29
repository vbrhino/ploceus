package main

import (
	"context"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/laptop"
)

// A deploy asks for the key of "ploceus login" through this: it doesn't know signing in.
func init() {
	deploy.SignedIn = deploy.Signer{
		Account: func(ctx context.Context, at kube.Endpoint) (deploy.Account, error) {
			who, err := laptop.Account(ctx, at, time.Now)
			return deploy.Account(who), err
		},
		Key: func(ctx context.Context, at kube.Endpoint) (string, time.Time, error) {
			return laptop.Key(ctx, at, time.Now)
		},
	}
}
