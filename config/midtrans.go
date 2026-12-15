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
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	MidtransEnvironmentSandbox    = "sandbox"
	MidtransEnvironmentProduction = "production"

	MidtransSandboxBaseURL    = "https://app.sandbox.midtrans.com"
	MidtransProductionBaseURL = "https://app.midtrans.com"

	defaultMidtransHTTPTimeout = 20 * time.Second
	maxMidtransResponseBytes   = 1 << 20 // 1 MB
)

// MidtransConfig menyimpan konfigurasi Midtrans Snap dan verifikasi notifikasi webhook.
type MidtransConfig struct {
	Environment        string
	ServerKey          string
	ClientKey          string
	SignatureSecretKey string
	SnapBaseURL        string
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

	var baseURL string
	switch env {
	case MidtransEnvironmentSandbox:
		baseURL = MidtransSandboxBaseURL
	case MidtransEnvironmentProduction:
		baseURL = MidtransProductionBaseURL
	default:
		return nil, errors.New("MIDTRANS_ENVIRONMENT tidak valid: hanya mendukung 'sandbox' atau 'production'")
	}

	return &MidtransConfig{
		Environment:        env,
		ServerKey:          serverKey,
		ClientKey:          clientKey,
		SignatureSecretKey: signatureKey,
		SnapBaseURL:        baseURL,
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
	if c == nil {
		return nil, errors.New("konfigurasi Midtrans belum diinisialisasi")
	}
	if strings.TrimSpace(c.ServerKey) == "" {
		return nil, errors.New("MIDTRANS_SERVER_KEY wajib diatur untuk request Snap API")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(c.SnapBaseURL), "/")
	if baseURL == "" {
		return nil, errors.New("Snap API Base URL wajib diatur")
	}
	lowerBase := strings.ToLower(baseURL)
	if !strings.HasPrefix(lowerBase, "http://") && !strings.HasPrefix(lowerBase, "https://") {
		return nil, errors.New("Snap API Base URL harus diawali http:// atau https://")
	}

	if strings.TrimSpace(req.TransactionDetails.OrderID) == "" {
		return nil, errors.New("transaction_details.order_id wajib diisi")
	}
	if req.TransactionDetails.GrossAmount <= 0 {
		return nil, errors.New("transaction_details.gross_amount harus lebih dari 0")
	}

	if ctx == nil {
		ctx = context.Background()
	}

	payloadBytes, err := json.Marshal(req)
	if err != nil {
		return nil, errors.New("gagal menyusun payload transaksi Snap")
	}

	endpoint := baseURL + "/snap/v1/transactions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, errors.New("gagal menyiapkan request ke Midtrans Snap API")
	}
	httpReq.SetBasicAuth(c.ServerKey, "")
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultMidtransHTTPTimeout}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("gagal menghubungi Midtrans Snap API: %s", c.redactSecrets(err.Error()))
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxMidtransResponseBytes))
	if err != nil {
		return nil, errors.New("gagal membaca response dari Midtrans Snap API")
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, c.formatSnapHTTPError(resp.StatusCode, bodyBytes)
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

func (c *MidtransConfig) formatSnapHTTPError(statusCode int, bodyBytes []byte) error {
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
				return fmt.Errorf("Midtrans Snap API mengembalikan error (status %d): %s", statusCode, strings.Join(safeMsgs, "; "))
			}
		}
		if trimmed := strings.TrimSpace(c.redactSecrets(errBody.StatusMessage)); trimmed != "" {
			return fmt.Errorf("Midtrans Snap API mengembalikan error (status %d): %s", statusCode, trimmed)
		}
	}

	safeBody := strings.TrimSpace(c.redactSecrets(string(bodyBytes)))
	if safeBody != "" {
		if len(safeBody) > 300 {
			safeBody = safeBody[:300]
		}
		return fmt.Errorf("Midtrans Snap API mengembalikan error (status %d): %s", statusCode, safeBody)
	}
	return fmt.Errorf("Midtrans Snap API mengembalikan error (status %d)", statusCode)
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
