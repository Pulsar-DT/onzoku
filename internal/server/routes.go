package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) registerRoutes(mux *http.ServeMux) {
	//system_handlers.go
	mux.Handle("/rest/ping.view", s.authenticated(subsonic.PermNone, s.pingHandler))
	mux.Handle("/rest/getLicense.view", s.authenticated(subsonic.PermNone, s.getLicenseHandler))
	mux.Handle("/rest/getOpenSubsonicExtensions.view", http.HandlerFunc(s.getOpenSubsonicExtensionsHandler))
	mux.Handle("/rest/tokenInfo.view", s.authenticated(subsonic.PermNone, s.tokenInfoHandler))

	//browsing_handlers.go
	mux.Handle("/rest/getMusicFolders.view", s.authenticated(subsonic.PermNone, s.getMusicFoldersHandler))
	mux.Handle("/rest/getIndexes.view", s.authenticated(subsonic.PermNone, s.getIndexesHandler))
	mux.Handle("/rest/getMusicDirectory.view", s.authenticated(subsonic.PermNone, s.getMusicDirectoryHandler))
	mux.Handle("/rest/getGenres.view", s.authenticated(subsonic.PermNone, s.getGenresHandler))
	mux.Handle("/rest/getArtists.view", s.authenticated(subsonic.PermNone, s.getArtistsHandler))
	mux.Handle("/rest/getArtist.view", s.authenticated(subsonic.PermNone, s.getArtistHandler))
	mux.Handle("/rest/getAlbum.view", s.authenticated(subsonic.PermNone, s.getAlbumHandler))
	mux.Handle("/rest/getSong.view", s.authenticated(subsonic.PermNone, s.getSongHandler))
	mux.Handle("/rest/getVideos.view", s.authenticated(subsonic.PermNone, s.getVideosHandler))
	mux.Handle("/rest/getVideoInfo.view", s.authenticated(subsonic.PermNone, s.getVideoInfoHandler))
	mux.Handle("/rest/getArtistInfo.view", s.authenticated(subsonic.PermNone, s.getArtistInfoHandler))
	mux.Handle("/rest/getArtistInfo2.view", s.authenticated(subsonic.PermNone, s.getArtistInfo2Handler))
	mux.Handle("/rest/getAlbumInfo.view", s.authenticated(subsonic.PermNone, s.getAlbumInfoHandler))
	mux.Handle("/rest/getAlbumInfo2.view", s.authenticated(subsonic.PermNone, s.getAlbumInfo2Handler))
	mux.Handle("/rest/getSimilarSongs.view", s.authenticated(subsonic.PermNone, s.getSimilarSongsHandler))
	mux.Handle("/rest/getSimilarSongs2.view", s.authenticated(subsonic.PermNone, s.getSimilarSongs2Handler))
	mux.Handle("/rest/getTopSongs.view", s.authenticated(subsonic.PermNone, s.getTopSongsHandler))

	//album_song_lists_handlers.go
	mux.Handle("/rest/getAlbumList.view", s.authenticated(subsonic.PermNone, s.getAlbumListHandler))
	mux.Handle("/rest/getAlbumList2.view", s.authenticated(subsonic.PermNone, s.getAlbumList2Handler))
	mux.Handle("/rest/getRandomSongs.view", s.authenticated(subsonic.PermNone, s.getRandomSongsHandler))
	mux.Handle("/rest/getSongsByGenre.view", s.authenticated(subsonic.PermNone, s.getSongsByGenreHandler))
	mux.Handle("/rest/getNowPlaying.view", s.authenticated(subsonic.PermNone, s.getNowPlayingHandler))
	mux.Handle("/rest/getStarred.view", s.authenticated(subsonic.PermNone, s.getStarredHandler))
	mux.Handle("/rest/getStarred2.view", s.authenticated(subsonic.PermNone, s.getStarred2Handler))

	//searching_handlers.go
	mux.Handle("/rest/search.view", s.authenticated(subsonic.PermNone, s.searchHandler))
	mux.Handle("/rest/search2.view", s.authenticated(subsonic.PermNone, s.search2Handler))
	mux.Handle("/rest/search3.view", s.authenticated(subsonic.PermNone, s.search3Handler))

	//playlists_handlers.go
	mux.Handle("/rest/getPlaylists.view", s.authenticated(subsonic.PermPlaylist, s.getPlaylistsHandler))
	mux.Handle("/rest/getPlaylist.view", s.authenticated(subsonic.PermPlaylist, s.getPlaylistHandler))
	mux.Handle("/rest/createPlaylist.view", s.authenticated(subsonic.PermPlaylist, s.createPlaylistHandler))
	mux.Handle("/rest/updatePlaylist.view", s.authenticated(subsonic.PermPlaylist, s.updatePlaylistHandler))
	mux.Handle("/rest/deletePlaylist.view", s.authenticated(subsonic.PermPlaylist, s.deletePlaylistHandler))

	//media_retrieval_handlers.go
	mux.Handle("/rest/stream.view", s.authenticated(subsonic.PermStream, s.streamHandler))
	mux.Handle("/rest/download.view", s.authenticated(subsonic.PermDownload, s.downloadHandler))
	mux.Handle("/rest/hls.m3u8", s.authenticated(subsonic.PermStream, s.hlsHandler))
	mux.Handle("/rest/getCaptions.view", s.authenticated(subsonic.PermNone, s.getCaptionsHandler))
	mux.Handle("/rest/getCoverArt.view", s.authenticated(subsonic.PermNone, s.getCoverArtHandler))
	mux.Handle("/rest/getLyrics.view", s.authenticated(subsonic.PermNone, s.getLyricsHandler))
	mux.Handle("/rest/getLyricsBySongId.view", s.authenticated(subsonic.PermNone, s.getLyricsBySongIdHandler))
	mux.Handle("/rest/getAvatar.view", s.authenticated(subsonic.PermNone, s.getAvatarHandler))

	//media_annotation_handlers.go
	mux.Handle("/rest/star.view", s.authenticated(subsonic.PermNone, s.starHandler))
	mux.Handle("/rest/unstar.view", s.authenticated(subsonic.PermNone, s.unstarHandler))
	mux.Handle("/rest/setRating.view", s.authenticated(subsonic.PermNone, s.setRatingHandler))
	mux.Handle("/rest/scrobble.view", s.authenticated(subsonic.PermNone, s.scrobbleHandler))

	//sharing_handlers.go
	mux.Handle("/rest/getShares.view", s.authenticated(subsonic.PermShare, s.getSharesHandler))
	mux.Handle("/rest/createShare.view", s.authenticated(subsonic.PermShare, s.createShareHandler))
	mux.Handle("/rest/updateShare.view", s.authenticated(subsonic.PermShare, s.updateShareHandler))
	mux.Handle("/rest/deleteShare.view", s.authenticated(subsonic.PermShare, s.deleteShareHandler))

	//podcast_handlers.go
	mux.Handle("/rest/getPodcasts.view", s.authenticated(subsonic.PermNone, s.getPodcastsHandler))
	mux.Handle("/rest/getNewestPodcasts.view", s.authenticated(subsonic.PermNone, s.getNewestPodcastsHandler))
	mux.Handle("/rest/refreshPodcasts.view", s.authenticated(subsonic.PermPodcast, s.refreshPodcastsHandler))
	mux.Handle("/rest/createPodcastChannel.view", s.authenticated(subsonic.PermPodcast, s.createPodcastChannelHandler))
	mux.Handle("/rest/deletePodcastChannel.view", s.authenticated(subsonic.PermPodcast, s.deletePodcastChannelHandler))
	mux.Handle("/rest/deletePodcastEpisode.view", s.authenticated(subsonic.PermPodcast, s.deletePodcastEpisodeHandler))
	mux.Handle("/rest/downloadPodcastEpisode.view", s.authenticated(subsonic.PermPodcast, s.downloadPodcastEpisodeHandler))

	//jukebox_handlers.go
	mux.Handle("/rest/jukeboxControl.view", s.authenticated(subsonic.PermJukebox, s.jukeboxControlHandler))

	//internet_radio_handlers.go
	mux.Handle("/rest/getInternetRadioStations.view", s.authenticated(subsonic.PermNone, s.getInternetRadioStationsHandler))
	mux.Handle("/rest/createInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.createInternetRadioStationHandler))
	mux.Handle("/rest/updateInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.updateInternetRadioStationHandler))
	mux.Handle("/rest/deleteInternetRadioStation.view", s.authenticated(subsonic.PermAdmin, s.deleteInternetRadioStationHandler))

	//chat_handlers.go
	mux.Handle("/rest/addChatMessage.view", s.authenticated(subsonic.PermComment, s.addChatMessageHandler))
	mux.Handle("/rest/getChatMessages.view", s.authenticated(subsonic.PermComment, s.getChatMessagesHandler))

	//user_management_handlers.go
	mux.Handle("/rest/getUser.view", s.authenticated(subsonic.PermNone, s.getUserHandler))
	mux.Handle("/rest/getUsers.view", s.authenticated(subsonic.PermAdmin, s.getUsersHandler))
	mux.Handle("/rest/createUser.view", s.authenticated(subsonic.PermAdmin, s.createUserHandler))
	mux.Handle("/rest/updateUser.view", s.authenticated(subsonic.PermAdmin, s.updateUserHandler))
	mux.Handle("/rest/deleteUser.view", s.authenticated(subsonic.PermAdmin, s.deleteUserHandler))
	mux.Handle("/rest/changePassword.view", s.authenticated(subsonic.PermSettings, s.changePasswordHandler))

	//bookmarks_handlers.go
	mux.Handle("/rest/getBookmarks.view", s.authenticated(subsonic.PermNone, s.getBookmarksHandler))
	mux.Handle("/rest/createBookmark.view", s.authenticated(subsonic.PermNone, s.createBookmarkHandler))
	mux.Handle("/rest/deleteBookmark.view", s.authenticated(subsonic.PermNone, s.deleteBookmarkHandler))
	mux.Handle("/rest/getPlayQueue.view", s.authenticated(subsonic.PermNone, s.getPlayQueueHandler))
	mux.Handle("/rest/savePlayQueue.view", s.authenticated(subsonic.PermNone, s.savePlayQueueHandler))
	mux.Handle("/rest/getPlayQueueByIndex.view", s.authenticated(subsonic.PermNone, s.getPlayQueueByIndexHandler))
	mux.Handle("/rest/savePlayQueueByIndex.view", s.authenticated(subsonic.PermNone, s.savePlayQueueByIndexHandler))

	//media_library_scanning_handlers.go
	mux.Handle("/rest/getScanStatus.view", s.authenticated(subsonic.PermNone, s.getScanStatusHandler))
	mux.Handle("/rest/startScan.view", s.authenticated(subsonic.PermAdmin, s.startScanHandler))
}
