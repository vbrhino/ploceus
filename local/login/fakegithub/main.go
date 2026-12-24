// The stand-in for GitHub and for an OpenID Connect provider of the local cluster: see package standin. It checks nobody.
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/vbrhino/ploceus/local/login/standin"
)

func main() {
	server := &http.Server{Addr: ":8080", ReadHeaderTimeout: 5 * time.Second,
		Handler: standin.Handler(standin.Config{ClientID: os.Getenv("CLIENT_ID"), Back: os.Getenv("BACK"),
			Issuer: os.Getenv("ISSUER"), Browser: os.Getenv("BROWSER")})}
	log.Fatal(server.ListenAndServe())
}
