package app

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/errs"
	"algorithm-platform/internal/domain/port"
)

// launchAfterSyncTimeout bounds each algorithm relaunch after a pull.
const launchAfterSyncTimeout = 5 * time.Minute

// SyncApp is the application service behind both deployments:
//   - the central deployment serves Snapshot/OpenFile;
//   - the offline deployment calls Pull to mirror the central data.
type SyncApp interface {
	Snapshot(ctx context.Context) (*entity.SyncSnapshot, error)
	OpenFile(ctx context.Context, versionID, name string) (io.ReadCloser, *entity.AlgorithmFile, error)
	Pull(ctx context.Context) (*entity.SyncResult, error)
}

// SyncOptions wires the sync application service.
type SyncOptions struct {
	AlgoRepo    port.AlgorithmRepository
	VerRepo     port.VersionRepository
	SyncRepo    port.SyncRepository
	Storage     port.FileStorage
	Sessions    sessionPurger
	Launcher    algorithmRuntime
	Source      port.SyncSource // nil on the central deployment
	Timeout     time.Duration
	Concurrency int
}

// sessionPurger drops local sessions for an algorithm whose data was replaced by a sync.
type sessionPurger interface {
	DeleteByCode(ctx context.Context, code string) error
}

// algorithmRuntime starts or reclaims the process of a synced algorithm.
type algorithmRuntime interface {
	Launch(ctx context.Context, code string) error
	// MaybeKill reclaims the process once the algorithm no longer has a released active version.
	MaybeKill(ctx context.Context, code string)
}

type syncApp struct {
	algoRepo    port.AlgorithmRepository
	verRepo     port.VersionRepository
	syncRepo    port.SyncRepository
	storage     port.FileStorage
	sessions    sessionPurger
	launcher    algorithmRuntime
	source      port.SyncSource
	timeout     time.Duration
	concurrency int
	pullMu      sync.Mutex
}

// NewSyncApp creates the sync application service.
func NewSyncApp(opts SyncOptions) *syncApp {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Minute
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}
	return &syncApp{
		algoRepo:    opts.AlgoRepo,
		verRepo:     opts.VerRepo,
		syncRepo:    opts.SyncRepo,
		storage:     opts.Storage,
		sessions:    opts.Sessions,
		launcher:    opts.Launcher,
		source:      opts.Source,
		timeout:     timeout,
		concurrency: concurrency,
	}
}

// Snapshot builds the central-authoritative export. It reads every algorithm with all versions
// and file references; sessions and change logs stay local and are not exported. Versions and
// their file metadata are fetched in one batch rather than issuing a query pair per algorithm.
// The snapshot is still assembled in memory and serialized as one JSON body; streaming or
// pagination can be introduced independently if the corpus outgrows this model.
func (a *syncApp) Snapshot(ctx context.Context) (*entity.SyncSnapshot, error) {
	algos, err := a.algoRepo.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	algorithmIDs := make([]string, 0, len(algos))
	for i := range algos {
		algorithmIDs = append(algorithmIDs, algos[i].ID)
	}
	versions, err := a.verRepo.ListAllByAlgorithms(ctx, algorithmIDs)
	if err != nil {
		return nil, err
	}
	versionsByAlgorithm := make(map[string][]entity.AlgorithmVersion, len(algos))
	for i := range versions {
		versionsByAlgorithm[versions[i].AlgorithmID] = append(versionsByAlgorithm[versions[i].AlgorithmID], versions[i])
	}

	out := make([]entity.SyncAlgorithm, 0, len(algos))
	for i := range algos {
		algorithmVersions := versionsByAlgorithm[algos[i].ID]
		svs := make([]entity.SyncVersion, 0, len(algorithmVersions))
		for j := range algorithmVersions {
			svs = append(svs, entity.SyncVersion{
				AlgorithmVersion: algorithmVersions[j],
				Revision:         algorithmVersions[j].Revision,
			})
		}
		out = append(out, entity.SyncAlgorithm{Algorithm: algos[i], Versions: svs})
	}
	return &entity.SyncSnapshot{GeneratedAt: time.Now().UTC(), Algorithms: out}, nil
}

// OpenFile looks up one version file and streams its bytes from the central object store.
func (a *syncApp) OpenFile(ctx context.Context, versionID, name string) (io.ReadCloser, *entity.AlgorithmFile, error) {
	if versionID == "" || name == "" {
		return nil, nil, errs.New(errs.KindBadRequest, "versionId and name are required")
	}
	f, err := a.verRepo.GetFile(ctx, versionID, name)
	if err != nil {
		return nil, nil, err
	}
	rc, err := a.storage.Download(ctx, f.Path)
	if err != nil {
		return nil, nil, errs.Wrap(errs.KindBadGateway, err, "download object from storage failed")
	}
	return rc, f, nil
}

