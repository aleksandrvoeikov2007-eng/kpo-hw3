package main

import (
	"log"
	"vyshbuild/internal/httpkit"
	"vyshbuild/internal/store"
)

func main() {
	service, err := store.New(httpkit.Env("DATA_DIR", "data/store"))
	if err != nil {
		log.Fatal(err)
	}
	httpkit.Serve(httpkit.Env("ADDR", ":8081"), service.Handler())
}
