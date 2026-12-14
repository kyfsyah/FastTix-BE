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

	createdBy := int64(5)
	order := Order{
		ID:           1,
		KodeOrder:    "ORD-20261210-001",
		NamaPemesan:  "Budi",
		EmailPemesan: "budi@example.com",
		NoHP:         "081234567890",
		Subtotal:     300000,
		AdminFee:     5000,
		TotalHarga:   305000,
		Status:       "pending",
		SalesChannel: "offline",
		CreatedBy:    &createdBy,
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
	if !strings.Contains(s, `"subtotal":300000`) || !strings.Contains(s, `"admin_fee":5000`) || !strings.Contains(s, `"total_harga":305000`) || !strings.Contains(s, `"harga":150000`) {
		t.Errorf("expected integer money fields in JSON, got %s", s)
	}
	if !strings.Contains(s, `"sales_channel":"offline"`) || !strings.Contains(s, `"created_by":5`) {
		t.Errorf("expected sales_channel and created_by in JSON, got %s", s)
	}
	if strings.Contains(s, `"user_id"`) || strings.Contains(s, `"expired_at"`) || strings.Contains(s, `"paid_at"`) {
		t.Errorf("nullable nil fields should be omitted, got %s", s)
	}

	var decoded Order
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	if decoded.Subtotal != 300000 || decoded.AdminFee != 5000 || decoded.TotalHarga != 305000 {
		t.Errorf("unexpected decoded money fields: subtotal=%d admin_fee=%d total_harga=%d", decoded.Subtotal, decoded.AdminFee, decoded.TotalHarga)
	}
	if decoded.SalesChannel != "offline" || decoded.CreatedBy == nil || *decoded.CreatedBy != 5 {
		t.Errorf("unexpected decoded offline fields: sales_channel=%q created_by=%v", decoded.SalesChannel, decoded.CreatedBy)
	}
	if strings.Contains(s, `"payment"`) || strings.Contains(s, `"tickets"`) {
		t.Errorf("nil/empty payment and tickets should be omitted, got %s", s)
	}

	order.Payment = &Payment{ID: 7, OrderID: 1, MetodePembayaran: "cash", JumlahBayar: 305000, Status: "verified"}
	order.OrderItems[0].Tickets = []Ticket{{ID: 99, OrderItemID: 10, KodeTiket: "TIX-20261214-ABCD1234", QRToken: "550e8400-e29b-41d4-a716-446655440000", Status: "valid"}}

	rawWithRels, err := json.Marshal(order)
	if err != nil {
		t.Fatalf("json.Marshal with relations error: %v", err)
	}
	sWithRels := string(rawWithRels)
	if !strings.Contains(sWithRels, `"payment":{`) || !strings.Contains(sWithRels, `"tickets":[{`) {
		t.Errorf("expected payment and tickets relations in JSON, got %s", sWithRels)
	}
}
