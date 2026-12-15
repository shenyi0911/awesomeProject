package dao

import "time"

// PlatformInstanceModel stores process leases. Generation fences stale owners after takeover.
type PlatformInstanceModel struct {
	InstanceID     string    `gorm:"column:instance_id;size:128;primaryKey"`
	OwnerToken     string    `gorm:"column:owner_token;size:128;not null"`
	AdvertiseURL   string    `gorm:"column:advertise_url;size:512;not null;default:''"`
	Generation     int64     `gorm:"column:generation;not null"`
	Status         string    `gorm:"column:status;size:16;not null;index:idx_platform_instances_lease"`
	HeartbeatAt    time.Time `gorm:"column:heartbeat_at;not null"`
	LeaseExpiresAt time.Time `gorm:"column:lease_expires_at;not null;index:idx_platform_instances_lease"`
	CreatedAt      time.Time `gorm:"column:created_at;not null"`
	UpdatedAt      time.Time `gorm:"column:updated_at;not null"`
}

func (PlatformInstanceModel) TableName() string { return "platform_instances" }
