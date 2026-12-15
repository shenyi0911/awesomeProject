package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"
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
	stmt := `TRUNCATE version_change_logs, version_files, algorithm_versions, algorithms, algorithm_sessions, platform_instances RESTART IDENTITY CASCADE`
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

// TestVersionRepoListAllByAlgorithms loads versions and their file metadata in one batch.
func TestVersionRepoListAllByAlgorithms(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	now := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", now)
	newAlgorithm(t, "algo-2", "demo-2", now)
	repo := NewGORMVersionRepository(testDB)

	for _, version := range []*entity.AlgorithmVersion{
		{ID: "ver-1", AlgorithmID: "algo-1", Version: "v1", Status: enum.VersionStatusArchived, CreatedAt: now, UpdatedAt: now,
			Files: []entity.AlgorithmFile{{Name: "main.py", Path: "versions/ver-1/main.py", Size: 10}}},
		{ID: "ver-2", AlgorithmID: "algo-1", Version: "v2", Status: enum.VersionStatusArchived, CreatedAt: now.Add(time.Second), UpdatedAt: now,
			Files: []entity.AlgorithmFile{{Name: "main.py", Path: "versions/ver-2/main.py", Size: 20}}},
		{ID: "ver-3", AlgorithmID: "algo-2", Version: "v1", Status: enum.VersionStatusDraft, CreatedAt: now, UpdatedAt: now,
			Files: []entity.AlgorithmFile{{Name: "main.py", Path: "versions/ver-3/main.py", Size: 30}}},
	} {
		if err := repo.Create(ctx, version); err != nil {
			t.Fatalf("create %s: %v", version.ID, err)
		}
	}

	got, err := repo.ListAllByAlgorithms(ctx, []string{"algo-2", "algo-1", "algo-1"})
	if err != nil {
		t.Fatalf("ListAllByAlgorithms() error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d versions, want 3", len(got))
	}
	if got[0].AlgorithmID != "algo-1" || got[0].ID != "ver-2" || got[1].ID != "ver-1" || got[2].AlgorithmID != "algo-2" {
		t.Fatalf("version order = %v, want algo-1 newest-first then algo-2", versionIDs(got))
	}
	for _, version := range got {
		if len(version.Files) != 1 || version.Files[0].Size == 0 {
			t.Fatalf("version %s files = %+v, want its file metadata", version.ID, version.Files)
		}
	}
}

