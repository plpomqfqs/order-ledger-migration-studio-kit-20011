package legacy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Item is the legacy line shape. Money still travels as decimal text because
// the old service never adopted integer minor units.
type Item struct {
	SKU       string `json:"sku"`
	Quantity  int    `json:"quantity"`
	UnitPrice string `json:"unit_price"`
}

// Order mirrors one row from the pre-migration order table.
type Order struct {
	ID          string `json:"id"`
	ExternalRef string `json:"external_ref"`
	CustomerRef string `json:"customer_ref"`
	StatusCode  string `json:"status_code"`
	Currency    string `json:"currency"`
	Subtotal    string `json:"subtotal"`
	Discount    string `json:"discount"`
	Tax         string `json:"tax"`
	Shipping    string `json:"shipping"`
	Total       string `json:"total"`
	CreatedAt   string `json:"created_at"`
	Items       []Item `json:"items"`
}

// Service is intentionally close to the inherited code: one mutex, one map,
// and handlers that know both transport and storage details.
type Service struct {
	mu     sync.Mutex
	orders map[string]*Order
	nextID int
}

func NewService() *Service {
	s := &Service{orders: make(map[string]*Order), nextID: 900001}
	for _, order := range SeedOrders() {
		copy := order
		s.orders[copy.ID] = &copy
	}
	return s
}

func (s *Service) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /", s.console)
	mux.HandleFunc("GET /api/v1/orders", s.listOrders)
	mux.HandleFunc("GET /api/v1/orders/{id}", s.getOrder)
	mux.HandleFunc("POST /api/v1/orders", s.createOrder)
	mux.HandleFunc("POST /api/v1/orders/{id}/transition", s.transition)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Service) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"service":  "order-ledger",
		"migrated": false,
	})
}

func (s *Service) console(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, consoleHTML)
}

func (s *Service) listOrders(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orders := make([]Order, 0, len(s.orders))
	for _, order := range s.orders {
		orders = append(orders, *order)
	}
	sort.Slice(orders, func(i, j int) bool { return orders[i].ID < orders[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{"orders": orders, "count": len(orders)})
}

func (s *Service) getOrder(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	order, ok := s.orders[r.PathValue("id")]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found", "code": "ORDER_NOT_FOUND"})
		return
	}
	writeJSON(w, http.StatusOK, order)
}

type createRequest struct {
	ExternalRef string `json:"external_ref"`
	CustomerRef string `json:"customer_ref"`
	StatusCode  string `json:"status_code"`
	Currency    string `json:"currency"`
	Total       string `json:"total"`
	CreatedAt   string `json:"created_at"`
}

func (s *Service) createOrder(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json", "code": "INVALID_JSON"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.StatusCode == "" {
		req.StatusCode = "P"
	}
	if req.Currency == "" {
		req.Currency = "USD"
	}
	if req.CreatedAt == "" {
		req.CreatedAt = "2027-02-01T09:00:00Z"
	}
	order := &Order{
		ID:          fmt.Sprintf("ORD-%d", s.nextID),
		ExternalRef: req.ExternalRef,
		CustomerRef: req.CustomerRef,
		StatusCode:  req.StatusCode,
		Currency:    req.Currency,
		Subtotal:    req.Total,
		Discount:    "0.00",
		Tax:         "0.00",
		Shipping:    "0.00",
		Total:       req.Total,
		CreatedAt:   req.CreatedAt,
		Items:       []Item{{SKU: "LEGACY-IMPORT", Quantity: 1, UnitPrice: req.Total}},
	}
	s.nextID++
	s.orders[order.ID] = order
	writeJSON(w, http.StatusCreated, order)
}

