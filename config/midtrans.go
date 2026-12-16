package config

import (
	"bytes"
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	MidtransEnvironmentSandbox    = "sandbox"
	MidtransEnvironmentProduction = "production"

	MidtransSandboxBaseURL           = "https://app.sandbox.midtrans.com"
	MidtransProductionBaseURL        = "https://app.midtrans.com"
	MidtransSandboxCoreAPIBaseURL    = "https://api.sandbox.midtrans.com"
	MidtransProductionCoreAPIBaseURL = "https://api.midtrans.com"

	defaultMidtransHTTPTimeout = 20 * time.Second
	maxMidtransResponseBytes   = 1 << 20 // 1 MB
)

// ErrMidtransRequestTimeout menandakan permintaan HTTP ke Midtrans melewati batas waktu
// sehingga status transaksi di sisi Midtrans perlu direkonsiliasi terlebih dahulu.
var ErrMidtransRequestTimeout = errors.New("permintaan ke Midtrans mengalami timeout")

// ErrMidtransTransactionNotFound menandakan transaksi belum tercatat di Midtrans Core API (status_code 404).
var ErrMidtransTransactionNotFound = errors.New("Midtrans Core API mengembalikan status_code 404")

// IsMidtransTimeoutError memeriksa apakah error berasal dari timeout permintaan ke Midtrans.
func IsMidtransTimeoutError(err error) bool {
	return errors.Is(err, ErrMidtransRequestTimeout)
}

// MidtransConfig menyimpan konfigurasi Midtrans Snap, Core API, dan verifikasi notifikasi webhook.
type MidtransConfig struct {
	Environment        string
	ServerKey          string
	ClientKey          string
	SignatureSecretKey string
	SnapBaseURL        string
	CoreAPIBaseURL     string
	HTTPClient         *http.Client
}

// SnapTransactionDetails merepresentasikan transaction_details pada Midtrans Snap API.
// Seluruh nominal menggunakan integer Rupiah bulat (tanpa float).
type SnapTransactionDetails struct {
	OrderID     string `json:"order_id"`
	GrossAmount int64  `json:"gross_amount"`
}

// SnapItemDetail merepresentasikan item transaksi pada payload Midtrans Snap API.
type SnapItemDetail struct {
	ID       string `json:"id,omitempty"`
	Price    int64  `json:"price"`
	Quantity int    `json:"quantity"`
	Name     string `json:"name"`
}

