package legacy

import "testing"

func TestSeedShape(t *testing.T) {
	orders := SeedOrders()
	if len(orders) != 240 {
		t.Fatalf("seed count = %d, want 240", len(orders))
	}
	if orders[1].ExternalRef != orders[0].ExternalRef {
		t.Fatal("duplicate external reference fixture is missing")
	}
	if orders[2].StatusCode != "X" {
		t.Fatal("unknown status fixture is missing")
	}
}
