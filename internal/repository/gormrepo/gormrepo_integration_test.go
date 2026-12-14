package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/enum"
	"algorithm-platform/internal/domain/errs"
	"algorithm-platform/internal/repository/dao"
)

// integrationDBName is the dedicated database used by this suite; it is created on demand and
// dropped on exit, so the developer database is never touched.
const integrationDBName = "awesome_test"

var testDB *gorm.DB

// TestMain skips the whole suite when TEST_DSN is unset (plain unit-test runs and the Windows CI
// job), and otherwise provisions a throwaway PostgreSQL database for the tests.
func TestMain(m *testing.M) {
	adminDSN := os.Getenv("TEST_DSN")
	if adminDSN == "" {
		fmt.Println("TEST_DSN not set; skipping repository integration tests")
		os.Exit(0)
	}
	if err := provisionTestDatabase(adminDSN, true); err != nil {
		fmt.Printf("provision integration database failed: %v\n", err)
		os.Exit(1)
	}
	db, err := dao.OpenGORMDB(context.Background(), "postgres", testDSN(adminDSN), true)
	if err != nil {
		fmt.Printf("open integration database failed: %v\n", err)
		_ = provisionTestDatabase(adminDSN, false)
		os.Exit(1)
	}
	testDB = db
	// Keep integration-test output readable: the suite intentionally triggers violations.
	testDB.Logger = logger.Default.LogMode(logger.Silent)

	code := m.Run()

	if err := provisionTestDatabase(adminDSN, false); err != nil {
		fmt.Printf("drop integration database failed: %v\n", err)
	}
	os.Exit(code)
}