// SnapCustomerDetails merepresentasikan customer_details pada payload Midtrans Snap API.
type SnapCustomerDetails struct {
	FirstName string `json:"first_name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
}

// SnapExpiry merepresentasikan pengaturan kedaluwarsa transaksi Snap agar selaras dengan order.expired_at.
type SnapExpiry struct {
	StartTime string `json:"start_time,omitempty"`
	Unit      string `json:"unit,omitempty"`
	Duration  int    `json:"duration,omitempty"`
}

// SnapTransactionRequest adalah payload request pembuatan transaksi POST /snap/v1/transactions.
type SnapTransactionRequest struct {
	TransactionDetails SnapTransactionDetails `json:"transaction_details"`
	ItemDetails        []SnapItemDetail       `json:"item_details,omitempty"`
	CustomerDetails    *SnapCustomerDetails   `json:"customer_details,omitempty"`
	Expiry             *SnapExpiry            `json:"expiry,omitempty"`
	EnabledPayments    []string               `json:"enabled_payments,omitempty"`
}

// SnapTransactionResponse adalah response minimal dari Midtrans Snap API.
type SnapTransactionResponse struct {
	Token       string `json:"token"`
	RedirectURL string `json:"redirect_url"`
}

type snapErrorPayload struct {
	ErrorMessages []string `json:"error_messages"`
	StatusMessage string   `json:"status_message"`
}

// FlexibleString menerima nilai JSON string maupun number sebagai string bersih.
type FlexibleString string

func (fs *FlexibleString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*fs = ""
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*fs = FlexibleString(strings.TrimSpace(s))
		return nil
	}
	*fs = FlexibleString(trimmed)
	return nil
}

// MidtransRefundRequest adalah payload request POST /v2/{order_id}/refund.
// Nominal Amount wajib bilangan bulat Rupiah positif.
type MidtransRefundRequest struct {
	RefundKey string `json:"refund_key"`
	Amount    int64  `json:"amount"`
	Reason    string `json:"reason,omitempty"`
}

// MidtransRefundResponse adalah response dari endpoint Midtrans Core API refund.
type MidtransRefundResponse struct {
	StatusCode         string         `json:"status_code"`
	StatusMessage      string         `json:"status_message"`
	OrderID            string         `json:"order_id"`
	TransactionID      string         `json:"transaction_id"`
	RefundChargebackID FlexibleString `json:"refund_chargeback_id"`
	RefundIDRaw        FlexibleString `json:"refund_id"`
	RefundKey          string         `json:"refund_key"`
	RefundAmount       string         `json:"refund_amount"`
	GrossAmount        string         `json:"gross_amount"`
	PaymentType        string         `json:"payment_type"`
	TransactionStatus  string         `json:"transaction_status"`
	RefundID           string         `json:"-"`
}

// MidtransRefundDetail merepresentasikan entri riwayat refund pada response status transaksi Midtrans.
type MidtransRefundDetail struct {
	RefundChargebackID FlexibleString `json:"refund_chargeback_id"`
	RefundIDRaw        FlexibleString `json:"refund_id"`
	RefundKey          string         `json:"refund_key"`
	RefundAmount       string         `json:"refund_amount"`
	Reason             string         `json:"reason"`
	CreatedAt          string         `json:"created_at"`
}

// MidtransTransactionStatusResponse adalah response dari endpoint GET /v2/{order_id}/status.
type MidtransTransactionStatusResponse struct {
	StatusCode        string                 `json:"status_code"`
	StatusMessage     string                 `json:"status_message"`
	OrderID           string                 `json:"order_id"`
	TransactionID     string                 `json:"transaction_id"`
	GrossAmount       string                 `json:"gross_amount"`
	Currency          string                 `json:"currency"`
	PaymentType       string                 `json:"payment_type"`
	TransactionStatus string                 `json:"transaction_status"`
	FraudStatus       string                 `json:"fraud_status"`
	SettlementTime    string                 `json:"settlement_time"`
	TransactionTime   string                 `json:"transaction_time"`
	RefundAmount      string                 `json:"refund_amount"`
	Refunds           []MidtransRefundDetail `json:"refunds,omitempty"`
}

// LoadMidtransConfig membaca dan memvalidasi konfigurasi Midtrans dari environment variables
// tanpa membocorkan nilai credential pada pesan error.
func LoadMidtransConfig() (*MidtransConfig, error) {
	env := strings.ToLower(strings.TrimSpace(os.Getenv("MIDTRANS_ENVIRONMENT")))
	serverKey := strings.TrimSpace(os.Getenv("MIDTRANS_SERVER_KEY"))
	clientKey := strings.TrimSpace(os.Getenv("MIDTRANS_CLIENT_KEY"))
	signatureKey := strings.TrimSpace(os.Getenv("MIDTRANS_SIGNATURE_KEY"))

	var missing []string
	if env == "" {
		missing = append(missing, "MIDTRANS_ENVIRONMENT")
	}
	if serverKey == "" {
		missing = append(missing, "MIDTRANS_SERVER_KEY")
	}
	if clientKey == "" {
		missing = append(missing, "MIDTRANS_CLIENT_KEY")
	}
	if signatureKey == "" {
		missing = append(missing, "MIDTRANS_SIGNATURE_KEY")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("konfigurasi Midtrans belum lengkap: %s wajib diatur", strings.Join(missing, ", "))
	}

	var snapBaseURL, coreBaseURL string
	switch env {
	case MidtransEnvironmentSandbox:
		snapBaseURL = MidtransSandboxBaseURL
		coreBaseURL = MidtransSandboxCoreAPIBaseURL
	case MidtransEnvironmentProduction:
		snapBaseURL = MidtransProductionBaseURL
		coreBaseURL = MidtransProductionCoreAPIBaseURL
	default:
		return nil, errors.New("MIDTRANS_ENVIRONMENT tidak valid: hanya mendukung 'sandbox' atau 'production'")
	}

	return &MidtransConfig{
		Environment:        env,
		ServerKey:          serverKey,
		ClientKey:          clientKey,
		SignatureSecretKey: signatureKey,
		SnapBaseURL:        snapBaseURL,
		CoreAPIBaseURL:     coreBaseURL,
		HTTPClient: &http.Client{
			Timeout: defaultMidtransHTTPTimeout,
		},
	}, nil
}

// CreateMidtransSnapTransaction memuat konfigurasi Midtrans dari environment dan membuat transaksi Snap.
func CreateMidtransSnapTransaction(ctx context.Context, req SnapTransactionRequest) (*SnapTransactionResponse, error) {
	cfg, err := LoadMidtransConfig()
	if err != nil {
		return nil, err
	}
	return cfg.CreateSnapTransaction(ctx, req)
}

// CreateSnapTransaction mengirim request POST /snap/v1/transactions ke Midtrans Snap API
// menggunakan HTTP Basic Authentication (username = ServerKey, password kosong).
func (c *MidtransConfig) CreateSnapTransaction(ctx context.Context, req SnapTransactionRequest) (*SnapTransactionResponse, error) {
	if strings.TrimSpace(req.TransactionDetails.OrderID) == "" {
		return nil, errors.New("transaction_details.order_id wajib diisi")
	}
	if req.TransactionDetails.GrossAmount <= 0 {
		return nil, errors.New("transaction_details.gross_amount harus lebih dari 0")
	}
	if c != nil && strings.TrimSpace(c.SnapBaseURL) == "" {
		return nil, errors.New("Snap API Base URL wajib diatur")
	}

	bodyBytes, err := c.doJSONRequest(ctx, http.MethodPost, c.SnapBaseURL, "/snap/v1/transactions", req, "Midtrans Snap API")
	if err != nil {
		return nil, err
	}

	var parsed SnapTransactionResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, errors.New("response JSON dari Midtrans Snap API tidak valid")
	}
	if strings.TrimSpace(parsed.Token) == "" || strings.TrimSpace(parsed.RedirectURL) == "" {
		return nil, errors.New("response Midtrans Snap API tidak lengkap: token atau redirect_url kosong")
	}

	return &parsed, nil
}

// RefundTransaction mengirim request POST /v2/{order_id}/refund ke Midtrans Core API
// tepat satu kali tanpa retry otomatis untuk mencegah potensi refund ganda.
func (c *MidtransConfig) RefundTransaction(ctx context.Context, orderID string, req MidtransRefundRequest) (*MidtransRefundResponse, error) {
	cleanOrderID := strings.TrimSpace(orderID)
	if cleanOrderID == "" {
		return nil, errors.New("order_id Midtrans wajib diisi untuk refund")
	}
	cleanRefundKey := strings.TrimSpace(req.RefundKey)
	if cleanRefundKey == "" {
		return nil, errors.New("refund_key wajib diisi untuk refund")
	}
	if req.Amount <= 0 {
		return nil, errors.New("nominal refund harus bilangan bulat Rupiah lebih dari 0")
	}
	if c != nil && strings.TrimSpace(c.CoreAPIBaseURL) == "" {
		return nil, errors.New("Core API Base URL wajib diatur")
	}

	payload := MidtransRefundRequest{
		RefundKey: cleanRefundKey,
		Amount:    req.Amount,
		Reason:    strings.TrimSpace(req.Reason),
	}
	path := fmt.Sprintf("/v2/%s/refund", url.PathEscape(cleanOrderID))
	bodyBytes, err := c.doJSONRequest(ctx, http.MethodPost, c.CoreAPIBaseURL, path, payload, "Midtrans Core API")
	if err != nil {
		return nil, err
	}

	var parsed MidtransRefundResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, errors.New("response JSON refund dari Midtrans Core API tidak valid")
	}

	parsed.RefundID = strings.TrimSpace(string(parsed.RefundChargebackID))
	if parsed.RefundID == "" {
		parsed.RefundID = strings.TrimSpace(string(parsed.RefundIDRaw))
	}

	statusCode := strings.TrimSpace(parsed.StatusCode)
	if statusCode != "" && !strings.HasPrefix(statusCode, "2") {
		safeMsg := strings.TrimSpace(c.redactSecrets(parsed.StatusMessage))
		if safeMsg != "" {
			return nil, fmt.Errorf("Midtrans Core API menolak refund (status_code %s): %s", statusCode, safeMsg)
		}
		return nil, fmt.Errorf("Midtrans Core API menolak refund (status_code %s)", statusCode)
	}

	return &parsed, nil
}

// GetTransactionStatus mengirim request GET /v2/{order_id}/status ke Midtrans Core API
// sebagai dasar rekonsiliasi apabila request refund mengalami timeout.
func (c *MidtransConfig) GetTransactionStatus(ctx context.Context, orderID string) (*MidtransTransactionStatusResponse, error) {
	cleanOrderID := strings.TrimSpace(orderID)
	if cleanOrderID == "" {
		return nil, errors.New("order_id Midtrans wajib diisi untuk cek status")
	}
	if c != nil && strings.TrimSpace(c.CoreAPIBaseURL) == "" {
		return nil, errors.New("Core API Base URL wajib diatur")
	}

	path := fmt.Sprintf("/v2/%s/status", url.PathEscape(cleanOrderID))
	bodyBytes, err := c.doJSONRequest(ctx, http.MethodGet, c.CoreAPIBaseURL, path, nil, "Midtrans Core API")
	if err != nil {
		return nil, err
	}

	var parsed MidtransTransactionStatusResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, errors.New("response JSON status transaksi dari Midtrans Core API tidak valid")
	}

	statusCode := strings.TrimSpace(parsed.StatusCode)
	trxStatus := strings.TrimSpace(parsed.TransactionStatus)
	// Midtrans mengembalikan HTTP 200 dengan status_code 404 saat transaksi tidak ditemukan,
	// sementara status_code 407 tetap disertai transaction_status "expire" yang valid untuk rekonsiliasi.
	if trxStatus == "" && statusCode != "" && !strings.HasPrefix(statusCode, "2") {
		safeMsg := strings.TrimSpace(c.redactSecrets(parsed.StatusMessage))
		if statusCode == "404" {
			if safeMsg != "" {
				return nil, fmt.Errorf("%w: %s", ErrMidtransTransactionNotFound, safeMsg)
			}
			return nil, ErrMidtransTransactionNotFound
		}
		if safeMsg != "" {
			return nil, fmt.Errorf("Midtrans Core API mengembalikan status_code %s: %s", statusCode, safeMsg)
		}
		return nil, fmt.Errorf("Midtrans Core API mengembalikan status_code %s", statusCode)
	}

	return &parsed, nil
}

func isRawTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (c *MidtransConfig) doJSONRequest(ctx context.Context, method, rawBaseURL, path string, reqBody interface{}, apiName string) ([]byte, error) {
	if c == nil {
		return nil, errors.New("konfigurasi Midtrans belum diinisialisasi")
	}
	if strings.TrimSpace(c.ServerKey) == "" {
		return nil, fmt.Errorf("MIDTRANS_SERVER_KEY wajib diatur untuk request %s", apiName)
	}

	baseURL := strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("%s Base URL wajib diatur", apiName)
	}
	lowerBase := strings.ToLower(baseURL)
	if !strings.HasPrefix(lowerBase, "http://") && !strings.HasPrefix(lowerBase, "https://") {
		return nil, fmt.Errorf("%s Base URL harus diawali http:// atau https://", apiName)
	}

	if ctx == nil {
		ctx = context.Background()
	}

	var bodyReader io.Reader
	if reqBody != nil {
		payloadBytes, err := json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("gagal menyusun payload request %s", apiName)
		}
		bodyReader = bytes.NewReader(payloadBytes)
	}

	endpoint := baseURL + path
	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("gagal menyiapkan request ke %s", apiName)
	}
	httpReq.SetBasicAuth(c.ServerKey, "")
	if reqBody != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Set("Accept", "application/json")

	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultMidtransHTTPTimeout}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		if isRawTimeoutError(err) {
			return nil, fmt.Errorf("%w: %s: %s", ErrMidtransRequestTimeout, apiName, c.redactSecrets(err.Error()))
		}
		return nil, fmt.Errorf("gagal menghubungi %s: %s", apiName, c.redactSecrets(err.Error()))
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxMidtransResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("gagal membaca response dari %s", apiName)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, c.formatAPIHTTPError(apiName, resp.StatusCode, bodyBytes)
	}

	return bodyBytes, nil
}

// VerifyNotificationSignature memverifikasi signature notifikasi webhook Midtrans
// memakai SignatureSecretKey (bukan ServerKey) dan rumus resmi:
// SHA512(order_id + status_code + gross_amount + SignatureSecretKey).
func (c *MidtransConfig) VerifyNotificationSignature(orderID, statusCode, grossAmount, signatureKey string) (bool, error) {
	if c == nil {
		return false, errors.New("konfigurasi Midtrans belum diinisialisasi")
	}
	return VerifyMidtransSignature(orderID, statusCode, grossAmount, signatureKey, c.SignatureSecretKey)
}

// VerifyMidtransSignature memverifikasi signature webhook Midtrans dalam waktu konstan
// menggunakan hexadecimal lowercase SHA-512 tanpa mengubah format string gross_amount.
func VerifyMidtransSignature(orderID, statusCode, grossAmount, signatureKey, signatureSecretKey string) (bool, error) {
	if strings.TrimSpace(signatureSecretKey) == "" {
		return false, errors.New("MIDTRANS_SIGNATURE_KEY wajib diatur untuk verifikasi signature")
	}
	if orderID == "" || statusCode == "" || grossAmount == "" {
		return false, errors.New("order_id, status_code, dan gross_amount wajib diisi")
	}
	if signatureKey == "" {
		return false, errors.New("signature_key notifikasi wajib diisi")
	}

	raw := orderID + statusCode + grossAmount + signatureSecretKey
	sum := sha512.Sum512([]byte(raw))
	expectedHex := hex.EncodeToString(sum[:])

	matched := subtle.ConstantTimeCompare([]byte(expectedHex), []byte(signatureKey)) == 1
	return matched, nil
}

func (c *MidtransConfig) formatAPIHTTPError(apiName string, statusCode int, bodyBytes []byte) error {
	var errBody snapErrorPayload
	if err := json.Unmarshal(bodyBytes, &errBody); err == nil {
		if len(errBody.ErrorMessages) > 0 {
			safeMsgs := make([]string, 0, len(errBody.ErrorMessages))
			for _, msg := range errBody.ErrorMessages {
				if trimmed := strings.TrimSpace(c.redactSecrets(msg)); trimmed != "" {
					safeMsgs = append(safeMsgs, trimmed)
				}
			}
			if len(safeMsgs) > 0 {
				return fmt.Errorf("%s mengembalikan error (status %d): %s", apiName, statusCode, strings.Join(safeMsgs, "; "))
			}
		}
		if trimmed := strings.TrimSpace(c.redactSecrets(errBody.StatusMessage)); trimmed != "" {
			return fmt.Errorf("%s mengembalikan error (status %d): %s", apiName, statusCode, trimmed)
		}
	}

	safeBody := strings.TrimSpace(c.redactSecrets(string(bodyBytes)))
	if safeBody != "" {
		if len(safeBody) > 300 {
			safeBody = safeBody[:300]
		}
		return fmt.Errorf("%s mengembalikan error (status %d): %s", apiName, statusCode, safeBody)
	}
	return fmt.Errorf("%s mengembalikan error (status %d)", apiName, statusCode)
}

func (c *MidtransConfig) redactSecrets(input string) string {
	if c == nil || input == "" {
		return input
	}
	out := input
	secrets := []string{
		c.ServerKey,
		c.ClientKey,
		c.SignatureSecretKey,
	}
	if c.ServerKey != "" {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(c.ServerKey+":")))
	}
	for _, s := range secrets {
		if s != "" {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}
