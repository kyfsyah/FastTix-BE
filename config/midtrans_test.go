package config

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setValidMidtransEnv(t *testing.T, env string) {
	t.Helper()
	t.Setenv("MIDTRANS_ENVIRONMENT", env)
	t.Setenv("MIDTRANS_SERVER_KEY", "SB-Mid-server-TEST_ONLY_KEY")
	t.Setenv("MIDTRANS_CLIENT_KEY", "SB-Mid-client-TEST_ONLY_KEY")
	t.Setenv("MIDTRANS_SIGNATURE_KEY", "sig-secret-distinct-TEST_ONLY_KEY")
}

func computeTestMidtransSHA512(orderID, statusCode, grossAmount, secret string) string {
	sum := sha512.Sum512([]byte(orderID + statusCode + grossAmount + secret))
	return hex.EncodeToString(sum[:])
}

func TestLoadMidtransConfig(t *testing.T) {
	t.Run("sandbox environment resolves sandbox base URL and fields cleanly", func(t *testing.T) {
		setValidMidtransEnv(t, "  SANDBOX  ")

		cfg, err := LoadMidtransConfig()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Environment != MidtransEnvironmentSandbox {
			t.Errorf("Environment = %q, expected %q", cfg.Environment, MidtransEnvironmentSandbox)
		}
		if cfg.SnapBaseURL != MidtransSandboxBaseURL {
			t.Errorf("SnapBaseURL = %q, expected %q", cfg.SnapBaseURL, MidtransSandboxBaseURL)
		}
		if cfg.CoreAPIBaseURL != MidtransSandboxCoreAPIBaseURL {
			t.Errorf("CoreAPIBaseURL = %q, expected %q", cfg.CoreAPIBaseURL, MidtransSandboxCoreAPIBaseURL)
		}
		if cfg.ServerKey != "SB-Mid-server-TEST_ONLY_KEY" ||
			cfg.ClientKey != "SB-Mid-client-TEST_ONLY_KEY" ||
			cfg.SignatureSecretKey != "sig-secret-distinct-TEST_ONLY_KEY" {
			t.Errorf("unexpected credential fields in config")
		}
		if cfg.HTTPClient == nil || cfg.HTTPClient.Timeout <= 0 {
			t.Errorf("expected HTTPClient with positive timeout, got %+v", cfg.HTTPClient)
		}
	})

	t.Run("production environment resolves production base URL", func(t *testing.T) {
		setValidMidtransEnv(t, "production")

		cfg, err := LoadMidtransConfig()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Environment != MidtransEnvironmentProduction {
			t.Errorf("Environment = %q, expected %q", cfg.Environment, MidtransEnvironmentProduction)
		}
		if cfg.SnapBaseURL != MidtransProductionBaseURL {
			t.Errorf("SnapBaseURL = %q, expected %q", cfg.SnapBaseURL, MidtransProductionBaseURL)
		}
		if cfg.CoreAPIBaseURL != MidtransProductionCoreAPIBaseURL {
			t.Errorf("CoreAPIBaseURL = %q, expected %q", cfg.CoreAPIBaseURL, MidtransProductionCoreAPIBaseURL)
		}
	})

	t.Run("invalid environment returns error without silent fallback", func(t *testing.T) {
		setValidMidtransEnv(t, "staging")

		cfg, err := LoadMidtransConfig()
		if err == nil {
			t.Fatalf("expected error for invalid MIDTRANS_ENVIRONMENT, got config=%+v", cfg)
		}
		for _, secret := range []string{"SB-Mid-server-TEST_ONLY_KEY", "SB-Mid-client-TEST_ONLY_KEY", "sig-secret-distinct-TEST_ONLY_KEY"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error must never leak credential: %v", err)
			}
		}
	})

	t.Run("empty credentials return clear error mentioning variable names without leaking secrets", func(t *testing.T) {
		t.Setenv("MIDTRANS_ENVIRONMENT", "")
		t.Setenv("MIDTRANS_SERVER_KEY", "secret-server-value")
		t.Setenv("MIDTRANS_CLIENT_KEY", "")
		t.Setenv("MIDTRANS_SIGNATURE_KEY", "")

		_, err := LoadMidtransConfig()
		if err == nil {
			t.Fatal("expected error when Midtrans env vars are missing")
		}
		if strings.Contains(err.Error(), "secret-server-value") {
			t.Fatalf("error leaked secret value: %v", err)
		}
		for _, envName := range []string{"MIDTRANS_ENVIRONMENT", "MIDTRANS_CLIENT_KEY", "MIDTRANS_SIGNATURE_KEY"} {
			if !strings.Contains(err.Error(), envName) {
				t.Errorf("expected error to mention %s, got: %v", envName, err)
			}
		}
		if strings.Contains(err.Error(), "MIDTRANS_SERVER_KEY") {
			t.Errorf("MIDTRANS_SERVER_KEY was set and should not be listed as missing: %v", err)
		}

		// Cek juga jika hanya MIDTRANS_SERVER_KEY yang kosong
		setValidMidtransEnv(t, "sandbox")
		t.Setenv("MIDTRANS_SERVER_KEY", "")
		_, errServer := LoadMidtransConfig()
		if errServer == nil || !strings.Contains(errServer.Error(), "MIDTRANS_SERVER_KEY") {
			t.Fatalf("expected error mentioning MIDTRANS_SERVER_KEY, got: %v", errServer)
		}
	})
}

