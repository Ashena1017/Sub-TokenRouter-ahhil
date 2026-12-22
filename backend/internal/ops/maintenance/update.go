package maintenance

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// update.go selects release assets for updates and requested rollbacks, then
// delegates binary installation.
// Installing a selected version depends on available update or rollback candidates.
// The service delegates release selection to the shared query object, then passes
// only the selected asset metadata to its installer. Local previous-binary rollback
// is a separate installer operation that performs no release-candidate lookup.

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
	// Apply installs an appropriate binary from the supplied release assets under ctx.
	// The technical installer owns download, optional checksum verification, extraction,
	// replacement, and compensation; errors return before maintenance reports completion.
	//
	// The binary adapter checks cancellation before replacing the executable, then
	// completes replacement or attempts restoration of its backup on failure. Success
	// means the selected binary is in place, while an error can include a failed
	// compensation outcome that the caller must inspect before requesting restart.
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
