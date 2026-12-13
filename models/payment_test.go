package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPayment_TableNameAndJSON(t *testing.T) {
	if (Payment{}).TableName() != "payments" {
		t.Errorf("Payment.TableName() = %q, expected payments", (Payment{}).TableName())
	}

	now := time.Now().UTC()
	verifierID := int64(2)
	catatan := "Pembayaran tunai diterima di loket"
	midtransOrderID := "FTX-20261213-ABCD1234"
	paymentType := "qris"
	trxStatus := "settlement"

	p := Payment{
		ID:                1,
		OrderID:           10,
		MetodePembayaran:  "cash",
		JumlahBayar:       315000,
		Status:            "pending",
		VerifiedBy:        &verifierID,
		VerifiedAt:        &now,
		CatatanAdmin:      &catatan,
		MidtransOrderID:   &midtransOrderID,
		PaymentType:       &paymentType,
		TransactionStatus: &trxStatus,
		SettlementTime:    &now,
	}

	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `"jumlah_bayar":315000`) || !strings.Contains(s, `"metode_pembayaran":"cash"`) {
		t.Errorf("expected integer jumlah_bayar and metode_pembayaran in JSON, got %s", s)
	}
	if strings.Contains(s, `"bukti_pembayaran"`) || strings.Contains(s, `"midtrans_transaction_id"`) {
		t.Errorf("nil optional fields should be omitted, got %s", s)
	}

	var decoded Payment
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	if decoded.JumlahBayar != 315000 || decoded.MetodePembayaran != "cash" || decoded.VerifiedBy == nil || *decoded.VerifiedBy != 2 {
		t.Errorf("unexpected decoded payment: %+v", decoded)
	}
}