func TestMidtransConfig_CreateSnapTransaction(t *testing.T) {
	t.Run("successful Snap transaction request uses Basic Auth with ServerKey and returns token and redirect_url", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, err := LoadMidtransConfig()
		if err != nil {
			t.Fatalf("unexpected LoadMidtransConfig error: %v", err)
		}

		var gotMethod, gotPath, gotAuthHeader, gotContentType, gotAccept, gotBody string
		var gotUser, gotPass string
		var hasBasicAuth bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuthHeader = r.Header.Get("Authorization")
			gotContentType = r.Header.Get("Content-Type")
			gotAccept = r.Header.Get("Accept")
			gotUser, gotPass, hasBasicAuth = r.BasicAuth()
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"snap-token-123","redirect_url":"https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-token-123"}`))
		}))
		defer srv.Close()

		cfg.SnapBaseURL = srv.URL
		cfg.HTTPClient = srv.Client()

		req := SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{
				OrderID:     "FTX-20261215-ABCD1234",
				GrossAmount: 315000,
			},
			ItemDetails: []SnapItemDetail{
				{ID: "4", Price: 150000, Quantity: 2, Name: "VIP - Tribun A"},
				{ID: "ADMIN_FEE", Price: 15000, Quantity: 1, Name: "Biaya Admin 5%"},
			},
			CustomerDetails: &SnapCustomerDetails{
				FirstName: "Budi",
				Email:     "budi@example.com",
				Phone:     "081234567890",
			},
			Expiry: &SnapExpiry{
				StartTime: "2026-12-15 01:00:00 +0700",
				Unit:      "minute",
				Duration:  15,
			},
		}

		res, err := cfg.CreateSnapTransaction(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected CreateSnapTransaction error: %v", err)
		}
		if res.Token != "snap-token-123" || res.RedirectURL != "https://app.sandbox.midtrans.com/snap/v2/vtweb/snap-token-123" {
			t.Errorf("unexpected Snap response: %+v", res)
		}
		if gotMethod != http.MethodPost || gotPath != "/snap/v1/transactions" {
			t.Errorf("unexpected request %s %s", gotMethod, gotPath)
		}
		expectedBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("SB-Mid-server-TEST_ONLY_KEY:"))
		if gotAuthHeader != expectedBasic || !hasBasicAuth || gotUser != "SB-Mid-server-TEST_ONLY_KEY" || gotPass != "" {
			t.Errorf("unexpected Basic Auth header/credentials: auth=%q user=%q pass=%q", gotAuthHeader, gotUser, gotPass)
		}
		if gotContentType != "application/json" || gotAccept != "application/json" {
			t.Errorf("unexpected headers: Content-Type=%q Accept=%q", gotContentType, gotAccept)
		}
		if !strings.Contains(gotBody, `"gross_amount":315000`) || strings.Contains(gotBody, `"gross_amount":315000.`) {
			t.Errorf("expected integer gross_amount in JSON body, got: %s", gotBody)
		}

		var decodedReq SnapTransactionRequest
		if err := json.Unmarshal([]byte(gotBody), &decodedReq); err != nil {
			t.Fatalf("failed decoding sent JSON: %v", err)
		}
		if decodedReq.TransactionDetails.OrderID != "FTX-20261215-ABCD1234" || decodedReq.TransactionDetails.GrossAmount != 315000 {
			t.Errorf("unexpected decoded request details: %+v", decodedReq.TransactionDetails)
		}
	})

	t.Run("HTTP error from Midtrans returns sanitized error without leaking credentials", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error_messages":["Access denied due to unauthorized key SB-Mid-server-TEST_ONLY_KEY"]}`))
		}))
		defer srv.Close()

		cfg.SnapBaseURL = srv.URL
		_, err := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-1", GrossAmount: 100000},
		})
		if err == nil {
			t.Fatal("expected error for HTTP 401 from Midtrans")
		}
		if !strings.Contains(err.Error(), "401") {
			t.Errorf("expected HTTP status 401 in error, got: %v", err)
		}
		if strings.Contains(err.Error(), cfg.ServerKey) || strings.Contains(err.Error(), cfg.SignatureSecretKey) {
			t.Fatalf("error must redact credentials: %v", err)
		}
	})

	t.Run("invalid JSON or incomplete Snap response returns error", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		srvBadJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{invalid-json`))
		}))
		defer srvBadJSON.Close()

		cfg.SnapBaseURL = srvBadJSON.URL
		if _, err := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-2", GrossAmount: 100000},
		}); err == nil {
			t.Fatal("expected error for invalid JSON response")
		}

		srvIncomplete := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"only-token","redirect_url":""}`))
		}))
		defer srvIncomplete.Close()

		cfg.SnapBaseURL = srvIncomplete.URL
		if _, err := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-3", GrossAmount: 100000},
		}); err == nil {
			t.Fatal("expected error when redirect_url is empty")
		}
	})

	t.Run("timeout and connection failure return safe error", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(150 * time.Millisecond):
				w.WriteHeader(http.StatusCreated)
			case <-r.Context().Done():
			}
		}))
		defer srvSlow.Close()

		cfg.SnapBaseURL = srvSlow.URL
		cfg.HTTPClient = &http.Client{Timeout: 25 * time.Millisecond}

		_, errTimeout := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-4", GrossAmount: 100000},
		})
		if errTimeout == nil {
			t.Fatal("expected timeout error")
		}
		if strings.Contains(errTimeout.Error(), cfg.ServerKey) {
			t.Fatalf("timeout error must not leak ServerKey: %v", errTimeout)
		}

		// Connection refused / closed server
		srvClosed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := srvClosed.URL
		srvClosed.Close()

		cfg.SnapBaseURL = closedURL
		cfg.HTTPClient = &http.Client{Timeout: 2 * time.Second}
		_, errConn := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-5", GrossAmount: 100000},
		})
		if errConn == nil {
			t.Fatal("expected connection failure error")
		}
	})

	t.Run("rejects invalid order_id or non-positive gross_amount before calling HTTP", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusCreated)
		}))
		defer srv.Close()
		cfg.SnapBaseURL = srv.URL

		if _, err := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "", GrossAmount: 100000},
		}); err == nil {
			t.Fatal("expected error for empty order_id")
		}
		if _, err := cfg.CreateSnapTransaction(context.Background(), SnapTransactionRequest{
			TransactionDetails: SnapTransactionDetails{OrderID: "FTX-6", GrossAmount: 0},
		}); err == nil {
			t.Fatal("expected error for zero gross_amount")
		}
		if called {
			t.Fatal("HTTP server should not be called for invalid request payload")
		}
	})
}