func (s *Service) transition(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StatusCode string `json:"status_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json", "code": "INVALID_JSON"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	order, ok := s.orders[r.PathValue("id")]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found", "code": "ORDER_NOT_FOUND"})
		return
	}
	// The inherited endpoint accepts every jump, including shipped back to
	// pending. Preserving that behaviour is not part of the migration goal.
	order.StatusCode = strings.ToUpper(req.StatusCode)
	writeJSON(w, http.StatusOK, order)
}

func money(cents int) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return sign + strconv.Itoa(cents/100) + "." + fmt.Sprintf("%02d", cents%100)
}

func SeedOrders() []Order {
	orders := []Order{
		{ID: "ORD-1001", ExternalRef: "EXT-9001", CustomerRef: "CUST-001", StatusCode: "P", Currency: "USD", Subtotal: "38.00", Discount: "0.00", Tax: "3.14", Shipping: "0.96", Total: "42.10", CreatedAt: "2026-01-05T09:00:00Z", Items: []Item{{SKU: "NOTEBOOK-A5", Quantity: 2, UnitPrice: "19.00"}}},
		{ID: "ORD-1002", ExternalRef: "EXT-9001", CustomerRef: "CUST-002", StatusCode: "A", Currency: "USD", Subtotal: "20.00", Discount: "0.00", Tax: "1.65", Shipping: "4.99", Total: "26.64", CreatedAt: "2026-01-05T09:05:00Z", Items: []Item{{SKU: "PENCIL-SET", Quantity: 1, UnitPrice: "20.00"}}},
		{ID: "ORD-1003", ExternalRef: "EXT-9003", CustomerRef: "CUST-003", StatusCode: "X", Currency: "USD", Subtotal: "15.00", Discount: "0.00", Tax: "1.24", Shipping: "4.99", Total: "21.23", CreatedAt: "2026-01-05T09:10:00Z", Items: []Item{{SKU: "DESK-LAMP", Quantity: 1, UnitPrice: "15.00"}}},
		{ID: "ORD-1004", ExternalRef: "EXT-9004", CustomerRef: "CUST-004", StatusCode: "A", Currency: "EUR", Subtotal: "19.995", Discount: "0.00", Tax: "1.65", Shipping: "4.99", Total: "26.64", CreatedAt: "2026-01-05T09:15:00Z", Items: []Item{{SKU: "CERAMIC-MUG", Quantity: 1, UnitPrice: "19.995"}}},
		{ID: "ORD-1005", ExternalRef: "EXT-9005", CustomerRef: "CUST-005", StatusCode: "S", Currency: "USD", Subtotal: "80.00", Discount: "5.00", Tax: "6.19", Shipping: "0.00", Total: "81.19", CreatedAt: "2026-01-06T17:30:00+08:00", Items: []Item{{SKU: "TRAVEL-PACK", Quantity: 1, UnitPrice: "80.00"}}},
		{ID: "ORD-1006", ExternalRef: "EXT-9006", CustomerRef: "CUST-006", StatusCode: "P", Currency: "eur", Subtotal: "24.50", Discount: "2.50", Tax: "1.82", Shipping: "4.99", Total: "28.81", CreatedAt: "2026-01-06T10:00:00Z", Items: []Item{{SKU: "LINEN-TOTE", Quantity: 1, UnitPrice: "24.50"}}},
		{ID: "ORD-1007", ExternalRef: "EXT-9007", CustomerRef: "CUST-007", StatusCode: "S", Currency: "USD", Subtotal: "120.00", Discount: "0.00", Tax: "9.90", Shipping: "0.00", Total: "129.90", CreatedAt: "2026-01-06T11:00:00Z", Items: []Item{{SKU: "STUDIO-CHAIR", Quantity: 1, UnitPrice: "120.00"}}},
		{ID: "ORD-1008", ExternalRef: "EXT-9008", CustomerRef: "CUST-008", StatusCode: "R", Currency: "USD", Subtotal: "60.00", Discount: "0.00", Tax: "4.95", Shipping: "0.00", Total: "64.95", CreatedAt: "2026-01-06T12:00:00Z", Items: []Item{{SKU: "WALL-CLOCK", Quantity: 1, UnitPrice: "60.00"}}},
		{ID: "ORD-1009", ExternalRef: "EXT-9009", CustomerRef: "CUST-009", StatusCode: "C", Currency: "USD", Subtotal: "33.25", Discount: "3.25", Tax: "2.48", Shipping: "4.99", Total: "37.47", CreatedAt: "2026-01-06T13:00:00Z", Items: []Item{{SKU: "GLASS-VASE", Quantity: 1, UnitPrice: "33.25"}}},
		{ID: "ORD-1010", ExternalRef: "EXT-9010", CustomerRef: "CUST-010", StatusCode: "A", Currency: "GBP", Subtotal: "55.00", Discount: "0.00", Tax: "4.54", Shipping: "0.00", Total: "59.54", CreatedAt: "2026-01-06T14:00:00Z", Items: []Item{{SKU: "WOOL-THROW", Quantity: 1, UnitPrice: "55.00"}}},
		{ID: "ORD-1011", ExternalRef: "EXT-9011", CustomerRef: "CUST-011", StatusCode: "P", Currency: "USD", Subtotal: "90.00", Discount: "10.00", Tax: "6.60", Shipping: "0.00", Total: "86.60", CreatedAt: "2026-01-07T08:00:00Z", Items: []Item{{SKU: "OAK-TRAY", Quantity: 2, UnitPrice: "45.00"}}},
		{ID: "ORD-1012", ExternalRef: "EXT-9012", CustomerRef: "CUST-012", StatusCode: "A", Currency: "USD", Subtotal: "45.00", Discount: "0.00", Tax: "3.71", Shipping: "4.99", Total: "53.70", CreatedAt: "2026-01-07T08:00:00Z", Items: []Item{{SKU: "OAK-TRAY", Quantity: 1, UnitPrice: "45.00"}}},
	}
	statuses := []string{"P", "A", "S", "C", "R"}
	currencies := []string{"USD", "EUR", "GBP"}
	for i := 0; i < 228; i++ {
		subtotal := 1200 + ((i * 37) % 14000)
		discount := 0
		if i%7 == 0 {
			discount = 250
		}
		taxable := subtotal - discount
		tax := (taxable*825 + 5000) / 10000
		shipping := 499
		if taxable >= 7500 {
			shipping = 0
		}
		total := taxable + tax + shipping
		day := 8 + (i % 20)
		hour := i % 24
		minute := (i * 7) % 60
		orders = append(orders, Order{
			ID:          fmt.Sprintf("ORD-%d", 2000+i),
			ExternalRef: fmt.Sprintf("EXT-%d", 2000+i),
			CustomerRef: fmt.Sprintf("CUST-%03d", 100+(i%40)),
			StatusCode:  statuses[i%len(statuses)],
			Currency:    currencies[i%len(currencies)],
			Subtotal:    money(subtotal),
			Discount:    money(discount),
			Tax:         money(tax),
			Shipping:    money(shipping),
			Total:       money(total),
			CreatedAt:   fmt.Sprintf("2026-01-%02dT%02d:%02d:00Z", day, hour, minute),
			Items: []Item{{
				SKU:       fmt.Sprintf("STUDIO-%03d", i%36),
				Quantity:  1 + (i % 3),
				UnitPrice: money(subtotal / (1 + (i % 3))),
			}},
		})
	}
	return orders
}

const consoleHTML = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Order ledger console</title></head>
<body>
<main>
<h1>Order ledger console</h1>
<p>Legacy orders are shown below. The migration workspace is not wired yet.</p>
<table id="legacy-orders"><thead><tr><th>ID</th><th>Status</th><th>Total</th></tr></thead><tbody></tbody></table>
</main>
<script>
fetch('/api/v1/orders').then(r => r.json()).then(data => {
  const body = document.querySelector('#legacy-orders tbody');
  data.orders.slice(0, 20).forEach(order => {
    const row = document.createElement('tr');
    row.innerHTML = '<td>' + order.id + '</td><td>' + order.status_code + '</td><td>' + order.total + '</td>';
    body.appendChild(row);
  });
});
</script>
</body>
</html>`