// TestVersionRepoConcurrentDraftCreation verifies that the per-algorithm row lock
// serializes concurrent draft creation even on databases without partial unique indexes.
func TestVersionRepoConcurrentDraftCreation(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	now := time.Now()
	newAlgorithm(t, "algo-1", "demo-1", now)
	repo := NewGORMVersionRepository(testDB)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 1; i <= 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			v := &entity.AlgorithmVersion{
				ID: fmt.Sprintf("ver-%d", i), AlgorithmID: "algo-1", Version: fmt.Sprintf("v%d", i),
				Status: enum.VersionStatusDraft, CreatedAt: now, UpdatedAt: now,
			}
			results <- repo.Create(ctx, v)
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	succeeded, conflicted := 0, 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errs.KindOf(err) == errs.KindConflict:
			conflicted++
		default:
			t.Fatalf("unexpected create error: %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent draft creates: succeeded=%d conflicted=%d, want 1/1", succeeded, conflicted)
	}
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
	duplicateDraft := &entity.AlgorithmVersion{
		ID: "ver-duplicate-draft", AlgorithmID: "algo-1", Version: "v2",
		Status: enum.VersionStatusDraft, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.Create(ctx, duplicateDraft); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("creating a second draft = %v, want conflict", err)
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

	// A file upload that completes after the publish preflight must invalidate that preflight.
	if _, err := repo.ActivateVersion(ctx, "algo-1", "ver-1", `[]`, rev); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("publish with stale file revision = %v, want conflict", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Status != enum.VersionStatusDraft || v.Revision != rev+1 {
		t.Fatalf("stale publish must leave draft unchanged: status/revision=%s/%d", v.Status, v.Revision)
	}

	// Publishing v1 makes room for a new draft (the repository enforces one draft per algorithm).
	if previous, err := repo.ActivateVersion(ctx, "algo-1", "ver-1", `[]`, rev+1); err != nil || previous != "" {
		t.Fatalf("activate v1 previous=%q err=%v; want empty fallback", previous, err)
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
	if previous, err := repo.ActivateVersion(ctx, "algo-1", "ver-2", `[]`, 0); err != nil || previous != "ver-1" {
		t.Fatalf("activate previous=%q err=%v; want ver-1", previous, err)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Status != enum.VersionStatusReleased || !v.IsActive {
		t.Fatalf("v2 after activate = %s/%v", v.Status, v.IsActive)
	}
	if v, _ := repo.GetByID(ctx, "ver-1"); v.Status != enum.VersionStatusArchived || v.IsActive {
		t.Fatalf("v1 after activate = %s/%v", v.Status, v.IsActive)
	}
	if _, err := repo.ActivateVersion(ctx, "algo-1", "ver-1", `[]`, rev+1); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("publishing an archived version = %v, want conflict", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Revision != 0 {
		t.Fatalf("activate must not bump revision: got %d, want 0", v.Revision)
	}

	if err := repo.RollbackPublish(ctx, "algo-1", "ver-2", "missing-restore"); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("rollback with a missing restore version = %v, want conflict", err)
	}
	if v, _ := repo.GetByID(ctx, "ver-2"); v.Status != enum.VersionStatusReleased || !v.IsActive {
		t.Fatalf("failed rollback must be atomic; v2 status/active=%s/%v", v.Status, v.IsActive)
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
	if err := repo.RollbackPublish(ctx, "algo-1", "ver-2", "ver-1"); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("rolling back a non-released version = %v, want conflict", err)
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
			RequestCount: 1, CreatedAt: now, ExpiresAt: expires, LastActiveAt: now, OwnerInstanceID: "node-a", OwnerGeneration: 3,
		}
	}
	if err := repo.CreateLimited(ctx, mk("sess-1", now.Add(time.Hour)), 1); err != nil {
		t.Fatalf("first CreateLimited failed: %v", err)
	}
	if err := repo.CreateLimited(ctx, mk("sess-2", now.Add(time.Hour)), 1); !errors.Is(err, entity.ErrTooMany) {
		t.Fatalf("second CreateLimited = %v, want ErrTooMany", err)
	}

	if err := repo.ValidateActive(ctx, "sess-1", now); err != nil {
		t.Fatalf("ValidateActive failed: %v", err)
	}
	if err := repo.Touch(ctx, "sess-1", now.Add(time.Minute), now.Add(2*time.Hour)); err != nil {
		t.Fatalf("touch failed: %v", err)
	}
	if err := repo.Touch(ctx, "sess-1", now.Add(3*time.Hour), now.Add(4*time.Hour)); !errors.Is(err, entity.ErrExpired) {
		t.Fatalf("touch of expired session = %v, want ErrExpired", err)
	}
	sess, err := repo.Get(ctx, "sess-1")
	if err != nil || sess.RequestCount != 2 || sess.OwnerInstanceID != "node-a" || sess.OwnerGeneration != 3 {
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
	if err := repo.ArchiveVersion(ctx, "ver-1"); errs.KindOf(err) != errs.KindConflict {
		t.Fatalf("archiving an already archived version = %v, want conflict", err)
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

func TestInstanceLeaseFencing(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	repo := NewGORMInstanceLeaseRepository(testDB)
	lease := &entity.PlatformInstanceLease{InstanceID: "node-test", OwnerToken: "owner-one", AdvertiseURL: "http://node-test:8080"}
	if err := repo.Claim(ctx, lease, 200*time.Millisecond); err != nil {
		t.Fatalf("initial claim: %v", err)
	}
	firstGeneration := lease.Generation
	lease.AdvertiseURL = "http://node-test:8080"
	active, err := repo.GetActive(ctx, "node-test", lease.Generation)
	if err != nil {
		t.Fatalf("lookup active instance: %v", err)
	}
	if active.AdvertiseURL != "http://node-test:8080" {
		t.Fatalf("active endpoint = %q", active.AdvertiseURL)
	}
	if active.OwnerToken != "" {
		t.Fatal("directory lookup must not expose owner token")
	}
	listed, err := repo.ListActive(ctx)
	if err != nil {
		t.Fatalf("list active instances: %v", err)
	}
	if len(listed) != 1 || listed[0].InstanceID != "node-test" {
		t.Fatalf("active directory = %+v", listed)
	}
	if firstGeneration < 1 {
		t.Fatalf("generation = %d", firstGeneration)
	}
	other := &entity.PlatformInstanceLease{InstanceID: "node-test", OwnerToken: "owner-two"}
	if err := repo.Claim(ctx, other, time.Minute); !errors.Is(err, ErrInstanceAlreadyLeased) {
		t.Fatalf("concurrent claim = %v, want ErrInstanceAlreadyLeased", err)
	}
	if err := repo.Renew(ctx, "node-test", "owner-one", firstGeneration, 200*time.Millisecond); err != nil {
		t.Fatalf("current owner renew: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if err := repo.Claim(ctx, other, 2*time.Minute); err != nil {
		t.Fatalf("expired lease takeover: %v", err)
	}
	if other.Generation <= firstGeneration {
		t.Fatalf("generation did not advance: old=%d new=%d", firstGeneration, other.Generation)
	}
	if err := repo.Renew(ctx, "node-test", "owner-one", firstGeneration, time.Minute); !errors.Is(err, ErrInstanceLeaseLost) {
		t.Fatalf("stale owner renew = %v, want ErrInstanceLeaseLost", err)
	}
	ok, err := repo.IsCurrent(ctx, "node-test", "owner-two", other.Generation)
	if err != nil || !ok {
		t.Fatalf("new owner current = %v, %v", ok, err)
	}
}
