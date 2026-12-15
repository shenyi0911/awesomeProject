package dao

import (
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
)

// AlgorithmModel maps the algorithms table. LatestVersion/LatestVersionStatus are
// query-only projections, not columns.
type AlgorithmModel struct {
	ID          string    `gorm:"column:id;size:64;primaryKey;index:idx_algorithms_created,priority:2"`
	Name        string    `gorm:"column:name;size:255;not null"`
	Code        string    `gorm:"column:code;size:64;not null;unique"`
	Description string    `gorm:"column:description;type:text"`
	Category    string    `gorm:"column:category;size:128"`
	Author      string    `gorm:"column:author;size:128"`
	Language    string    `gorm:"column:language;size:32"`
	Scene       string    `gorm:"column:scene;type:text"`
	Stateful    bool      `gorm:"column:stateful;not null;default:false"`
	UpdateUser  string    `gorm:"column:update_user;size:128"`
	Port        int       `gorm:"column:port;type:int;not null;default:0"`
	CreatedAt   time.Time `gorm:"column:created_at;not null;index:idx_algorithms_created,priority:1"`
	UpdatedAt   time.Time `gorm:"column:updated_at;not null"`
}

func (AlgorithmModel) TableName() string { return "algorithms" }

// AlgorithmWithLatest is the list projection: algorithm columns plus the newest version.
type AlgorithmWithLatest struct {
	AlgorithmModel
	LatestVersion       string `gorm:"column:latest_version"`
	LatestVersionStatus string `gorm:"column:latest_version_status"`
}

// VersionModel maps the algorithm_versions table.
type VersionModel struct {
	ID            string    `gorm:"column:id;size:64;primaryKey;index:idx_versions_latest,priority:3"`
	AlgorithmID   string    `gorm:"column:algorithm_id;size:64;not null;index:idx_versions_algorithm;index:idx_versions_latest,priority:1;uniqueIndex:uq_versions_algorithm_version,priority:1"`
	Version       string    `gorm:"column:version;size:64;not null;uniqueIndex:uq_versions_algorithm_version,priority:2"`
	Description   string    `gorm:"column:description;type:text"`
	Status        string    `gorm:"column:status;size:32;not null"`
	IsActive      bool      `gorm:"column:is_active;not null;default:false"`
	EntryPoint    string    `gorm:"column:entry_point;type:text"`
	ParameterSpec string    `gorm:"column:parameter_spec;type:text"`
	ReleaseNote   string    `gorm:"column:release_note;type:text"`
	Revision      int64     `gorm:"column:revision;not null;default:0"`
	CreatedAt     time.Time `gorm:"column:created_at;not null;index:idx_versions_latest,priority:2"`
	UpdatedAt     time.Time `gorm:"column:updated_at;not null"`

	Algorithm AlgorithmModel `gorm:"foreignKey:AlgorithmID;references:ID;constraint:OnDelete:CASCADE"`
}

func (VersionModel) TableName() string { return "algorithm_versions" }

// VersionFileModel maps the version_files table.
type VersionFileModel struct {
	ID          string    `gorm:"column:id;size:64;primaryKey"`
	VersionID   string    `gorm:"column:version_id;size:64;not null;index:idx_files_version;uniqueIndex:uq_version_files_name,priority:1"`
	AlgorithmID string    `gorm:"column:algorithm_id;size:64;not null"`
	Name        string    `gorm:"column:name;size:255;not null;uniqueIndex:uq_version_files_name,priority:2"`
	Path        string    `gorm:"column:path;type:text;not null"`
	Size        int64     `gorm:"column:size;not null;default:0"`
	Type        string    `gorm:"column:type;size:64"`
	ContentType string    `gorm:"column:content_type;size:128"`
	SortOrder   int       `gorm:"column:sort_order;type:int;not null;default:0"`
	CreatedAt   time.Time `gorm:"column:created_at;not null"`

	Version VersionModel `gorm:"foreignKey:VersionID;references:ID;constraint:OnDelete:CASCADE"`
}

func (VersionFileModel) TableName() string { return "version_files" }

