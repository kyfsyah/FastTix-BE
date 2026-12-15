package models

import (
	"encoding/json"
	"reflect"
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
	notes := "Pembayaran tunai diterima di loket"
	midtransOrderID := "FTX-20261213-ABCD1234"
	paymentType := "qris"
	trxStatus := "settlement"
	snapToken := "secret-snap-token-123"
	snapRedirectURL := "https://app.sandbox.midtrans.com/snap/v2/vtweb/secret-snap-token-123"

	p := Payment{
		ID:                1,
		OrderID:           10,
		MetodePembayaran:  "cash",
		JumlahBayar:       315000,
		Status:            "pending",
		VerifiedBy:        &verifierID,
		VerifiedAt:        &now,
		Notes:             &notes,
		MidtransOrderID:   &midtransOrderID,
		PaymentType:       &paymentType,
		TransactionStatus: &trxStatus,
		SettlementTime:    &now,
		SnapToken:         &snapToken,
		SnapRedirectURL:   &snapRedirectURL,
	}

	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `"jumlah_bayar":315000`) || !strings.Contains(s, `"metode_pembayaran":"cash"`) || !strings.Contains(s, `"notes":"Pembayaran tunai diterima di loket"`) {
		t.Errorf("expected integer jumlah_bayar, metode_pembayaran, and notes in JSON, got %s", s)
	}
	if strings.Contains(s, `"catatan_admin"`) {
		t.Errorf("legacy field catatan_admin must not appear in JSON, got %s", s)
	}
	if strings.Contains(s, `"snap_token"`) || strings.Contains(s, `"snap_redirect_url"`) || strings.Contains(s, snapToken) {
		t.Errorf("snap_token and snap_redirect_url must be excluded from Payment JSON marshaling, got %s", s)
	}
	if strings.Contains(s, `"bukti_pembayaran"`) || strings.Contains(s, `"midtrans_transaction_id"`) {
		t.Errorf("nil optional fields should be omitted, got %s", s)
	}

	var decoded Payment
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	if decoded.JumlahBayar != 315000 || decoded.MetodePembayaran != "cash" || decoded.VerifiedBy == nil || *decoded.VerifiedBy != 2 || decoded.Notes == nil || *decoded.Notes != notes {
		t.Errorf("unexpected decoded payment: %+v", decoded)
	}

	rt := reflect.TypeOf(Payment{})
	snapTokenField, ok1 := rt.FieldByName("SnapToken")
	snapURLField, ok2 := rt.FieldByName("SnapRedirectURL")
	if !ok1 || !strings.Contains(snapTokenField.Tag.Get("gorm"), "column:snap_token") {
		t.Errorf("SnapToken missing expected gorm column:snap_token tag")
	}
	if !ok2 || !strings.Contains(snapURLField.Tag.Get("gorm"), "column:snap_redirect_url") {
		t.Errorf("SnapRedirectURL missing expected gorm column:snap_redirect_url tag")
	}
}
