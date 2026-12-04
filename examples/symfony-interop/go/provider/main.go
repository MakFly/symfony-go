// A stand-in for a third-party provider: it issues receipts, is unavailable
// the first time it sees an idempotency key, and never issues two receipts
// for the same key.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
)

func main() {
	var mu sync.Mutex
	seen := map[string]int{}
	issued := map[string]string{}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	// What happened, for the script that checks the example.
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"calls": seen, "receipts": issued})
	})
	mux.HandleFunc("POST /receipts", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer provider-secret" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		var body struct {
			OrderID int `json:"orderId"`
		}
		if key == "" || json.NewDecoder(r.Body).Decode(&body) != nil || body.OrderID == 0 {
			http.Error(w, `{"error":"an Idempotency-Key header and an orderId are required"}`, http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		seen[key]++
		if seen[key] == 1 {
			log.Printf("%s: unavailable (first call)", key)
			w.Header().Set("Retry-After", "0")
			http.Error(w, `{"error":"try again"}`, http.StatusServiceUnavailable)
			return
		}
		if _, done := issued[key]; !done {
			issued[key] = fmt.Sprintf("rcpt_%d", body.OrderID)
		}
		log.Printf("%s: receipt %s (call %d)", key, issued[key], seen[key])
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"receiptId": issued[key]})
	})
	log.Fatal(http.ListenAndServe(":8080", mux))
}
