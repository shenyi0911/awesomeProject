package serviceimpl

import (
	"context"
	"strings"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/idgen"
	"algorithm-platform/internal/paging"
	"algorithm-platform/pkg/logger"
)

func (s *versionService) ListChangeLog(ctx context.Context, versionID string, limit, offset int, afterID string) ([]entity.VersionChangeLog, int, error) {
	limit, offset = paging.Normalize(limit, offset)
	return s.verRepo.ListChangeLog(ctx, versionID, limit, offset, afterID)
}

// logChange writes a version change log entry.
func (s *versionService) logChange(ctx context.Context, v *entity.AlgorithmVersion, operator, action, desc, fileMD5 string) {
	entry := &entity.VersionChangeLog{
		ID:          idgen.New("log"),
		AlgorithmID: v.AlgorithmID,
		VersionID:   v.ID,
		Version:     v.Version,
		Operator:    operator,
		Action:      action,
		ChangeTime:  time.Now(),
		ChangeDesc:  desc,
		FileMD5:     fileMD5,
	}
	if err := s.verRepo.CreateChangeLog(ctx, entry); err != nil {
		logger.Warn("write version change log failed", "error", err)
	}
}

func normalizeOperator(op string) string {
	op = strings.TrimSpace(op)
	if op == "" {
		return "system"
	}
	return op
}