// Pull fetches the central snapshot, downloads changed files and applies the result locally.
// One failing algorithm is reported in the result without blocking the others.
func (a *syncApp) Pull(ctx context.Context) (*entity.SyncResult, error) {
	if a.source == nil {
		return nil, errs.New(errs.KindUnavailable, "sync source is not configured (deploy.mode must be offline)")
	}
	// A pull can run for minutes; serialize concurrent requests instead of racing two full
	// mirrors (duplicate downloads, double apply, double relaunch).
	if !a.pullMu.TryLock() {
		return nil, errs.New(errs.KindTooMany, "a sync pull is already running")
	}
	defer a.pullMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	snap, err := a.source.Snapshot(ctx)
	if err != nil {
		return nil, errs.Wrap(errs.KindBadGateway, err, "fetch central snapshot failed")
	}
	res := &entity.SyncResult{
		GeneratedAt: snap.GeneratedAt,
		Launched:    []string{},
		Warnings:    []string{},
		Errors:      []entity.SyncError{},
	}

	var launchCodes, reclaimCodes []string
	for i := range snap.Algorithms {
		sa := &snap.Algorithms[i]
		if sa.Code == "" {
			res.Errors = append(res.Errors, entity.SyncError{Code: "", Error: "snapshot contains an algorithm without code"})
			continue
		}
		if err := a.pullOne(ctx, sa, res); err != nil {
			res.Errors = append(res.Errors, entity.SyncError{Code: sa.Code, Error: err.Error()})
			continue
		}
		if sa.ActiveReleasedVersionID() != "" {
			launchCodes = append(launchCodes, sa.Code)
		} else {
			reclaimCodes = append(reclaimCodes, sa.Code)
		}
	}

	// Relaunch outside the pull deadline: a slow first launch must not leave later algorithms
	// synced but not running.
	for _, code := range launchCodes {
		launchCtx, launchCancel := context.WithTimeout(context.WithoutCancel(ctx), launchAfterSyncTimeout)
		if lerr := a.launcher.Launch(launchCtx, code); lerr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("launch %s failed: %v", code, lerr))
		} else {
			res.Launched = append(res.Launched, code)
		}
		launchCancel()
	}
	// Central archived these algorithms: stop any process still serving the old released version.
	for _, code := range reclaimCodes {
		reclaimCtx, reclaimCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		a.launcher.MaybeKill(reclaimCtx, code)
		reclaimCancel()
	}
	return res, nil
}

// pullOne mirrors one algorithm: skip when identical, download changed files, then apply the
// snapshot atomically.
func (a *syncApp) pullOne(ctx context.Context, sa *entity.SyncAlgorithm, res *entity.SyncResult) error {
	local, err := a.algoRepo.GetByCode(ctx, sa.Code)
	if err != nil && errs.KindOf(err) != errs.KindNotFound {
		return err
	}
	if err != nil {
		local = nil
	}

	var localVersions []entity.AlgorithmVersion
	if local != nil {
		localVersions, err = a.verRepo.ListAllByAlgorithm(ctx, local.ID)
		if err != nil {
			return err
		}
		if sameSnapshot(local, localVersions, sa) {
			res.AlgorithmsSkipped++
			return nil
		}
	}

	downloaded, skipped, err := a.downloadChangedFiles(ctx, local, localVersions, sa)
	res.FilesDownloaded += downloaded
	res.FilesSkipped += skipped
	if err != nil {
		return err
	}

	versions := make([]entity.AlgorithmVersion, 0, len(sa.Versions))
	for i := range sa.Versions {
		versions = append(versions, sa.Versions[i].ToAlgorithmVersion())
	}
	if err := a.syncRepo.ApplyAlgorithmSnapshot(ctx, &sa.Algorithm, versions); err != nil {
		return err
	}
	// The version set changed, so locally cached sessions may point at stale in-process state.
	if a.sessions != nil {
		if err := a.sessions.DeleteByCode(ctx, sa.Code); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("clear sessions for %s failed: %v", sa.Code, err))
		}
	}
	res.AlgorithmsUpdated++
	res.VersionsUpdated += len(sa.Versions)
	return nil
}

