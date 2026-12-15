package entity

import "time"

// PlatformInstanceLease identifies one live platform process. Generation is a fencing
// counter: every successful takeover increments it, so stale owners cannot renew or release it.
type PlatformInstanceLease struct {
	InstanceID     string
	OwnerToken     string
	AdvertiseURL   string
	Generation     int64
	Status         string
	HeartbeatAt    time.Time
	LeaseExpiresAt time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}