// provisionTestDatabase drops (create=true also creates) the throwaway database.
func provisionTestDatabase(adminDSN string, create bool) error {
	admin, err := gorm.Open(postgres.Open(adminDSN), &gorm.Config{})
	if err != nil {
		return err
	}
	if err := admin.Exec(fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", integrationDBName)).Error; err != nil {
		return fmt.Errorf("drop database: %w", err)
	}
	if create {
		if err := admin.Exec(fmt.Sprintf("CREATE DATABASE %s", integrationDBName)).Error; err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	return nil
}

// testDSN rewrites the admin DSN's database name to the integration database.
func testDSN(adminDSN string) string {
	return regexp.MustCompile(`dbname=\S+`).ReplaceAllString(adminDSN, "dbname="+integrationDBName)
}

func resetTables(t *testing.T) {
	t.Helper()
	stmt := `TRUNCATE version_change_logs, version_files, algorithm_versions, algorithms, algorithm_sessions RESTART IDENTITY CASCADE`
	if err := testDB.Exec(stmt).Error; err != nil {
		t.Fatalf("reset tables failed: %v", err)
	}
}

func newAlgorithm(t *testing.T, id, code string, createdAt time.Time) *entity.Algorithm {
	t.Helper()
	a := &entity.Algorithm{
		ID:        id,
		Name:      "算法 " + code,
		Code:      code,
		Author:    "tester",
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	}
	if err := NewGORMAlgorithmRepository(testDB).Create(context.Background(), a); err != nil {
		t.Fatalf("create algorithm %s failed: %v", code, err)
	}
	return a
}

// TestAlgorithmRepoKeysetAndFilters covers the LIKE filters and the afterId keyset cursor.
func TestAlgorithmRepoKeysetAndFilters(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	base := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", base)
	newAlgorithm(t, "algo-2", "demo-2", base.Add(-time.Minute))
	newAlgorithm(t, "algo-3", "demo-3", base.Add(-2*time.Minute))

	repo := NewGORMAlgorithmRepository(testDB)
	filter := func(afterID string) ([]entity.Algorithm, int, error) {
		return repo.List(ctx, requestFilter(afterID))
	}

	page1, total, err := filter("")
	if err != nil || total != 3 || len(page1) != 2 {
		t.Fatalf("first page = %d/%d, %v; want 2/3", len(page1), total, err)
	}
	if page1[0].ID != "algo-1" || page1[1].ID != "algo-2" {
		t.Fatalf("first page order = %v, want [algo-1 algo-2]", ids(page1))
	}

	page2, total, err := filter(page1[1].ID)
	if err != nil || total != 3 || len(page2) != 1 || page2[0].ID != "algo-3" {
		t.Fatalf("keyset page = %v/%d, %v; want [algo-3]/3", ids(page2), total, err)
	}

	if _, _, err := filter("does-not-exist"); errs.KindOf(err) != errs.KindBadRequest {
		t.Fatalf("invalid cursor error kind = %v, want bad request", err)
	}

	byName, total, err := repo.List(ctx, requestFilterByName("demo-2"))
	if err != nil || total != 1 || len(byName) != 1 || byName[0].ID != "algo-2" {
		t.Fatalf("name filter = %v/%d, %v", ids(byName), total, err)
	}

	// Duplicate code maps to a domain conflict.
	dup := &entity.Algorithm{ID: "algo-4", Name: "dup", Code: "demo-1", Author: "x", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := repo.Create(ctx, dup); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("duplicate code error = %v, want conflict", err)
	}
}

func requestFilter(afterID string) request.AlgorithmFilter {
	return request.AlgorithmFilter{AfterID: afterID, Limit: 2}
}

func requestFilterByName(name string) request.AlgorithmFilter {
	return request.AlgorithmFilter{Name: name, Limit: 2}
}

func versionFilterOf(afterID string) request.VersionFilter {
	return request.VersionFilter{AfterID: afterID, Limit: 2}
}

// TestVersionRepoOptimisticLockActivateRollback exercises the transactional status transitions.
func TestVersionRepoOptimisticLockActivateRollback(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	now := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", now)

	repo := NewGORMVersionRepository(testDB)
	v1 := &entity.AlgorithmVersion{
		ID: "ver-1", AlgorithmID: "algo-1", Version: "v1",
		Status: enum.VersionStatusDraft, CreatedAt: now, UpdatedAt: now,
		Files: []entity.AlgorithmFile{
			{Name: "main.py", Path: "versions/ver-1/f1/main.py", Size: 1},
			{Name: "algorithm.yaml", Path: "versions/ver-1/f2/algorithm.yaml", Size: 2},
		},
	}
	if err := repo.Create(ctx, v1); err != nil {
		t.Fatalf("create version failed: %v", err)
	}

	got, err := repo.GetByID(ctx, "ver-1")
	if err != nil || len(got.Files) != 2 {
		t.Fatalf("GetByID = %d files, %v; want 2", len(got.Files), err)
	}
	rev := got.Revision

	// Stale revision is rejected; a fresh one commits and bumps the revision.
	stale := []entity.AlgorithmFile{{Name: "main.py", Path: "versions/ver-1/f3/main.py", Size: 3}}
	if err := repo.SaveFiles(ctx, "ver-1", "algo-1", stale, rev+100); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("stale save error = %v, want conflict", err)
	}
	if err := repo.SaveFiles(ctx, "ver-1", "algo-1", stale, rev); err != nil {
		t.Fatalf("fresh save failed: %v", err)
	}
	got, _ = repo.GetByID(ctx, "ver-1")
	if got.Revision != rev+1 || len(got.Files) != 1 {
		t.Fatalf("after save revision/files = %d/%d", got.Revision, len(got.Files))
	}

	// Publishing v1 makes room for a new draft (the schema enforces one draft per algorithm).
	if err := repo.ActivateVersion(ctx, "algo-1", "ver-1", `[]`); err != nil {
		t.Fatalf("activate v1 failed: %v", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Revision != rev+1 {
		t.Fatalf("publish must not bump revision: got %d, want %d", v.Revision, rev+1)
	}
	// A released version must be immutable even though its revision is unchanged: the status
	// guard in SaveFiles closes the publish-vs-upload race on its own.
	if err := repo.SaveFiles(ctx, "ver-1", "algo-1", stale, rev+1); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("save on released version = %v, want conflict", err)
	}

	v2 := &entity.AlgorithmVersion{
		ID: "ver-2", AlgorithmID: "algo-1", Version: "v2",
		Status: enum.VersionStatusDraft, CreatedAt: now.Add(time.Second), UpdatedAt: now,
	}
	if err := repo.Create(ctx, v2); err != nil {
		t.Fatalf("create v2 failed: %v", err)
	}
	if err := repo.ActivateVersion(ctx, "algo-1", "ver-2", `[]`); err != nil {
		t.Fatalf("activate failed: %v", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Status != enum.VersionStatusReleased || !v.IsActive {
		t.Fatalf("v2 after activate = %s/%v", v.Status, v.IsActive)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Status != enum.VersionStatusArchived || v.IsActive {
		t.Fatalf("v1 after activate = %s/%v", v.Status, v.IsActive)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Revision != 0 {
		t.Fatalf("activate must not bump revision: got %d, want 0", v.Revision)
	}

	if err := repo.RollbackPublish(ctx, "algo-1", "ver-2", "ver-1"); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Status != enum.VersionStatusDraft {
		t.Fatalf("v2 after rollback = %s", v.Status)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Status != enum.VersionStatusReleased || !v.IsActive {
		t.Fatalf("v1 after rollback = %s/%v", v.Status, v.IsActive)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Revision != 0 {
		t.Fatalf("rollback must not bump revision: got %d, want 0", v.Revision)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Revision != rev+1 {
		t.Fatalf("rollback must not bump revision: got %d, want %d", v.Revision, rev+1)
	}

	// Keyset pagination on the version list.
	v3 := &entity.AlgorithmVersion{
		ID: "ver-3", AlgorithmID: "algo-1", Version: "v3",
		Status: enum.VersionStatusArchived, CreatedAt: now.Add(2 * time.Second), UpdatedAt: now,
	}
	if err := repo.Create(ctx, v3); err != nil {
		t.Fatalf("create v3 failed: %v", err)
	}
	all, total, err := repo.ListByAlgorithm(ctx, "algo-1", versionFilterOf(""))
	if err != nil || total != 3 || len(all) != 2 {
		t.Fatalf("version page = %d/%d, %v", len(all), total, err)
	}
	if all[0].ID != "ver-3" || all[1].ID != "ver-2" {
		t.Fatalf("version order = %v", versionIDs(all))
	}
	rest, total, err := repo.ListByAlgorithm(ctx, "algo-1", versionFilterOf(all[1].ID))
	if err != nil || total != 3 || len(rest) != 1 || rest[0].ID != "ver-1" {
		t.Fatalf("version keyset page = %v/%d, %v", versionIDs(rest), total, err)
	}
}

// TestSessionRepoQuotaAndLifecycle covers CreateLimited, Touch and DeleteExpired on a real DB.
func TestSessionRepoQuotaAndLifecycle(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	now := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", now)

	repo := NewGORMSessionRepository(testDB)
	mk := func(id string, expires time.Time) *entity.Session {
		return &entity.Session{
			SessionID: id, AlgorithmCode: "demo-1", Status: enum.StatusActive,
			RequestCount: 1, CreatedAt: now, ExpiresAt: expires, LastActiveAt: now,
		}
	}
	if err := repo.CreateLimited(ctx, mk("sess-1", now.Add(time.Hour)), 1); err != nil {
		t.Fatalf("first CreateLimited failed: %v", err)
	}
	if err := repo.CreateLimited(ctx, mk("sess-2", now.Add(time.Hour)), 1); !errors.Is(err, entity.ErrTooMany) {
		t.Fatalf("second CreateLimited = %v, want ErrTooMany", err)
	}

	if err := repo.Touch(ctx, "sess-1", now.Add(time.Minute), now.Add(2*time.Hour)); err != nil {
		t.Fatalf("touch failed: %v", err)
	}
	sess, err := repo.Get(ctx, "sess-1")
	if err != nil || sess.RequestCount != 2 {
		t.Fatalf("Get after touch = %+v, %v", sess, err)
	}

	n, err := repo.DeleteExpired(ctx, now.Add(3*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("DeleteExpired = %d, %v; want 1", n, err)
	}
	if _, err := repo.Get(ctx, "sess-1"); !errors.Is(err, entity.ErrNotFound) {
		t.Fatalf("Get after expiry = %v, want ErrNotFound", err)
	}
}

// TestLatestReleasedVersionJoin verifies the resolver used by the release gate.
func TestLatestReleasedVersionJoin(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	now := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", now)
	repo := NewGORMVersionRepository(testDB)

	if id, _, status, err := repo.LatestReleasedVersion(ctx, "demo-1"); err != nil || id != "" || status != "" {
		t.Fatalf("LatestReleasedVersion before publish = (%q,%q), %v; want empty", id, status, err)
	}
	v := &entity.AlgorithmVersion{
		ID: "ver-1", AlgorithmID: "algo-1", Version: "v1",
		Status: enum.VersionStatusReleased, IsActive: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatalf("create released version failed: %v", err)
	}
	id, ver, status, err := repo.LatestReleasedVersion(ctx, "demo-1")
	if err != nil || id != "ver-1" || ver != "v1" || status != "released" {
		t.Fatalf("LatestReleasedVersion = (%q,%q,%q), %v", id, ver, status, err)
	}
	if err := repo.ArchiveVersion(ctx, "ver-1"); err != nil {
		t.Fatalf("archive failed: %v", err)
	}
	if id, _, status, err := repo.LatestReleasedVersion(ctx, "demo-1"); err != nil || id != "" || status != "" {
		t.Fatalf("LatestReleasedVersion after archive = (%q,%q), %v; want empty", id, status, err)
	}
}

func ids(list []entity.Algorithm) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.ID
	}
	return out
}

func versionIDs(list []entity.AlgorithmVersion) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = v.ID
	}
	return out
}
