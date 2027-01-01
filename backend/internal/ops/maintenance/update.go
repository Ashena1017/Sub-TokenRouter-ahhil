package maintenance

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/infra/upgrade"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// update.go selects release assets for updates and requested rollbacks, then
// delegates binary installation.
// Preparing a selected version depends on available update or rollback candidates.
// The service delegates release selection to the shared query object, then passes
// only the selected asset metadata to its installer. Local previous-binary rollback
// is a separate installer operation that performs no release-candidate lookup.
// Managed release metadata includes a commit marker so replacement builds under
// one version tag remain discoverable. The installer checks the downloaded
// executable's capabilities before it publishes an update handoff.

// Update eligibility errors distinguish confirmed current versions, failed
// checks, missing installation metadata, and rejected rollback selections before
// any binary replacement starts.
var (
	ErrNoUpdateAvailable         = infraerrors.Conflict("ALREADY_UP_TO_DATE", "no update available; current version is latest")
	ErrUpdateCheckFailed         = infraerrors.ServiceUnavailable("UPDATE_CHECK_FAILED", "Update check failed; verify GitHub access and refresh the version information")
	ErrReleaseMetadataMissing    = infraerrors.ServiceUnavailable("RELEASE_METADATA_MISSING", "Release download information is unavailable; refresh the version information")
	ErrRollbackVersionNotAllowed = infraerrors.BadRequest("ROLLBACK_VERSION_NOT_ALLOWED", "version is not in the allowed rollback list")
)

// ReleaseQueries provides current update information and eligible rollback release selection.
type ReleaseQueries interface {
	// CheckUpdate returns a nonnil comparison view on success. HasUpdate records
	// version ordering independently of ReleaseInfo presence; the shared query can
	// accept cached data with absent metadata. Force controls the initial cache
	// read, and a remote failure can still return a cached view with its warning.
	CheckUpdate(context.Context, bool) (*ops.UpdateInfo, error)
	// ListRollbackVersions returns display metadata for the allowed rollback choices.
	// Selection belongs to the query implementation, keeping the UI's choices and
	// RollbackToVersion's candidate lookup aligned with that same release policy.
	ListRollbackVersions(context.Context) ([]ops.RollbackVersion, error)
	// FetchRollbackCandidates returns eligible nonnil release records for rollback lookup.
	// The shared query filters stable versions older than the running version and
	// bounds its newest-first result to the allowed recent candidate count.
	FetchRollbackCandidates(context.Context) ([]*ops.GitHubRelease, error)
}

// Installer applies selected binary assets or restores the locally retained previous executable.
type Installer interface {
	// Apply prepares a verified candidate for supervised switching under ctx.
	// The adapter checks capabilities and current database compatibility before
	// durable handoff. Success means prepared; persistent supervisor state reports
	// later readiness or recovery after the serving process exits.
	Apply(context.Context, []ops.Asset) error
	// Rollback restores the installer-held previous executable and returns any failure.
	// It has no context parameter, so maintenance checks cancellation before invoking
	// it and leaves an already started local replacement to the installer.
	Rollback() error
}

// UpdateService checks release eligibility and delegates installation to the injected installer.
type UpdateService struct {
	// ReleaseQueries is the supplied shared query instance. Its embedded methods
	// provide the same candidate and update reads used by installation decisions here.
	ReleaseQueries
	installer Installer // selected binary installation executor
}

// NewUpdateService retains the supplied nonnil release-query and installer
// dependencies without starting maintenance work. Release queries remain embedded,
// so callers also use that instance for update and rollback display information.
func NewUpdateService(query ReleaseQueries, installer Installer) *UpdateService {
	return &UpdateService{query, installer}
}

// CheckUpdate combines release ordering with the identity of same-version rebuilds.
// The release body supplies a commit marker written by publication tooling.
// Missing markers retain ordinary version ordering and never invent a target identity.
func (s *UpdateService) CheckUpdate(ctx context.Context, force bool) (*ops.UpdateInfo, error) {
	info, err := s.ReleaseQueries.CheckUpdate(ctx, force)
	if err != nil || info == nil {
		return info, err
	}
	info.CurrentCommit = upgrade.Running.Commit
	if info.ReleaseInfo != nil {
		_, tail, ok := strings.Cut(info.ReleaseInfo.Body, "<!-- tokenrouter-build: ")
		if ok {
			commit, _, closed := strings.Cut(tail, " -->")
			if closed && len(commit) == 40 {
				info.TargetCommit = commit
				if strings.TrimPrefix(info.CurrentVersion, "v") == strings.TrimPrefix(info.LatestVersion, "v") && commit != info.CurrentCommit {
					info.HasUpdate = true
				}
			}
		}
	}
	return info, nil
}

