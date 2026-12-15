package models

import "time"

type PasswordResetOTP struct {
	ID        int64      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	UserID    int        `gorm:"column:user_id;not null;index" json:"user_id"`
	OTPHash   string     `gorm:"column:otp_hash;type:varchar(64);not null" json:"-"`
	ExpiresAt time.Time  `gorm:"column:expires_at;type:timestamptz;not null" json:"expires_at"`
	Attempts  int        `gorm:"column:attempts;not null;default:0" json:"attempts"`
	UsedAt    *time.Time `gorm:"column:used_at;type:timestamptz" json:"used_at,omitempty"`
	CreatedAt time.Time  `gorm:"column:created_at;type:timestamptz;default:CURRENT_TIMESTAMP" json:"created_at"`

	User *User `gorm:"foreignKey:UserID;references:ID" json:"user,omitempty"`
}

func (PasswordResetOTP) TableName() string {
	return "password_reset_otps"
}
