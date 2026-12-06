package main

import (
	"log"
	"net/http"
	"time"
	"vyshbuild/internal/analysis"
	"vyshbuild/internal/httpkit"
)

func main() {
	service, err := analysis.New(httpkit.Env("DATA_DIR", "data/analyze"), httpkit.Env("STORE_URL", "http://localhost:8081"), &http.Client{Timeout: 8 * time.Second})
	if err != nil {
		log.Fatal(err)
	}
	httpkit.Serve(httpkit.Env("ADDR", ":8082"), service.Handler())
}