// downloadChangedFiles uploads only files that are missing or differ locally, bounded by the
// configured concurrency. Files that already match are counted as skipped.
func (a *syncApp) downloadChangedFiles(ctx context.Context, local *entity.Algorithm, localVersions []entity.AlgorithmVersion, sa *entity.SyncAlgorithm) (int, int, error) {
	localByID := make(map[string]*entity.AlgorithmVersion, len(localVersions))
	if local != nil && local.ID == sa.ID {
		for i := range localVersions {
			localByID[localVersions[i].ID] = &localVersions[i]
		}
	}

	type task struct {
		versionID string
		file      entity.AlgorithmFile
	}
	tasks := make([]task, 0, len(sa.Versions))
	skipped := 0
	for i := range sa.Versions {
		rv := &sa.Versions[i]
		lv := localByID[rv.ID]
		// A version whose revision changed centrally must be re-downloaded in full: the
		// revision bumps on every file replacement, and file metadata carries no content
		// digest, so a same-name/same-size replacement would otherwise never propagate.
		staleVersion := lv == nil || lv.Revision != rv.Revision
		for j := range rv.Files {
			f := rv.Files[j]
			if !staleVersion && hasSameFile(lv.Files, f) {
				skipped++
				continue
			}
			tasks = append(tasks, task{versionID: rv.ID, file: f})
		}
	}
	if len(tasks) == 0 {
		return 0, skipped, nil
	}

	sem := make(chan struct{}, a.concurrency)
	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		done     int
	)
	for _, t := range tasks {
		t := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-dlCtx.Done():
				return
			}
			defer func() { <-sem }()
			if err := a.downloadFile(dlCtx, t.versionID, t.file); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			done++
			mu.Unlock()
		}()
	}
	wg.Wait()
	return done, skipped, firstErr
}

// downloadFile streams one file from the central deployment into the local object store,
// keeping the central object key so runtime staging works unchanged.
func (a *syncApp) downloadFile(ctx context.Context, versionID string, f entity.AlgorithmFile) error {
	if f.Path == "" {
		return errs.New(errs.KindBadGateway, "central snapshot contains a file without object path")
	}
	rc, err := a.source.OpenFile(ctx, versionID, f.Name)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := a.storage.Upload(ctx, f.Path, rc, f.Size, f.ContentType); err != nil {
		return errs.Wrap(errs.KindBadGateway, err, "upload synced object failed")
	}
	return nil
}

// sameSnapshot reports whether the local algorithm already matches the central snapshot.
// Ports and timestamps are ignored: the port is machine-local and timestamps are metadata.
func sameSnapshot(local *entity.Algorithm, localVersions []entity.AlgorithmVersion, remote *entity.SyncAlgorithm) bool {
	if local.ID != remote.ID {
		return false
	}
	c := remote.Algorithm
	if local.Name != c.Name || local.Description != c.Description || local.Category != c.Category ||
		local.Author != c.Author || local.Language != c.Language || local.Scene != c.Scene ||
		local.Stateful != c.Stateful {
		return false
	}
	if len(localVersions) != len(remote.Versions) {
		return false
	}
	byID := make(map[string]*entity.AlgorithmVersion, len(localVersions))
	for i := range localVersions {
		byID[localVersions[i].ID] = &localVersions[i]
	}
	for i := range remote.Versions {
		rv := &remote.Versions[i]
		lv, ok := byID[rv.ID]
		if !ok || !sameVersion(lv, rv) {
			return false
		}
	}
	return true
}

func sameVersion(lv *entity.AlgorithmVersion, rv *entity.SyncVersion) bool {
	if lv.Version != rv.Version || lv.Description != rv.Description || lv.Status != rv.Status ||
		lv.IsActive != rv.IsActive || lv.EntryPoint != rv.EntryPoint || lv.ParameterSpec != rv.ParameterSpec ||
		lv.ReleaseNote != rv.ReleaseNote || lv.Revision != rv.Revision {
		return false
	}
	if len(lv.Files) != len(rv.Files) {
		return false
	}
	for i := range rv.Files {
		if !hasSameFile(lv.Files, rv.Files[i]) {
			return false
		}
	}
	return true
}

// hasSameFile compares the fields that determine whether an object must be downloaded again.
func hasSameFile(files []entity.AlgorithmFile, f entity.AlgorithmFile) bool {
	for i := range files {
		lf := files[i]
		if lf.Name == f.Name && lf.Path == f.Path && lf.Size == f.Size &&
			lf.Type == f.Type && lf.ContentType == f.ContentType {
			return true
		}
	}
	return false
}
