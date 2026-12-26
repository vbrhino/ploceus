// The stand-in for GitHub and for an OpenID Connect provider of the local cluster: see package standin. It checks nobody.
package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/vbrhino/ploceus/local/login/standin"
)

// config is that of the cluster, where the stand-in always asks for its word.
func config(env func(string) string) (standin.Config, error) {
	c := standin.Config{ClientID: env("CLIENT_ID"), Back: env("BACK"), Issuer: env("ISSUER"), Browser: env("BROWSER"), Word: env("WORD")}
	if c.Word == "" {
		return standin.Config{}, errors.New("no WORD: without one, whoever reaches the stand-in signs in as anybody")
	}
	return c, nil
}

func main() {
	c, err := config(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: ":8080", ReadHeaderTimeout: 5 * time.Second, Handler: standin.Handler(c)}
	log.Fatal(server.ListenAndServe())
}
