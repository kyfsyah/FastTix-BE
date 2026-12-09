package models

import "time"

type OrganizerRegistrationInvitation struct {
	ID         int        `gorm:"primaryKey;autoIncrement" json:"id"`
	Email      string     `gorm:"column:email;not null" json:"email"`
	InvitedBy  *int       `gorm:"column:invited_by" json:"invited_by,omitempty"`
	TokenHash  string     `gorm:"column:token_hash;type:text;not null;uniqueIndex" json:"-"`
	Status     string     `gorm:"column:status;not null;default:'pending'" json:"status"` // pending, accepted, expired, revoked
	ExpiresAt  time.Time  `gorm:"column:expires_at;type:timestamptz;not null" json:"expires_at"`
	AcceptedAt *time.Time `gorm:"column:accepted_at;type:timestamptz" json:"accepted_at,omitempty"`
	CreatedAt  time.Time  `gorm:"column:created_at;type:timestamptz;default:CURRENT_TIMESTAMP" json:"created_at,omitempty"`
	UpdatedAt  time.Time  `gorm:"column:updated_at;type:timestamptz;default:CURRENT_TIMESTAMP" json:"updated_at,omitempty"`

	Inviter *User `gorm:"foreignKey:InvitedBy;references:ID" json:"inviter,omitempty"`
}

func (OrganizerRegistrationInvitation) TableName() string {
	return "organizer_registration_invitations"
}
