package models

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRefundModels_TableNamesTagsAndJSON(t *testing.T) {
	if (Refund{}).TableName() != "refunds" {
		t.Errorf("Refund.TableName() = %q, expected refunds", (Refund{}).TableName())
	}
	if (RefundItem{}).TableName() != "refund_items" {
		t.Errorf("RefundItem.TableName() = %q, expected refund_items", (RefundItem{}).TableName())
	}

	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	reqBy := 10
	procBy := 2
	midRefID := "mid-refund-001"
	reason := "Konser dibatalkan organizer"

	ref := Refund{
		ID:                   1,
		OrderID:              100,
		PaymentID:            200,
		EventID:              7,
		RequestedBy:          &reqBy,
		ProcessedBy:          &procBy,
		RefundType:           "organizer_cancellation",
		RefundChannel:        "midtrans",
		RefundKey:            "RF-20261217-ABCD1234",
		MidtransRefundID:     &midRefID,
		TicketAmount:         300000,
		AdminFeeAmount:       15000,
		LateSettlementAmount: 0,
		TotalRefundAmount:    315000,
		Status:               "succeeded",
		Reason:               &reason,
		RequestedAt:          now,
		ProcessedAt:          &now,
		CreatedAt:            now,
		UpdatedAt:            now,
		RefundItems: []RefundItem{
			{
				ID:                11,
				RefundID:          1,
				TicketID:          501,
				TicketAmount:      300000,
				AdminFeeAmount:    15000,
				TotalRefundAmount: 315000,
				Status:            "active",
				CreatedAt:         now,
				UpdatedAt:         now,
			},
		},
	}

	raw, err := json.Marshal(ref)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(raw)
	for _, want := range []string{
		`"ticket_amount":300000`,
		`"admin_fee_amount":15000`,
		`"late_settlement_amount":0`,
		`"total_refund_amount":315000`,
		`"refund_key":"RF-20261217-ABCD1234"`,
		`"midtrans_refund_id":"mid-refund-001"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("JSON missing %s: %s", want, s)
		}
	}

	var decoded Refund
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	if decoded.TotalRefundAmount != 315000 || len(decoded.RefundItems) != 1 || decoded.RefundItems[0].TicketID != 501 {
		t.Errorf("unexpected decoded refund: %+v", decoded)
	}

	rt := reflect.TypeOf(Refund{})
	if f, ok := rt.FieldByName("LateSettlementAmount"); !ok || !strings.Contains(f.Tag.Get("gorm"), "column:late_settlement_amount") {
		t.Errorf("Refund.LateSettlementAmount missing expected gorm column tag")
	}
	if f, ok := rt.FieldByName("RequestedAt"); !ok || !strings.Contains(f.Tag.Get("gorm"), "type:timestamptz") {
		t.Errorf("Refund.RequestedAt missing type:timestamptz gorm tag")
	}

	rit := reflect.TypeOf(RefundItem{})
	if f, ok := rit.FieldByName("Status"); !ok || !strings.Contains(f.Tag.Get("gorm"), "column:status") {
		t.Errorf("RefundItem.Status missing expected gorm column tag")
	}
}
