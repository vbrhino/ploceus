package main

import (
	"context"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/laptop"
)

// A deploy asks for the key of "ploceus login" through this: it doesn't know signing in.
func init() {
	deploy.SignedIn = deploy.Signer{
		Account: func(ctx context.Context) (deploy.Account, error) {
			who, err := laptop.Account(ctx, time.Now)
			return deploy.Account(who), err
		},
		Key: func(ctx context.Context) (string, time.Time, error) { return laptop.Key(ctx, time.Now) },
	}
}