func TestMidtransConfig_VerifyNotificationSignature(t *testing.T) {
	setValidMidtransEnv(t, "sandbox")
	cfg, err := LoadMidtransConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	orderID := "FTX-20261215-ABCD1234"
	statusCode := "200"
	grossAmount := "315000.00"
	validSig := computeTestMidtransSHA512(orderID, statusCode, grossAmount, cfg.SignatureSecretKey)

	t.Run("valid signature using exact gross_amount string succeeds", func(t *testing.T) {
		ok, err := cfg.VerifyNotificationSignature(orderID, statusCode, grossAmount, validSig)
		if err != nil || !ok {
			t.Fatalf("expected signature verification to pass, got ok=%v err=%v", ok, err)
		}
	})

	t.Run("mismatching signature or altered gross_amount formatting fails", func(t *testing.T) {
		okBadSig, errBadSig := cfg.VerifyNotificationSignature(orderID, statusCode, grossAmount, strings.Repeat("a", 128))
		if errBadSig != nil || okBadSig {
			t.Errorf("expected (false, nil) for mismatched signature, got ok=%v err=%v", okBadSig, errBadSig)
		}

		// Mengubah "315000.00" -> "315000" mengubah hasil SHA-512 sehingga harus gagal jika signature dibuat dari "315000.00".
		okReformatted, errReformatted := cfg.VerifyNotificationSignature(orderID, statusCode, "315000", validSig)
		if errReformatted != nil || okReformatted {
			t.Errorf("expected mismatch when gross_amount formatting differs, got ok=%v err=%v", okReformatted, errReformatted)
		}
	})

	t.Run("empty signature or missing parameters returns error", func(t *testing.T) {
		if ok, err := cfg.VerifyNotificationSignature(orderID, statusCode, grossAmount, ""); err == nil || ok {
			t.Errorf("expected error for empty signature_key, got ok=%v err=%v", ok, err)
		}
		if ok, err := cfg.VerifyNotificationSignature("", statusCode, grossAmount, validSig); err == nil || ok {
			t.Errorf("expected error for empty order_id, got ok=%v err=%v", ok, err)
		}
		if ok, err := VerifyMidtransSignature(orderID, statusCode, grossAmount, validSig, ""); err == nil || ok {
			t.Errorf("expected error for empty signature secret key, got ok=%v err=%v", ok, err)
		}
	})

	t.Run("uses SignatureSecretKey and rejects signature signed with ServerKey when keys differ", func(t *testing.T) {
		if cfg.ServerKey == cfg.SignatureSecretKey {
			t.Fatal("test requires distinct ServerKey and SignatureSecretKey")
		}
		serverKeySig := computeTestMidtransSHA512(orderID, statusCode, grossAmount, cfg.ServerKey)

		ok, err := cfg.VerifyNotificationSignature(orderID, statusCode, grossAmount, serverKeySig)
		if err != nil || ok {
			t.Fatalf("verification must use SignatureSecretKey (not ServerKey), got ok=%v err=%v", ok, err)
		}
	})
}

