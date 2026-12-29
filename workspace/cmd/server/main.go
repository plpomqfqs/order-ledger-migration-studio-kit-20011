package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"orderledger/internal/legacy"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://127.0.0.1:" + port + "/health")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			fmt.Fprintf(os.Stderr, "health status %d\n", resp.StatusCode)
			os.Exit(1)
		}
		return
	}

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           legacy.NewService().Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("order ledger listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}
