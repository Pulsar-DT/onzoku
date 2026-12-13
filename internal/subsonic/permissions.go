package subsonic

import "github.com/rapidfuge/onzoku/internal/types"

type Permission int

const (
	PermNone Permission = iota
	PermAdmin
	PermSettings
	PermStream
	PermJukebox
	PermDownload
	PermUpload
	PermPlaylist
	PermCoverArt
	PermComment
	PermPodcast
	PermShare
	PermVideoConversion
)

// HasPermission checks if the user has the specific Subsonic permission.
func HasPermission(u *types.User, p Permission) bool {
	switch p {
	case PermNone:
		return true
	case PermAdmin:
		return u.AdminRole
	case PermSettings:
		return u.SettingsRole
	case PermStream:
		return u.StreamRole
	case PermJukebox:
		return u.JukeboxRole
	case PermDownload:
		return u.DownloadRole
	case PermUpload:
		return u.UploadRole
	case PermPlaylist:
		return u.PlaylistRole
	case PermCoverArt:
		return u.CoverArtRole
	case PermComment:
		return u.CommentRole
	case PermPodcast:
		return u.PodcastRole
	case PermShare:
		return u.ShareRole
	case PermVideoConversion:
		return u.VideoConversionRole
	default:
		return false
	}
}
