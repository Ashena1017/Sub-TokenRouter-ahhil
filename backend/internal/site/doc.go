// Package site 管理站点展示、公告、页面权限和站长私信。
//
// Start here:
//   - public.go: resolves browser settings for public APIs and embedded HTML.
//   - settings_participant.go: prepares site changes for the combined settings transaction.
//   - share_image.go: validates uploaded covers and identifies their public image resources.
//
// File groups:
//   - admin_settings.go and display_settings.go: administrator settings projection, normalization, and runtime display readers.
//   - public*.go and localization.go: public input allowlists, language resolution, and response assembly.
//   - announcement.go, service.go, ports.go, and expiry.go: announcement contracts, publication, and expiration.
//   - pages.go and navigation.go: page visibility and localized navigation configuration.
//   - share_image.go: bounded cover uploads, descriptors, and digest-addressed reads.
package site