func TestMidtransConfig_RefundTransaction(t *testing.T) {
	t.Run("successful refund sends Basic Auth, integer amount, refund_key, reason, and parses int or string refund ID", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			respJSON string
			wantID   string
			wantTrx  string
		}{
			{
				name:     "numeric refund_chargeback_id",
				respJSON: `{"status_code":"200","status_message":"Success, refund request is approved","order_id":"FTX-20261215-001","transaction_id":"trx-100","refund_chargeback_id":987654,"refund_key":"RF-20261217-AAA111","refund_amount":"150000.00","transaction_status":"partial_refund"}`,
				wantID:   "987654",
				wantTrx:  "partial_refund",
			},
			{
				name:     "string refund_chargeback_id",
				respJSON: `{"status_code":"200","status_message":"Success, refund request is approved","order_id":"FTX-20261215-001","transaction_id":"trx-100","refund_chargeback_id":"rf-chb-uuid-999","refund_key":"RF-20261217-AAA111","refund_amount":"315000.00","transaction_status":"refund"}`,
				wantID:   "rf-chb-uuid-999",
				wantTrx:  "refund",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setValidMidtransEnv(t, "sandbox")
				cfg, err := LoadMidtransConfig()
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				var gotMethod, gotPath, gotUser, gotPass, gotBody string
				var hasBasic bool
				var calls atomic.Int32

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					gotMethod = r.Method
					gotPath = r.URL.Path
					gotUser, gotPass, hasBasic = r.BasicAuth()
					b, _ := io.ReadAll(r.Body)
					gotBody = string(b)

					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.respJSON))
				}))
				defer srv.Close()

				cfg.CoreAPIBaseURL = srv.URL
				cfg.HTTPClient = srv.Client()

				res, err := cfg.RefundTransaction(context.Background(), "FTX-20261215-001", MidtransRefundRequest{
					RefundKey: "RF-20261217-AAA111",
					Amount:    150000,
					Reason:    "Customer request",
				})
				if err != nil {
					t.Fatalf("unexpected RefundTransaction error: %v", err)
				}
				if calls.Load() != 1 {
					t.Fatalf("expected 1 HTTP call, got %d", calls.Load())
				}
				if gotMethod != http.MethodPost || gotPath != "/v2/FTX-20261215-001/refund" {
					t.Errorf("unexpected request %s %s", gotMethod, gotPath)
				}
				if !hasBasic || gotUser != cfg.ServerKey || gotPass != "" {
					t.Errorf("unexpected Basic Auth: has=%v user=%q pass=%q", hasBasic, gotUser, gotPass)
				}
				if !strings.Contains(gotBody, `"refund_key":"RF-20261217-AAA111"`) ||
					!strings.Contains(gotBody, `"amount":150000`) ||
					!strings.Contains(gotBody, `"reason":"Customer request"`) {
					t.Errorf("unexpected request JSON body: %s", gotBody)
				}
				if res.RefundID != tc.wantID || res.TransactionStatus != tc.wantTrx {
					t.Errorf("got RefundID=%q TransactionStatus=%q, want %q and %q", res.RefundID, res.TransactionStatus, tc.wantID, tc.wantTrx)
				}
			})
		}
	})

	t.Run("rejects invalid order_id, empty refund_key, or non-positive amount without calling HTTP", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		cfg.CoreAPIBaseURL = srv.URL

		if _, err := cfg.RefundTransaction(context.Background(), "", MidtransRefundRequest{RefundKey: "RK-1", Amount: 1000}); err == nil {
			t.Errorf("expected error for empty orderID")
		}
		if _, err := cfg.RefundTransaction(context.Background(), "FTX-1", MidtransRefundRequest{RefundKey: "   ", Amount: 1000}); err == nil {
			t.Errorf("expected error for empty refund_key")
		}
		if _, err := cfg.RefundTransaction(context.Background(), "FTX-1", MidtransRefundRequest{RefundKey: "RK-1", Amount: 0}); err == nil {
			t.Errorf("expected error for zero refund amount")
		}
		if _, err := cfg.RefundTransaction(context.Background(), "FTX-1", MidtransRefundRequest{RefundKey: "RK-1", Amount: -5000}); err == nil {
			t.Errorf("expected error for negative refund amount")
		}
		if calls.Load() != 0 {
			t.Fatalf("HTTP server must NOT be called for invalid refund params, got %d calls", calls.Load())
		}
	})

	t.Run("HTTP error and Midtrans non-2xx JSON status_code return sanitized error without leaking ServerKey or retrying", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		var httpCalls atomic.Int32
		srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status_message":"Refund rejected with key SB-Mid-server-TEST_ONLY_KEY"}`))
		}))
		defer srvHTTP.Close()

		cfg.CoreAPIBaseURL = srvHTTP.URL
		_, errHTTP := cfg.RefundTransaction(context.Background(), "FTX-2", MidtransRefundRequest{RefundKey: "RK-2", Amount: 50000})
		if errHTTP == nil {
			t.Fatal("expected error for HTTP 409 from Midtrans")
		}
		if httpCalls.Load() != 1 {
			t.Errorf("must NOT auto-retry refund request, got %d calls", httpCalls.Load())
		}
		if IsMidtransTimeoutError(errHTTP) {
			t.Errorf("HTTP 409 error must not be classified as timeout")
		}
		if strings.Contains(errHTTP.Error(), cfg.ServerKey) || strings.Contains(errHTTP.Error(), cfg.SignatureSecretKey) {
			t.Fatalf("error leaked secret: %v", errHTTP)
		}

		// HTTP 200 dengan status_code JSON 412 (pola khas Core API Midtrans saat transaksi tidak eligible refund)
		var bodyCalls atomic.Int32
		srvBodyErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			bodyCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status_code":"412","status_message":"Merchant cannot modify the status of transaction with key SB-Mid-server-TEST_ONLY_KEY"}`))
		}))
		defer srvBodyErr.Close()

		cfg.CoreAPIBaseURL = srvBodyErr.URL
		_, errBody := cfg.RefundTransaction(context.Background(), "FTX-3", MidtransRefundRequest{RefundKey: "RK-3", Amount: 50000})
		if errBody == nil || !strings.Contains(errBody.Error(), "412") {
			t.Fatalf("expected sanitized 412 error, got: %v", errBody)
		}
		if bodyCalls.Load() != 1 {
			t.Errorf("must NOT auto-retry refund request, got %d calls", bodyCalls.Load())
		}
		if strings.Contains(errBody.Error(), cfg.ServerKey) {
			t.Fatalf("error leaked ServerKey: %v", errBody)
		}
	})

	t.Run("timeout returns identifiable ErrMidtransRequestTimeout, never retries automatically, and never leaks ServerKey", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		var calls atomic.Int32
		srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			select {
			case <-time.After(150 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		}))
		defer srvSlow.Close()

		cfg.CoreAPIBaseURL = srvSlow.URL
		cfg.HTTPClient = &http.Client{Timeout: 25 * time.Millisecond}

		_, errTimeout := cfg.RefundTransaction(context.Background(), "FTX-TIMEOUT", MidtransRefundRequest{
			RefundKey: "RK-TIMEOUT",
			Amount:    100000,
		})
		if errTimeout == nil {
			t.Fatal("expected timeout error")
		}
		if !IsMidtransTimeoutError(errTimeout) {
			t.Errorf("expected IsMidtransTimeoutError(err) == true, got %v", errTimeout)
		}
		if calls.Load() != 1 {
			t.Fatalf("timeout MUST NOT trigger automatic retry (risk of double refund), got %d calls", calls.Load())
		}
		if strings.Contains(errTimeout.Error(), cfg.ServerKey) {
			t.Fatalf("timeout error leaked ServerKey: %v", errTimeout)
		}
	})
}

