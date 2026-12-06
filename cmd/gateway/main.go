package main

import (
	"log"
	"net/http"
	"time"
	"vyshbuild/internal/gateway"
	"vyshbuild/internal/httpkit"
)

func main() {
	service, err := gateway.New(httpkit.Env("DATA_DIR", "data/gateway"), httpkit.Env("STORE_URL", "http://localhost:8081"), httpkit.Env("ANALYZE_URL", "http://localhost:8082"), &http.Client{Timeout: 12 * time.Second})
	if err != nil {
		log.Fatal(err)
	}
	httpkit.Serve(httpkit.Env("ADDR", ":8080"), service.Handler())
}
