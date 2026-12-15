package models

import "time"

type Payment struct {
	ID                    int64      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	OrderID               int64      `gorm:"column:order_id;not null" json:"order_id"`
	MetodePembayaran      string     `gorm:"column:metode_pembayaran;type:varchar(50);not null" json:"metode_pembayaran"`
	JumlahBayar           Rupiah     `gorm:"column:jumlah_bayar;type:numeric;not null" json:"jumlah_bayar"`
	BuktiPembayaran       *string    `gorm:"column:bukti_pembayaran;type:text" json:"bukti_pembayaran,omitempty"`
	Status                string     `gorm:"column:status;type:varchar(20);not null;default:'pending'" json:"status"` // pending, verified, rejected
	VerifiedBy            *int64     `gorm:"column:verified_by" json:"verified_by,omitempty"`
	VerifiedAt            *time.Time `gorm:"column:verified_at;type:timestamp" json:"verified_at,omitempty"`
	Notes                 *string    `gorm:"column:notes;type:text" json:"notes,omitempty"`
	MidtransOrderID       *string    `gorm:"column:midtrans_order_id;type:varchar(100);uniqueIndex:payments_midtrans_order_id_key" json:"midtrans_order_id,omitempty"`
	MidtransTransactionID *string    `gorm:"column:midtrans_transaction_id;type:varchar(100)" json:"midtrans_transaction_id,omitempty"`
	PaymentType           *string    `gorm:"column:payment_type;type:varchar(50)" json:"payment_type,omitempty"`
	TransactionStatus     *string    `gorm:"column:transaction_status;type:varchar(30)" json:"transaction_status,omitempty"`
	SettlementTime        *time.Time `gorm:"column:settlement_time;type:timestamp" json:"settlement_time,omitempty"`
	SnapToken             *string    `gorm:"column:snap_token;type:text" json:"-"`
	SnapRedirectURL       *string    `gorm:"column:snap_redirect_url;type:text" json:"-"`
	CreatedAt             time.Time  `gorm:"column:created_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt             time.Time  `gorm:"column:updated_at;type:timestamp;default:CURRENT_TIMESTAMP" json:"updated_at"`

	Order    *Order `gorm:"foreignKey:OrderID;references:ID" json:"order,omitempty"`
	Verifier *User  `gorm:"foreignKey:VerifiedBy;references:ID" json:"verifier,omitempty"`
}

func (Payment) TableName() string {
	return "payments"
}