// ChangeLogModel maps the version_change_logs table.
type ChangeLogModel struct {
	ID          string    `gorm:"column:id;size:64;primaryKey;index:idx_changelog_version_time,priority:3"`
	AlgorithmID string    `gorm:"column:algorithm_id;size:64;not null"`
	VersionID   string    `gorm:"column:version_id;size:64;not null;index:idx_changelog_version;index:idx_changelog_version_time,priority:1"`
	Version     string    `gorm:"column:version;size:64;not null"`
	Operator    string    `gorm:"column:operator;size:128"`
	Action      string    `gorm:"column:action;size:32"`
	ChangeTime  time.Time `gorm:"column:change_time;not null;index:idx_changelog_time;index:idx_changelog_version_time,priority:2"`
	ChangeDesc  string    `gorm:"column:change_desc;type:text"`
	FileMD5     string    `gorm:"column:file_md5;size:64"`

	VersionRef VersionModel `gorm:"foreignKey:VersionID;references:ID;constraint:OnDelete:CASCADE"`
}

func (ChangeLogModel) TableName() string { return "version_change_logs" }

// SessionModel maps the algorithm_sessions table.
type SessionModel struct {
	SessionID       string    `gorm:"column:session_id;size:64;primaryKey"`
	AlgorithmCode   string    `gorm:"column:algorithm_code;size:64;not null;index:idx_sessions_code;index:idx_sessions_active,priority:1"`
	Status          string    `gorm:"column:status;size:32;not null;default:active;index:idx_sessions_active,priority:2"`
	RequestCount    int       `gorm:"column:request_count;type:int;not null;default:0"`
	CreatedAt       time.Time `gorm:"column:created_at;not null"`
	ExpiresAt       time.Time `gorm:"column:expires_at;not null;index:idx_sessions_expires;index:idx_sessions_active,priority:3"`
	LastActiveAt    time.Time `gorm:"column:last_active_at;not null"`
	OwnerInstanceID string    `gorm:"column:owner_instance_id;size:128;not null;default:''"`
	OwnerGeneration int64     `gorm:"column:owner_generation;not null;default:0"`
}

func (SessionModel) TableName() string { return "algorithm_sessions" }

// NewAlgorithmModel converts a domain entity into its persisted form.
func NewAlgorithmModel(a *entity.Algorithm) AlgorithmModel {
	return AlgorithmModel{
		ID:          a.ID,
		Name:        a.Name,
		Code:        a.Code,
		Description: a.Description,
		Category:    a.Category,
		Author:      a.Author,
		Language:    string(a.Language),
		Scene:       a.Scene,
		Stateful:    a.Stateful,
		UpdateUser:  a.UpdateUser,
		Port:        a.Port,
		CreatedAt:   a.CreatedAt,
		UpdatedAt:   a.UpdatedAt,
	}
}

// ToEntity converts a stored algorithm row into the domain entity.
func (m AlgorithmModel) ToEntity() *entity.Algorithm {
	return &entity.Algorithm{
		ID:          m.ID,
		Name:        m.Name,
		Code:        m.Code,
		Description: m.Description,
		Category:    m.Category,
		Author:      m.Author,
		Language:    enum.Language(m.Language),
		Scene:       m.Scene,
		Stateful:    m.Stateful,
		UpdateUser:  m.UpdateUser,
		Port:        m.Port,
		CreatedAt:   m.CreatedAt,
		UpdatedAt:   m.UpdatedAt,
	}
}

// ToEntity converts a list projection (algorithm + latest version) into the domain entity.
func (m AlgorithmWithLatest) ToEntity() *entity.Algorithm {
	a := m.AlgorithmModel.ToEntity()
	a.LatestVersion = m.LatestVersion
	a.LatestVersionStatus = m.LatestVersionStatus
	return a
}

// NewVersionModel converts a domain version into its persisted form.
func NewVersionModel(v *entity.AlgorithmVersion) VersionModel {
	return VersionModel{
		ID:            v.ID,
		AlgorithmID:   v.AlgorithmID,
		Version:       v.Version,
		Description:   v.Description,
		Status:        string(v.Status),
		IsActive:      v.IsActive,
		EntryPoint:    v.EntryPoint,
		ParameterSpec: v.ParameterSpec,
		ReleaseNote:   v.ReleaseNote,
		Revision:      v.Revision,
		CreatedAt:     v.CreatedAt,
		UpdatedAt:     v.UpdatedAt,
	}
}