func TestMidtransConfig_GetTransactionStatus(t *testing.T) {
	t.Run("successfully fetches transaction status and refund details using Basic Auth", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		var gotMethod, gotPath, gotUser, gotPass string
		var hasBasic bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotUser, gotPass, hasBasic = r.BasicAuth()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"status_code": "200",
				"status_message": "Success, transaction is found",
				"order_id": "FTX-20261215-001",
				"transaction_id": "trx-999",
				"gross_amount": "315000.00",
				"payment_type": "qris",
				"transaction_status": "partial_refund",
				"refund_amount": "150000.00",
				"refunds": [
					{
						"refund_chargeback_id": 5511,
						"refund_key": "RF-20261217-KEY1",
						"refund_amount": "150000.00",
						"reason": "Partial refund",
						"created_at": "2026-12-17 02:00:00"
					}
				]
			}`))
		}))
		defer srv.Close()

		cfg.CoreAPIBaseURL = srv.URL
		cfg.HTTPClient = srv.Client()

		statusResp, err := cfg.GetTransactionStatus(context.Background(), "FTX-20261215-001")
		if err != nil {
			t.Fatalf("unexpected GetTransactionStatus error: %v", err)
		}
		if gotMethod != http.MethodGet || gotPath != "/v2/FTX-20261215-001/status" {
			t.Errorf("unexpected request %s %s", gotMethod, gotPath)
		}
		if !hasBasic || gotUser != cfg.ServerKey || gotPass != "" {
			t.Errorf("unexpected Basic Auth: has=%v user=%q pass=%q", hasBasic, gotUser, gotPass)
		}
		if statusResp.TransactionStatus != "partial_refund" || statusResp.RefundAmount != "150000.00" ||
			len(statusResp.Refunds) != 1 || statusResp.Refunds[0].RefundKey != "RF-20261217-KEY1" ||
			string(statusResp.Refunds[0].RefundChargebackID) != "5511" {
			t.Errorf("unexpected status response: %+v", statusResp)
		}
	})

	t.Run("accepts expired status_code 407 when transaction_status is expire, and rejects missing transaction 404 or timeout safely", func(t *testing.T) {
		setValidMidtransEnv(t, "sandbox")
		cfg, _ := LoadMidtransConfig()

		srvExpire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status_code":"407","status_message":"Success, transaction is found","order_id":"FTX-EXP","transaction_status":"expire"}`))
		}))
		defer srvExpire.Close()

		cfg.CoreAPIBaseURL = srvExpire.URL
		expResp, err := cfg.GetTransactionStatus(context.Background(), "FTX-EXP")
		if err != nil || expResp.TransactionStatus != "expire" {
			t.Fatalf("expected expire status without error, got resp=%+v err=%v", expResp, err)
		}

		srvNotFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status_code":"404","status_message":"Transaction doesn't exist with key SB-Mid-server-TEST_ONLY_KEY"}`))
		}))
		defer srvNotFound.Close()

		cfg.CoreAPIBaseURL = srvNotFound.URL
		_, err404 := cfg.GetTransactionStatus(context.Background(), "FTX-MISSING")
		if err404 == nil || !strings.Contains(err404.Error(), "404") {
			t.Fatalf("expected 404 error, got: %v", err404)
		}
		if strings.Contains(err404.Error(), cfg.ServerKey) {
			t.Fatalf("error leaked ServerKey: %v", err404)
		}

		srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(150 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		}))
		defer srvSlow.Close()

		cfg.CoreAPIBaseURL = srvSlow.URL
		cfg.HTTPClient = &http.Client{Timeout: 25 * time.Millisecond}
		_, errTimeout := cfg.GetTransactionStatus(context.Background(), "FTX-SLOW")
		if !IsMidtransTimeoutError(errTimeout) {
			t.Errorf("expected IsMidtransTimeoutError == true, got %v", errTimeout)
		}
		if strings.Contains(errTimeout.Error(), cfg.ServerKey) {
			t.Fatalf("timeout error leaked ServerKey: %v", errTimeout)
		}
	})
}
