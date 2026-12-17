package models

import "time"

// Refund merepresentasikan pencatatan pengembalian dana untuk transaksi online maupun offline.
type Refund struct {
	ID                   int64      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	OrderID              int64      `gorm:"column:order_id;not null;index:idx_refunds_order_id" json:"order_id"`
	PaymentID            int64      `gorm:"column:payment_id;not null;index:idx_refunds_payment_id" json:"payment_id"`
	EventID              int        `gorm:"column:event_id;not null;index:idx_refunds_event_id" json:"event_id"`
	RequestedBy          *int       `gorm:"column:requested_by;index:idx_refunds_requested_by" json:"requested_by,omitempty"`
	ProcessedBy          *int       `gorm:"column:processed_by" json:"processed_by,omitempty"`
	RefundType           string     `gorm:"column:refund_type;type:varchar(30);not null" json:"refund_type"`       // customer_request, organizer_cancellation, late_settlement
	RefundChannel        string     `gorm:"column:refund_channel;type:varchar(30);not null" json:"refund_channel"` // midtrans, offline_cash, offline_transfer
	RefundKey            string     `gorm:"column:refund_key;type:varchar(100);not null;uniqueIndex:refunds_refund_key_unique" json:"refund_key"`
	MidtransRefundID     *string    `gorm:"column:midtrans_refund_id;type:varchar(100)" json:"midtrans_refund_id,omitempty"`
	TicketAmount         Rupiah     `gorm:"column:ticket_amount;type:numeric(15,2);not null;default:0" json:"ticket_amount"`
	AdminFeeAmount       Rupiah     `gorm:"column:admin_fee_amount;type:numeric(15,2);not null;default:0" json:"admin_fee_amount"`
	LateSettlementAmount Rupiah     `gorm:"column:late_settlement_amount;type:numeric(15,2);not null;default:0" json:"late_settlement_amount"`
	TotalRefundAmount    Rupiah     `gorm:"column:total_refund_amount;type:numeric(15,2);not null" json:"total_refund_amount"`
	Status               string     `gorm:"column:status;type:varchar(20);not null;default:'pending';index:idx_refunds_status" json:"status"` // pending, processing, succeeded, failed
	Reason               *string    `gorm:"column:reason;type:text" json:"reason,omitempty"`
	ManualReference      *string    `gorm:"column:manual_reference;type:text" json:"manual_reference,omitempty"`
	FailureReason        *string    `gorm:"column:failure_reason;type:text" json:"failure_reason,omitempty"`
	RequestedAt          time.Time  `gorm:"column:requested_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"requested_at"`
	ProcessedAt          *time.Time `gorm:"column:processed_at;type:timestamptz" json:"processed_at,omitempty"`
	CreatedAt            time.Time  `gorm:"column:created_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt            time.Time  `gorm:"column:updated_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"updated_at"`

	Order       *Order       `gorm:"foreignKey:OrderID;references:ID" json:"order,omitempty"`
	Payment     *Payment     `gorm:"foreignKey:PaymentID;references:ID" json:"payment,omitempty"`
	Event       *Event       `gorm:"foreignKey:EventID;references:ID" json:"event,omitempty"`
	Requester   *User        `gorm:"foreignKey:RequestedBy;references:ID" json:"requester,omitempty"`
	Processor   *User        `gorm:"foreignKey:ProcessedBy;references:ID" json:"processor,omitempty"`
	RefundItems []RefundItem `gorm:"foreignKey:RefundID;references:ID" json:"refund_items,omitempty"`
}

func (Refund) TableName() string {
	return "refunds"
}

// RefundItem merepresentasikan detail tiket individual yang tercakup dalam sebuah pengajuan refund.
type RefundItem struct {
	ID                int64     `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	RefundID          int64     `gorm:"column:refund_id;not null;index:idx_refund_items_refund_id" json:"refund_id"`
	TicketID          int64     `gorm:"column:ticket_id;not null;index:idx_refund_items_ticket_id" json:"ticket_id"`
	TicketAmount      Rupiah    `gorm:"column:ticket_amount;type:numeric(15,2);not null" json:"ticket_amount"`
	AdminFeeAmount    Rupiah    `gorm:"column:admin_fee_amount;type:numeric(15,2);not null;default:0" json:"admin_fee_amount"`
	TotalRefundAmount Rupiah    `gorm:"column:total_refund_amount;type:numeric(15,2);not null" json:"total_refund_amount"`
	Status            string    `gorm:"column:status;type:varchar(20);not null;default:'active'" json:"status"` // active, failed, cancelled
	CreatedAt         time.Time `gorm:"column:created_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt         time.Time `gorm:"column:updated_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP" json:"updated_at"`

	Refund *Refund `gorm:"foreignKey:RefundID;references:ID" json:"refund,omitempty"`
	Ticket *Ticket `gorm:"foreignKey:TicketID;references:ID" json:"ticket,omitempty"`
}

func (RefundItem) TableName() string {
	return "refund_items"
}
