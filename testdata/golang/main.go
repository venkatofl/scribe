package main

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

type Invoice struct {
	ID        string    `json:"id"`
	Customer  string    `json:"customer"`
	AmountDue float64   `json:"amount_due"`
	Lines     []Line    `json:"lines"`
	IssuedAt  time.Time `json:"issued_at"`
	Note      *string   `json:"note,omitempty"`
}

type Line struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
}

type CreateInvoice struct {
	Customer string `json:"customer"`
	Lines    []Line `json:"lines"`
}

func listInvoices(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	_ = status
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode([]Invoice{})
}

func getInvoice(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func createInvoice(w http.ResponseWriter, r *http.Request) {
	var req CreateInvoice
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func main() {
	r := chi.NewRouter()
	r.Route("/v1", func(r chi.Router) {
		r.Get("/invoices", listInvoices)
		r.Post("/invoices", createInvoice)
		r.Get("/invoices/{invoiceID}", getInvoice)
	})
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	http.ListenAndServe(":8080", r)
}
