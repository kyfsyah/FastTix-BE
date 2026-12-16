package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTicket_TableNameAndJSON(t *testing.T) {
	if (Ticket{}).TableName() != "tickets" {
		t.Errorf("Ticket.TableName() = %q, expected tickets", (Ticket{}).TableName())
	}

	now := time.Now().UTC().Truncate(time.Second)
	seatID := int64(88)
	ticket := Ticket{
		ID:          15,
		OrderItemID: 42,
		VenueSeatID: &seatID,
		KodeTiket:   "TIX-20261214-A1B2C3D4E5F60708",
		QRToken:     "550e8400-e29b-41d4-a716-446655440000",
		Status:      "valid",
		IssuedAt:    &now,
		CreatedAt:   &now,
		UpdatedAt:   &now,
	}

	raw, err := json.Marshal(ticket)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(raw)

	if !strings.Contains(s, `"order_item_id":42`) ||
		!strings.Contains(s, `"venue_seat_id":88`) ||
		!strings.Contains(s, `"kode_tiket":"TIX-20261214-A1B2C3D4E5F60708"`) ||
		!strings.Contains(s, `"qr_token":"550e8400-e29b-41d4-a716-446655440000"`) ||
		!strings.Contains(s, `"status":"valid"`) {
		t.Errorf("unexpected JSON output: %s", s)
	}
	if strings.Contains(s, `"used_at"`) || strings.Contains(s, `"order_item"`) || strings.Contains(s, `"venue_seat"`) {
		t.Errorf("nil optional fields should be omitted, got %s", s)
	}

	var decoded Ticket
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	if decoded.ID != 15 || decoded.OrderItemID != 42 || decoded.VenueSeatID == nil || *decoded.VenueSeatID != 88 || decoded.KodeTiket != ticket.KodeTiket || decoded.QRToken != ticket.QRToken || decoded.Status != "valid" {
		t.Errorf("unexpected decoded ticket: %+v", decoded)
	}
	if decoded.IssuedAt == nil || !decoded.IssuedAt.Equal(now) {
		t.Errorf("IssuedAt = %v, expected %v", decoded.IssuedAt, now)
	}
}
