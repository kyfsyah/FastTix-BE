package models

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRupiah_ScanAndValue(t *testing.T) {
	t.Run("scans valid integer and numeric representations", func(t *testing.T) {
		cases := []struct {
			name     string
			input    interface{}
			expected Rupiah
		}{
			{"nil", nil, 0},
			{"int64", int64(150000), 150000},
			{"int32", int32(50000), 50000},
			{"int", int(75000), 75000},
			{"float64 whole", float64(200000), 200000},
			{"string whole", "300000", 300000},
			{"string zero decimal", "150000.00", 150000},
			{"bytes zero decimal", []byte("250000.0000"), 250000},
			{"zero", "0.00", 0},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var r Rupiah
				if err := r.Scan(tc.input); err != nil {
					t.Fatalf("unexpected Scan error for %v: %v", tc.input, err)
				}
				if r != tc.expected {
					t.Errorf("got %d, expected %d", r, tc.expected)
				}
				val, err := r.Value()
				if err != nil {
					t.Fatalf("unexpected Value error: %v", err)
				}
				if val != int64(tc.expected) {
					t.Errorf("Value() = %v, expected %d", val, tc.expected)
				}
			})
		}
	})

	t.Run("rejects non-zero fractions and invalid inputs", func(t *testing.T) {
		badInputs := []interface{}{
			"150000.50",
			[]byte("99.01"),
			float64(123.45),
			"not-a-number",
			"",
			true,
		}
		for _, in := range badInputs {
			var r Rupiah
			if err := r.Scan(in); err == nil {
				t.Errorf("expected error for input %v (%T), got nil", in, in)
			}
		}
	})
}

func TestOrderAndOrderItem_TableNamesAndJSON(t *testing.T) {
	if (Order{}).TableName() != "orders" {
		t.Errorf("Order.TableName() = %q, expected orders", (Order{}).TableName())
	}
	if (OrderItem{}).TableName() != "order_items" {
		t.Errorf("OrderItem.TableName() = %q, expected order_items", (OrderItem{}).TableName())
	}

	order := Order{
		ID:           1,
		KodeOrder:    "ORD-20261210-001",
		NamaPemesan:  "Budi",
		EmailPemesan: "budi@example.com",
		NoHP:         "081234567890",
		TotalHarga:   300000,
		Status:       "pending",
		OrderItems: []OrderItem{
			{
				ID:            10,
				OrderID:       1,
				EventTicketID: 4,
				NamaTiket:     "VIP",
				Harga:         150000,
				Quantity:      2,
				Subtotal:      300000,
			},
		},
	}

	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `"total_harga":300000`) || !strings.Contains(s, `"harga":150000`) || !strings.Contains(s, `"subtotal":300000`) {
		t.Errorf("expected integer money fields in JSON, got %s", s)
	}
	if strings.Contains(s, `"user_id"`) || strings.Contains(s, `"expired_at"`) || strings.Contains(s, `"paid_at"`) {
		t.Errorf("nullable nil fields should be omitted, got %s", s)
	}
}
