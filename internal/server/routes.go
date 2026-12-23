package server

import (
	"net/http"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/webclient"
)

func view(mux *http.ServeMux, path string, h http.Handler) {
	mux.Handle(path, h)
	if strings.HasSuffix(path, ".view") {
		mux.Handle(strings.TrimSuffix(path, ".view"), h)
	} else {
		mux.Handle(path+".view", h)
	}
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	view(mux, "/rest/ping.view", s.authenticated(subsonic.PermNone, s.pingHandler))
	view(mux, "/rest/getLicense.view", s.authenticated(subsonic.PermNone, s.getLicenseHandler))
	view(mux, "/rest/getOpenSubsonicExtensions.view", http.HandlerFunc(s.getOpenSubsonicExtensionsHandler))
	view(mux, "/rest/tokenInfo.view", s.authenticated(subsonic.PermNone, s.tokenInfoHandler))

	view(mux, "/rest/getMusicFolders.view", s.authenticated(subsonic.PermNone, s.getMusicFoldersHandler))
	view(mux, "/rest/getIndexes.view", s.authenticated(subsonic.PermNone, s.getIndexesHandler))
	view(mux, "/rest/getMusicDirectory.view", s.authenticated(subsonic.PermNone, s.getMusicDirectoryHandler))
	view(mux, "/rest/getGenres.view", s.authenticated(subsonic.PermNone, s.getGenresHandler))
	view(mux, "/rest/getArtists.view", s.authenticated(subsonic.PermNone, s.getArtistsHandler))
	view(mux, "/rest/getArtist.view", s.authenticated(subsonic.PermNone, s.getArtistHandler))
	view(mux, "/rest/getAlbum.view", s.authenticated(subsonic.PermNone, s.getAlbumHandler))
	view(mux, "/rest/getSong.view", s.authenticated(subsonic.PermNone, s.getSongHandler))
	view(mux, "/rest/getVideos.view", s.authenticated(subsonic.PermNone, s.getVideosHandler))
	view(mux, "/rest/getVideoInfo.view", s.authenticated(subsonic.PermNone, s.getVideoInfoHandler))
	view(mux, "/rest/getArtistInfo.view", s.authenticated(subsonic.PermNone, s.getArtistInfoHandler))
	view(mux, "/rest/getArtistInfo2.view", s.authenticated(subsonic.PermNone, s.getArtistInfo2Handler))
	view(mux, "/rest/getAlbumInfo.view", s.authenticated(subsonic.PermNone, s.getAlbumInfoHandler))
	view(mux, "/rest/getAlbumInfo2.view", s.authenticated(subsonic.PermNone, s.getAlbumInfo2Handler))
	view(mux, "/rest/getSimilarSongs.view", s.authenticated(subsonic.PermNone, s.getSimilarSongsHandler))
	view(mux, "/rest/getSimilarSongs2.view", s.authenticated(subsonic.PermNone, s.getSimilarSongs2Handler))
	view(mux, "/rest/getTopSongs.view", s.authenticated(subsonic.PermNone, s.getTopSongsHandler))
	view(mux, "/rest/getSonicSimilarTracks.view", s.authenticated(subsonic.PermNone, s.getSonicSimilarTracksHandler))
	view(mux, "/rest/findSonicPath.view", s.authenticated(subsonic.PermNone, s.findSonicPathHandler))

	view(mux, "/rest/getAlbumList.view", s.authenticated(subsonic.PermNone, s.getAlbumListHandler))
	view(mux, "/rest/getAlbumList2.view", s.authenticated(subsonic.PermNone, s.getAlbumList2Handler))
	view(mux, "/rest/getRandomSongs.view", s.authenticated(subsonic.PermNone, s.getRandomSongsHandler))
	view(mux, "/rest/getSongsByGenre.view", s.authenticated(subsonic.PermNone, s.getSongsByGenreHandler))
	view(mux, "/rest/getNowPlaying.view", s.authenticated(subsonic.PermNone, s.getNowPlayingHandler))
	view(mux, "/rest/getStarred.view", s.authenticated(subsonic.PermNone, s.getStarredHandler))
	view(mux, "/rest/getStarred2.view", s.authenticated(subsonic.PermNone, s.getStarred2Handler))

	view(mux, "/rest/search.view", s.authenticated(subsonic.PermNone, s.searchHandler))
	view(mux, "/rest/search2.view", s.authenticated(subsonic.PermNone, s.search2Handler))
	view(mux, "/rest/search3.view", s.authenticated(subsonic.PermNone, s.search3Handler))

	view(mux, "/rest/getPlaylists.view", s.authenticated(subsonic.PermPlaylist, s.getPlaylistsHandler))
	view(mux, "/rest/getPlaylist.view", s.authenticated(subsonic.PermPlaylist, s.getPlaylistHandler))
	view(mux, "/rest/createPlaylist.view", s.authenticated(subsonic.PermPlaylist, s.createPlaylistHandler))
	view(mux, "/rest/updatePlaylist.view", s.authenticated(subsonic.PermPlaylist, s.updatePlaylistHandler))
	view(mux, "/rest/deletePlaylist.view", s.authenticated(subsonic.PermPlaylist, s.deletePlaylistHandler))

	view(mux, "/rest/stream.view", s.authenticated(subsonic.PermStream, s.streamHandler))
	view(mux, "/rest/download.view", s.authenticated(subsonic.PermDownload, s.downloadHandler))
	view(mux, "/rest/getTranscodeDecision.view", s.authenticated(subsonic.PermStream, s.getTranscodeDecisionHandler))
	view(mux, "/rest/getTranscodeStream.view", s.authenticated(subsonic.PermStream, s.getTranscodeStreamHandler))
	view(mux, "/rest/hls.m3u8", s.authenticated(subsonic.PermStream, s.hlsHandler))
	view(mux, "/rest/hlsSegment.view", s.authenticated(subsonic.PermStream, s.hlsSegmentHandler))
	view(mux, "/rest/getCaptions.view", s.authenticated(subsonic.PermNone, s.getCaptionsHandler))
	view(mux, "/rest/getCoverArt.view", s.authenticated(subsonic.PermNone, s.getCoverArtHandler))
	view(mux, "/rest/onzokuSetCoverArt.view", s.authenticated(subsonic.PermNone, s.onzokuSetCoverArtHandler))
	view(mux, "/rest/onzokuDeleteCoverArt.view", s.authenticated(subsonic.PermNone, s.onzokuDeleteCoverArtHandler))
	mux.Handle("/api/coverArt", s.authenticated(subsonic.PermNone, s.apiCoverArtHandler))
	view(mux, "/rest/getLyrics.view", s.authenticated(subsonic.PermNone, s.getLyricsHandler))
	view(mux, "/rest/getLyricsByArtist.view", s.authenticated(subsonic.PermNone, s.getLyricsByArtistHandler))
	view(mux, "/rest/getLyricsBySongId.view", s.authenticated(subsonic.PermNone, s.getLyricsBySongIdHandler))
	view(mux, "/rest/getLyricProviders.view", s.authenticated(subsonic.PermNone, s.getLyricProvidersHandler))
	view(mux, "/rest/setLyricProviders.view", s.authenticated(subsonic.PermNone, s.setLyricProvidersHandler))
	view(mux, "/rest/getAvatar.view", s.authenticated(subsonic.PermNone, s.getAvatarHandler))
	view(mux, "/rest/onzokuSetAvatar.view", s.authenticated(subsonic.PermNone, s.onzokuSetAvatarHandler))
	view(mux, "/rest/onzokuDeleteAvatar.view", s.authenticated(subsonic.PermNone, s.onzokuDeleteAvatarHandler))
	mux.Handle("/api/avatar", s.authenticated(subsonic.PermNone, s.apiAvatarHandler))

	view(mux, "/rest/star.view", s.authenticated(subsonic.PermNone, s.starHandler))
	view(mux, "/rest/unstar.view", s.authenticated(subsonic.PermNone, s.unstarHandler))
	view(mux, "/rest/setRating.view", s.authenticated(subsonic.PermNone, s.setRatingHandler))
	view(mux, "/rest/scrobble.view", s.authenticated(subsonic.PermNone, s.scrobbleHandler))
	view(mux, "/rest/reportPlayback.view", s.authenticated(subsonic.PermNone, s.reportPlaybackHandler))
	view(mux, "/rest/getScrobbles.view", s.authenticated(subsonic.PermNone, s.getScrobblesHandler))

	view(mux, "/rest/onzoku/integrations", s.authenticated(subsonic.PermNone, s.onzokuIntegrationsHandler))
	view(mux, "/rest/onzoku/integrations/listenBrainz/link", s.authenticated(subsonic.PermNone, s.listenBrainzLinkHandler))
	view(mux, "/rest/onzoku/integrations/listenBrainz/unlink", s.authenticated(subsonic.PermNone, s.listenBrainzUnlinkHandler))
	view(mux, "/rest/onzoku/integrations/listenBrainz/sync", s.authenticated(subsonic.PermNone, s.listenBrainzSyncHandler))
	view(mux, "/rest/onzoku/integrations/musicBrainz/artistInfo", s.authenticated(subsonic.PermNone, s.musicBrainzArtistInfoHandler))
	view(mux, "/rest/onzoku/integrations/musicBrainz/albumInfo", s.authenticated(subsonic.PermNone, s.musicBrainzAlbumInfoHandler))

	view(mux, "/rest/getShares.view", s.authenticated(subsonic.PermShare, s.getSharesHandler))
	view(mux, "/rest/createShare.view", s.authenticated(subsonic.PermShare, s.createShareHandler))
	view(mux, "/rest/updateShare.view", s.authenticated(subsonic.PermShare, s.updateShareHandler))
	view(mux, "/rest/deleteShare.view", s.authenticated(subsonic.PermShare, s.deleteShareHandler))

	mux.Handle("/share/", http.HandlerFunc(s.sharePageHandler))
	view(mux, "/rest/getShare.view", http.HandlerFunc(s.getShareViewHandler))
	view(mux, "/rest/shareStream.view", http.HandlerFunc(s.shareStreamViewHandler))
	view(mux, "/rest/shareLyrics.view", http.HandlerFunc(s.shareLyricsViewHandler))
	view(mux, "/rest/publicCover.view", http.HandlerFunc(s.publicCoverViewHandler))

	view(mux, "/rest/getPodcasts.view", s.authenticated(subsonic.PermNone, s.getPodcastsHandler))
	view(mux, "/rest/getNewestPodcasts.view", s.authenticated(subsonic.PermNone, s.getNewestPodcastsHandler))
	view(mux, "/rest/getPodcastEpisode.view", s.authenticated(subsonic.PermNone, s.getPodcastEpisodeHandler))
	view(mux, "/rest/refreshPodcasts.view", s.authenticated(subsonic.PermPodcast, s.refreshPodcastsHandler))
	view(mux, "/rest/createPodcastChannel.view", s.authenticated(subsonic.PermPodcast, s.createPodcastChannelHandler))
	view(mux, "/rest/deletePodcastChannel.view", s.authenticated(subsonic.PermPodcast, s.deletePodcastChannelHandler))
	view(mux, "/rest/deletePodcastEpisode.view", s.authenticated(subsonic.PermPodcast, s.deletePodcastEpisodeHandler))
	view(mux, "/rest/downloadPodcastEpisode.view", s.authenticated(subsonic.PermPodcast, s.downloadPodcastEpisodeHandler))

	view(mux, "/rest/jukeboxControl.view", s.authenticated(subsonic.PermJukebox, s.jukeboxControlHandler))

	view(mux, "/rest/getInternetRadioStations.view", s.authenticated(subsonic.PermNone, s.getInternetRadioStationsHandler))
	view(mux, "/rest/createInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.createInternetRadioStationHandler))
	view(mux, "/rest/updateInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.updateInternetRadioStationHandler))
	view(mux, "/rest/deleteInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.deleteInternetRadioStationHandler))

	view(mux, "/rest/addChatMessage.view", s.authenticated(subsonic.PermComment, s.addChatMessageHandler))
	view(mux, "/rest/getChatMessages.view", s.authenticated(subsonic.PermComment, s.getChatMessagesHandler))

	view(mux, "/rest/upload.view", s.authenticated(subsonic.PermUpload, s.uploadHandler))

	view(mux, "/rest/getUser.view", s.authenticated(subsonic.PermNone, s.getUserHandler))
	view(mux, "/rest/getUsers.view", s.authenticated(subsonic.PermAdmin, s.getUsersHandler))
	view(mux, "/rest/createUser.view", s.authenticated(subsonic.PermAdmin, s.createUserHandler))
	view(mux, "/rest/updateUser.view", s.authenticated(subsonic.PermAdmin, s.updateUserHandler))
	view(mux, "/rest/deleteUser.view", s.authenticated(subsonic.PermAdmin, s.deleteUserHandler))
	view(mux, "/rest/changePassword.view", s.authenticated(subsonic.PermSettings, s.changePasswordHandler))

	view(mux, "/rest/getBookmarks.view", s.authenticated(subsonic.PermNone, s.getBookmarksHandler))
	view(mux, "/rest/createBookmark.view", s.authenticated(subsonic.PermNone, s.createBookmarkHandler))
	view(mux, "/rest/deleteBookmark.view", s.authenticated(subsonic.PermNone, s.deleteBookmarkHandler))
	view(mux, "/rest/getPlayQueue.view", s.authenticated(subsonic.PermNone, s.getPlayQueueHandler))
	view(mux, "/rest/savePlayQueue.view", s.authenticated(subsonic.PermNone, s.savePlayQueueHandler))
	view(mux, "/rest/getPlayQueueByIndex.view", s.authenticated(subsonic.PermNone, s.getPlayQueueByIndexHandler))
	view(mux, "/rest/savePlayQueueByIndex.view", s.authenticated(subsonic.PermNone, s.savePlayQueueByIndexHandler))

	view(mux, "/rest/getScanStatus.view", s.authenticated(subsonic.PermNone, s.getScanStatusHandler))
	view(mux, "/rest/startScan.view", s.authenticated(subsonic.PermAdmin, s.startScanHandler))

	view(mux, "/rest/onzoku/apiKey", s.authenticated(subsonic.PermNone, s.onzokuAPIKeyHandler))
	view(mux, "/rest/onzoku/scan", s.authenticated(subsonic.PermNone, s.onzokuScanHandler))
	view(mux, "/rest/onzoku/server", s.authenticated(subsonic.PermAdmin, s.onzokuServerHandler))
	view(mux, "/rest/onzoku/settings", s.authenticated(subsonic.PermAdmin, s.onzokuSettingsHandler))
	view(mux, "/rest/onzoku/logs", s.authenticated(subsonic.PermAdmin, s.onzokuLogsHandler))
	view(mux, "/rest/onzoku/logs/download", s.authenticated(subsonic.PermAdmin, s.onzokuLogsDownloadHandler))
	view(mux, "/rest/onzoku/transcodeProfile", s.authenticated(subsonic.PermNone, s.onzokuTranscodeProfileHandler))
	view(mux, "/rest/onzoku/transcodeStats", s.authenticated(subsonic.PermAdmin, s.onzokuTranscodeStatsHandler))
	view(mux, "/rest/onzoku/transcodeClear", s.authenticated(subsonic.PermAdmin, s.onzokuTranscodeClearHandler))
	view(mux, "/rest/onzoku/library", s.authenticated(subsonic.PermAdmin, s.onzokuLibraryHandler))
	view(mux, "/rest/onzoku/lyricsTrace", s.authenticated(subsonic.PermNone, s.lyricsTraceHandler))
	view(mux, "/rest/onzoku/lyrics/raw", s.authenticated(subsonic.PermNone, s.onzokuLyricsRawHandler))
	view(mux, "/rest/onzoku/lyrics/save", s.authenticated(subsonic.PermNone, s.onzokuLyricsSaveHandler))
	view(mux, "/rest/onzoku/lyrics/refetch", s.authenticated(subsonic.PermNone, s.onzokuLyricsRefetchHandler))
	view(mux, "/rest/onzoku/uploadLibrary", s.authenticated(subsonic.PermNone, s.onzokuUploadLibraryHandler))
	view(mux, "/rest/onzoku/user/account", s.authenticated(subsonic.PermNone, s.onzokuUserAccountHandler))
	view(mux, "/rest/onzoku/user/preferences", s.authenticated(subsonic.PermNone, s.onzokuUserPreferencesHandler))
	view(mux, "/rest/onzoku/user/discord-presence", s.authenticated(subsonic.PermNone, s.onzokuDiscordPresenceHandler))
	view(mux, "/rest/onzoku/discordPresence", s.authenticated(subsonic.PermNone, s.onzokuDiscordPresenceHandler))
	view(mux, "/rest/onzoku/discordPresence/qr/start", s.authenticated(subsonic.PermNone, s.onzokuDiscordPresenceQRStartHandler))
	view(mux, "/rest/onzoku/discordPresence/qr/status", s.authenticated(subsonic.PermNone, s.onzokuDiscordPresenceQRStatusHandler))
	view(mux, "/rest/onzoku/discordPresence/qr/cancel", s.authenticated(subsonic.PermNone, s.onzokuDiscordPresenceQRCancelHandler))
	view(mux, "/rest/onzoku/admin/users/invite", s.authenticated(subsonic.PermAdmin, s.onzokuAdminUserInviteHandler))
	view(mux, "/rest/onzoku/admin/users/reset-link", s.authenticated(subsonic.PermAdmin, s.onzokuAdminUserResetLinkHandler))
	view(mux, "/rest/onzokuAdminBackup", s.authenticated(subsonic.PermAdmin, s.onzokuAdminBackupHandler))
	mux.Handle("/api/admin/backup", s.authenticated(subsonic.PermAdmin, s.onzokuAdminBackupHandler))
	view(mux, "/rest/onzoku/invite/info", http.HandlerFunc(s.onzokuInviteInfoHandler))
	view(mux, "/rest/onzoku/invite/accept", http.HandlerFunc(s.onzokuInviteAcceptHandler))
	mux.Handle("/invite/", http.HandlerFunc(s.invitePageHandler))
	mux.Handle("/session/", http.HandlerFunc(s.sessionPageHandler))
	mux.Handle("/pair/", http.HandlerFunc(s.pairPageHandler))

	view(mux, "/rest/onzoku/devicePair/start", http.HandlerFunc(s.onzokuDevicePairStartHandler))
	view(mux, "/rest/onzoku/devicePair/poll", http.HandlerFunc(s.onzokuDevicePairPollHandler))
	view(mux, "/rest/onzoku/devicePair/approve", s.authenticated(subsonic.PermNone, s.onzokuDevicePairApproveHandler))
	view(mux, "/rest/onzoku/getQuickPicks", s.authenticated(subsonic.PermNone, s.onzokuGetQuickPicksHandler))
	view(mux, "/rest/onzoku/stats", s.authenticated(subsonic.PermNone, s.onzokuStatsHandler))
	view(mux, "/rest/onzoku/smartPlaylist", s.authenticated(subsonic.PermPlaylist, s.onzokuSmartPlaylistHandler))
	view(mux, "/rest/onzoku/smartPlaylist/preview", s.authenticated(subsonic.PermPlaylist, s.onzokuSmartPlaylistPreviewHandler))
	view(mux, "/rest/onzoku/playlist/export.m3u8", s.authenticated(subsonic.PermPlaylist, s.onzokuPlaylistExportM3U8Handler))
	view(mux, "/rest/onzoku/playlist/import.m3u8", s.authenticated(subsonic.PermPlaylist, s.onzokuPlaylistImportM3U8Handler))

	view(mux, "/rest/onzoku/sessions", s.authenticated(subsonic.PermNone, s.onzokuSessionsListHandler))
	view(mux, "/rest/onzoku/sessions/create", s.authenticated(subsonic.PermNone, s.onzokuSessionsCreateHandler))
	view(mux, "/rest/onzoku/sessions/join", s.authenticated(subsonic.PermNone, s.onzokuSessionsJoinHandler))
	view(mux, "/rest/onzoku/sessions/leave", s.authenticated(subsonic.PermNone, s.onzokuSessionsLeaveHandler))
	view(mux, "/rest/onzoku/sessions/command", s.authenticated(subsonic.PermNone, s.onzokuSessionsCommandHandler))
	view(mux, "/rest/onzoku/sessions/events", s.authenticated(subsonic.PermNone, s.onzokuSessionsEventsHandler))

	view(mux, "/rest/onzoku/sessions/guest/join", http.HandlerFunc(s.onzokuSessionsGuestJoinHandler))
	view(mux, "/rest/onzoku/sessions/guest/events", http.HandlerFunc(s.onzokuSessionsGuestEventsHandler))
	view(mux, "/rest/onzoku/sessions/guest/state", http.HandlerFunc(s.onzokuSessionsGuestStateHandler))
	view(mux, "/rest/onzoku/sessions/guest/command", http.HandlerFunc(s.onzokuSessionsGuestCommandHandler))
	view(mux, "/rest/onzoku/sessions/guest/leave", http.HandlerFunc(s.onzokuSessionsGuestLeaveHandler))
	view(mux, "/rest/onzoku/sessions/guest/stream", http.HandlerFunc(s.onzokuSessionsGuestStreamHandler))
	view(mux, "/rest/onzoku/sessions/guest/track", http.HandlerFunc(s.onzokuSessionsGuestTrackHandler))
	view(mux, "/rest/onzoku/sessions/guest/coverArt", http.HandlerFunc(s.onzokuSessionsGuestCoverArtHandler))
	view(mux, "/rest/onzoku/sessions/guest/lyrics", http.HandlerFunc(s.onzokuSessionsGuestLyricsHandler))

	view(mux, "/rest/onzoku/sessions/peer/stream", http.HandlerFunc(s.onzokuSessionsPeerStreamHandler))
	view(mux, "/rest/onzoku/sessions/peer/track", http.HandlerFunc(s.onzokuSessionsPeerTrackHandler))
	view(mux, "/rest/onzoku/sessions/peer/coverArt", http.HandlerFunc(s.onzokuSessionsPeerCoverArtHandler))
	view(mux, "/rest/onzoku/sessions/peer/lyrics", http.HandlerFunc(s.onzokuSessionsPeerLyricsHandler))

	view(mux, "/rest/onzoku/tagger/status", s.authenticated(subsonic.PermNone, s.taggerStatusHandler))
	view(mux, "/rest/onzoku/tagger/install", s.authenticated(subsonic.PermAdmin, s.taggerInstallHandler))
	view(mux, "/rest/onzoku/tagger/uninstall", s.authenticated(subsonic.PermAdmin, s.taggerUninstallHandler))
	view(mux, "/rest/onzoku/tagger/config", s.authenticated(subsonic.PermAdmin, s.taggerConfigHandler))
	view(mux, "/rest/onzoku/tagger/previewPath", s.authenticated(subsonic.PermAdmin, s.taggerPreviewPathHandler))
	view(mux, "/rest/onzoku/tagger/queue", s.authenticated(subsonic.PermNone, s.taggerQueueHandler))
	view(mux, "/rest/onzoku/tagger/identify", s.authenticated(subsonic.PermNone, s.taggerIdentifyHandler))
	view(mux, "/rest/onzoku/tagger/apply", s.authenticated(subsonic.PermNone, s.taggerApplyHandler))
	view(mux, "/rest/onzoku/tagger/skip", s.authenticated(subsonic.PermNone, s.taggerSkipHandler))
	view(mux, "/rest/onzoku/tagger/delete", s.authenticated(subsonic.PermNone, s.taggerDeleteHandler))
	view(mux, "/rest/onzoku/tagger/reidentify", s.authenticated(subsonic.PermNone, s.taggerReidentifyHandler))
	view(mux, "/rest/onzokuTaggerReidentify.view", s.authenticated(subsonic.PermNone, s.taggerReidentifyHandler))
	mux.Handle("/api/tagger/queue/reidentify", s.authenticated(subsonic.PermNone, s.taggerReidentifyHandler))
	mux.Handle("/api/tagger/reidentify", s.authenticated(subsonic.PermNone, s.taggerReidentifyHandler))
	view(mux, "/rest/onzoku/tagger/search", s.authenticated(subsonic.PermNone, s.taggerSearchHandler))
	view(mux, "/rest/onzokuTaggerSearch.view", s.authenticated(subsonic.PermNone, s.taggerSearchHandler))
	mux.Handle("/api/tagger/queue/search", s.authenticated(subsonic.PermNone, s.taggerSearchHandler))
	mux.Handle("/api/tagger/search", s.authenticated(subsonic.PermNone, s.taggerSearchHandler))
	view(mux, "/rest/onzoku/tagger/attach", s.authenticated(subsonic.PermNone, s.taggerAttachHandler))
	view(mux, "/rest/onzokuTaggerAttach.view", s.authenticated(subsonic.PermNone, s.taggerAttachHandler))
	mux.Handle("/api/tagger/queue/attach", s.authenticated(subsonic.PermNone, s.taggerAttachHandler))
	mux.Handle("/api/tagger/attach", s.authenticated(subsonic.PermNone, s.taggerAttachHandler))
	view(mux, "/rest/onzoku/tagger/enqueue-library", s.authenticated(subsonic.PermNone, s.taggerEnqueueLibraryHandler))

	view(mux, "/rest/onzoku/tags/song", s.authenticated(subsonic.PermNone, s.onzokuTagsSongHandler))
	view(mux, "/rest/onzoku/tags/album", s.authenticated(subsonic.PermNone, s.onzokuTagsAlbumHandler))
	view(mux, "/rest/onzoku/tags/artist", s.authenticated(subsonic.PermNone, s.onzokuTagsArtistHandler))

	view(mux, "/rest/onzoku/sonic/status", s.authenticated(subsonic.PermNone, s.sonicStatusHandler))
	view(mux, "/rest/onzoku/sonic/install", s.authenticated(subsonic.PermAdmin, s.sonicInstallHandler))
	view(mux, "/rest/onzoku/sonic/uninstall", s.authenticated(subsonic.PermAdmin, s.sonicUninstallHandler))
	view(mux, "/rest/onzoku/sonic/config", s.authenticated(subsonic.PermAdmin, s.sonicConfigHandler))
	view(mux, "/rest/onzoku/sonic/analyze", s.authenticated(subsonic.PermNone, s.sonicAnalyzeHandler))
	view(mux, "/rest/onzoku/sonic/stop", s.authenticated(subsonic.PermAdmin, s.sonicStopHandler))

	// Wave 2B: Webhooks
	view(mux, "/rest/onzokuWebhooks", s.authenticated(subsonic.PermAdmin, s.onzokuWebhooksHandler))
	view(mux, "/rest/onzokuWebhookTest", s.authenticated(subsonic.PermAdmin, s.onzokuWebhookTestHandler))
	mux.Handle("/api/admin/webhooks", s.authenticated(subsonic.PermAdmin, s.onzokuWebhooksHandler))
	mux.Handle("/api/admin/webhooks/", s.authenticated(subsonic.PermAdmin, s.onzokuWebhooksHandler))

	// Wave 2B: Library Health Audit
	view(mux, "/rest/onzokuLibraryHealth", s.authenticated(subsonic.PermAdmin, s.onzokuLibraryHealthHandler))
	mux.Handle("/api/admin/libraryHealth", s.authenticated(subsonic.PermAdmin, s.onzokuLibraryHealthHandler))

	// Wave 2B: Per-User Shared Playlists (AllowedUser)
	view(mux, "/rest/onzokuPlaylistAccess", s.authenticated(subsonic.PermNone, s.onzokuPlaylistAccessHandler))
	mux.Handle("/api/playlists/access", s.authenticated(subsonic.PermNone, s.onzokuPlaylistAccessHandler))

	// Wave 2B: Background Lyrics Prefetch
	view(mux, "/rest/onzokuLyricsPrefetch", s.authenticated(subsonic.PermAdmin, s.onzokuLyricsPrefetchHandler))
	view(mux, "/rest/onzokuLyricsPrefetchStatus", s.authenticated(subsonic.PermAdmin, s.onzokuLyricsPrefetchStatusHandler))
	mux.Handle("/api/admin/lyricsPrefetch", s.authenticated(subsonic.PermAdmin, s.onzokuLyricsPrefetchHandler))

	// Automatic Explicit Song Tagger
	view(mux, "/rest/onzoku/explicit/tagger", s.authenticated(subsonic.PermAdmin, s.onzokuExplicitTaggerHandler))
	view(mux, "/rest/onzoku/explicit/status", s.authenticated(subsonic.PermAdmin, s.onzokuExplicitTaggerStatusHandler))
	view(mux, "/rest/onzokuExplicitTagger", s.authenticated(subsonic.PermAdmin, s.onzokuExplicitTaggerHandler))
	view(mux, "/rest/onzokuExplicitTaggerStatus", s.authenticated(subsonic.PermAdmin, s.onzokuExplicitTaggerStatusHandler))
	mux.Handle("/api/admin/explicitTagger", s.authenticated(subsonic.PermAdmin, s.onzokuExplicitTaggerHandler))

	// Wave 2B: Scrobble Export & Import
	view(mux, "/rest/onzokuExportScrobbles", s.authenticated(subsonic.PermNone, s.onzokuExportScrobblesHandler))
	view(mux, "/rest/onzokuImportScrobbles", s.authenticated(subsonic.PermNone, s.onzokuImportScrobblesHandler))
	mux.Handle("/api/scrobbles/export", s.authenticated(subsonic.PermNone, s.onzokuExportScrobblesHandler))
	mux.Handle("/api/scrobbles/import", s.authenticated(subsonic.PermNone, s.onzokuImportScrobblesHandler))

	// Wave 2B: Audiobook & CUE Chapters
	view(mux, "/rest/onzokuGetChapters", s.authenticated(subsonic.PermNone, s.onzokuGetChaptersHandler))
	mux.Handle("/api/tracks/chapters", s.authenticated(subsonic.PermNone, s.onzokuGetChaptersHandler))

	mux.HandleFunc("/healthz", s.healthzHandler)
	mux.HandleFunc("/readyz", s.readyzHandler)
	mux.HandleFunc("/metrics", s.metricsHandler)

	mux.Handle("/", webclient.Handler(s.config.WebDir, "Onzoku"))
}