// ToEntity converts a stored version row into the domain entity (files are loaded separately).
func (m VersionModel) ToEntity() *entity.AlgorithmVersion {
	return &entity.AlgorithmVersion{
		ID:            m.ID,
		AlgorithmID:   m.AlgorithmID,
		Version:       m.Version,
		Description:   m.Description,
		Status:        enum.VersionStatus(m.Status),
		IsActive:      m.IsActive,
		EntryPoint:    m.EntryPoint,
		ParameterSpec: m.ParameterSpec,
		ReleaseNote:   m.ReleaseNote,
		Revision:      m.Revision,
		CreatedAt:     m.CreatedAt,
		UpdatedAt:     m.UpdatedAt,
	}
}

// NewVersionFileModel builds a version file row, assigning its position for stable ordering.
func NewVersionFileModel(id, versionID, algorithmID string, f entity.AlgorithmFile, order int, now time.Time) VersionFileModel {
	return VersionFileModel{
		ID:          id,
		VersionID:   versionID,
		AlgorithmID: algorithmID,
		Name:        f.Name,
		Path:        f.Path,
		Size:        f.Size,
		Type:        f.Type,
		ContentType: f.ContentType,
		SortOrder:   order,
		CreatedAt:   now,
	}
}

// ToEntity drops storage-only columns.
func (m VersionFileModel) ToEntity() entity.AlgorithmFile {
	return entity.AlgorithmFile{
		Name:        m.Name,
		Path:        m.Path,
		Size:        m.Size,
		Type:        m.Type,
		ContentType: m.ContentType,
	}
}

// NewChangeLogModel converts an audit record into its persisted form.
func NewChangeLogModel(l *entity.VersionChangeLog) ChangeLogModel {
	return ChangeLogModel{
		ID:          l.ID,
		AlgorithmID: l.AlgorithmID,
		VersionID:   l.VersionID,
		Version:     l.Version,
		Operator:    l.Operator,
		Action:      l.Action,
		ChangeTime:  l.ChangeTime,
		ChangeDesc:  l.ChangeDesc,
		FileMD5:     l.FileMD5,
	}
}

// ToEntity converts a stored change log into the domain entity.
func (m ChangeLogModel) ToEntity() *entity.VersionChangeLog {
	return &entity.VersionChangeLog{
		ID:          m.ID,
		AlgorithmID: m.AlgorithmID,
		VersionID:   m.VersionID,
		Version:     m.Version,
		Operator:    m.Operator,
		Action:      m.Action,
		ChangeTime:  m.ChangeTime,
		ChangeDesc:  m.ChangeDesc,
		FileMD5:     m.FileMD5,
	}
}

// NewSessionModel converts a session into its persisted form.
func NewSessionModel(s *entity.Session) SessionModel {
	return SessionModel{
		SessionID:       s.SessionID,
		AlgorithmCode:   s.AlgorithmCode,
		Status:          s.Status,
		RequestCount:    s.RequestCount,
		CreatedAt:       s.CreatedAt,
		ExpiresAt:       s.ExpiresAt,
		LastActiveAt:    s.LastActiveAt,
		OwnerInstanceID: s.OwnerInstanceID,
		OwnerGeneration: s.OwnerGeneration,
	}
}

// ToEntity converts a stored session row into the domain entity.
func (m SessionModel) ToEntity() *entity.Session {
	return &entity.Session{
		SessionID:       m.SessionID,
		AlgorithmCode:   m.AlgorithmCode,
		Status:          m.Status,
		RequestCount:    m.RequestCount,
		CreatedAt:       m.CreatedAt,
		ExpiresAt:       m.ExpiresAt,
		LastActiveAt:    m.LastActiveAt,
		OwnerInstanceID: m.OwnerInstanceID,
		OwnerGeneration: m.OwnerGeneration,
	}
}