// ListRollbackVersions offers releases declaring managed build metadata.
// Downloaded candidates still undergo capability and database inspection before
// switching. Releases predating that protocol are omitted from the web choices.
func (s *UpdateService) ListRollbackVersions(ctx context.Context) ([]ops.RollbackVersion, error) {
	versions, err := s.ReleaseQueries.ListRollbackVersions(ctx)
	if err != nil {
		return nil, err
	}
	candidates, err := s.FetchRollbackCandidates(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool)
	for _, candidate := range candidates {
		if strings.Contains(candidate.Body, "<!-- tokenrouter-build: ") {
			allowed[strings.TrimPrefix(candidate.TagName, "v")] = true
		}
	}
	result := make([]ops.RollbackVersion, 0)
	for _, version := range versions {
		if allowed[strings.TrimPrefix(version.Version, "v")] {
			result = append(result, version)
		}
	}
	return result, nil
}

// Rollback delegates previous-executable restoration to the retained installer.
// It does not select a release version or accept cancellation itself; callers
// use the maintenance operation wrapper for admission and its pre-call cancellation check.
func (s *UpdateService) Rollback() error { return s.installer.Rollback() }

// PerformUpdate requests forced update information and forwards release assets
// to the installer when HasUpdate is true. It propagates query errors and
// returns ErrNoUpdateAvailable for a confirmed current version. An unsuccessful
// check or missing release metadata receives a distinct error before installation.
//
// Force can still select cached data after a remote fetch failure. Complete
// cached metadata remains usable when it identifies a newer version, while a
// failed check with no available update cannot establish that the installation
// is current. Asset validation belongs to the installer after these checks.
func (s *UpdateService) PerformUpdate(ctx context.Context) error {
	info, err := s.CheckUpdate(ctx, true)
	if err != nil {
		return err
	}

	if info == nil {
		return ErrUpdateCheckFailed
	}
	if !info.HasUpdate {
		if info.Warning != "" {
			return ErrUpdateCheckFailed
		}
		return ErrNoUpdateAvailable
	}
	if info.ReleaseInfo == nil {
		return ErrReleaseMetadataMissing
	}

	return s.installer.Apply(ctx, info.ReleaseInfo.Assets)
}

// RollbackToVersion installs assets from a requested normalized version only when
// that version appears in the query's current rollback candidates. Invalid or
// unmatched targets return ErrRollbackVersionNotAllowed before installation; supported
// prefixes and version validation come from ops.NormalizeRollbackVersion.
func (s *UpdateService) RollbackToVersion(ctx context.Context, version string) error {
	target, ok := ops.NormalizeRollbackVersion(version)
	if !ok {
		return ErrRollbackVersionNotAllowed
	}

	releases, err := s.fetchRollbackCandidates(ctx)
	if err != nil {
		return err
	}

	var match *ops.GitHubRelease
	for _, r := range releases {
		// Candidate tags use the same normalizer as the requested target. An unusable
		// tag produces an empty candidate and cannot match the already validated nonempty target.
		candidateVersion, _ := ops.NormalizeRollbackVersion(r.TagName)
		if candidateVersion == target {
			match = r
			break
		}
	}
	if match == nil {
		return ErrRollbackVersionNotAllowed
	}

	assets := make([]ops.Asset, len(match.Assets))
	for i, a := range match.Assets {
		assets[i] = ops.Asset{
			Name:        a.Name,
			DownloadURL: a.DownloadURL(),
			Size:        a.Size,
		}
	}

	return s.installer.Apply(ctx, assets)
}

// fetchRollbackCandidates returns the retained query instance's allowed release records.
func (s *UpdateService) fetchRollbackCandidates(ctx context.Context) ([]*ops.GitHubRelease, error) {
	return s.FetchRollbackCandidates(ctx)
}
