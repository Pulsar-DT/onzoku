package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/pulsar-dt/onzoku/internal/cache"
	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/db"
	dbpostgres "github.com/pulsar-dt/onzoku/internal/db/postgres"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/podcast"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/sonic"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
	"github.com/pulsar-dt/onzoku/internal/webhooks"
)

const shutdownGrace = 5 * time.Second

func (s *Server) openDB() (writeDB, readDB *sql.DB, err error) {
	switch s.config.DBEngine {
	case config.DBPostgres:
		s.log.Info("opening database", "engine", config.DBPostgres)
		db, err := dbpostgres.Open(s.config.DBDSN)
		return db, db, err
	case config.DBSQLite:
		s.log.Info("opening database", "engine", config.DBSQLite, "path", s.config.DBPath())
		return dbsqlite.OpenPools(s.config.DBPath())
	default:
		return nil, nil, fmt.Errorf("unknown DB engine %q", s.config.DBEngine)
	}
}

type Server struct {
	store             *db.Store
	cache             *cache.Manager
	config            *config.Config
	trustedProxies    []netip.Prefix
	queue             *QueueManager
	playback          *PlaybackManager
	sharedSessions    *SharedSessionHub
	federatedSessions *FederatedSessionManager
	devicePair        *devicePairManager
	jukebox           *jukeboxState
	scanner           *scanner.Engine
	log               *slog.Logger
	logger            *logging.Logger
	lyricProv         *lyricsProvider

	scanTrigMu   sync.Mutex
	fsWatcher    *scanner.FSWatcher
	watcher      *scanner.Watcher
	scanStop     chan struct{}
	scanTickerWG sync.WaitGroup
	transcoder   *transcoder
	hlsFlight    singleflight.Group

	settingsMu          sync.RWMutex
	settingsWriteMu     sync.Mutex
	observedPublicURLMu sync.RWMutex
	observedPublicURL   string

	mb                 *integrations.MusicBrainzClient
	listenBz           *integrations.ListenBrainzClient
	outbox             *integrations.OutboxWorker
	outboxStop         chan struct{}
	outboxWait         sync.WaitGroup
	listenBzSync       *integrations.ListenBrainzSyncEngine
	artistInfo         *integrations.ArtistInfoEngine
	albumInfo          *integrations.AlbumInfoEngine
	discordPresence    *integrations.DiscordPresenceManager
	discordSyncMu      sync.Mutex
	discordSyncPending map[string]SharedSession
	discordSyncRunning bool
	discordSyncClosed  bool

	podcastWorker  *podcast.Worker
	webhooks       *webhooks.Dispatcher
	lyricsPrefetch *lyricsPrefetchManager
	explicitTagger *explicitTaggerManager
	tagger         *tagger.Manager
	sonic          *sonic.Manager
	sonicCacheMu   sync.Mutex
	sonicCache     *sonic.CorpusCache

	uploadBatchMu sync.Mutex
	uploadBatches map[string]*uploadBatch

	shareVisitMu      sync.Mutex
	shareVisits       map[string]time.Time
	guestAuthLimiter  *sharePassRateLimiter
	inviteAuthLimiter *sharePassRateLimiter
	inviteRedeemMu    sync.Mutex

	startedAt     time.Time
	activeStreams atomic.Int64
	httpMetrics   httpMetrics

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	bgWG         sync.WaitGroup
	shutdownOnce sync.Once
}

func NewServer(conf *config.Config, logger *logging.Logger) (*Server, error) {
	cach, err := cache.New(conf)
	if err != nil {
		return nil, err
	}
	var trustedProxies []netip.Prefix
	if conf != nil {
		if parsed, perr := conf.ParseTrustedProxies(); perr == nil {
			trustedProxies = parsed
		}
	}
	jbLog := logger.With("jukebox")
	var jbBackend JukeboxBackend = noopBackend{}
	if conf != nil {
		jbMode := strings.ToLower(strings.TrimSpace(conf.JukeboxBackend))
		if jbMode == "mpv" || (jbMode == "" && conf.JukeboxEnabled) {
			mpvB, mpvErr := newMPVBackend(conf.MPVPath, conf.DataDir, jbLog)
			if mpvErr != nil {
				jbLog.Warn("mpv jukebox backend unavailable, falling back to in-memory noop backend", "err", mpvErr)
			} else {
				jbBackend = mpvB
				jbLog.Info("jukebox mpv backend enabled", "mpv", conf.MPVPath)
			}
		}
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Server{
		cache:             cach,
		config:            conf,
		trustedProxies:    trustedProxies,
		queue:             NewQueueManager(),
		playback:          NewPlaybackManager(),
		sharedSessions:    NewSharedSessionHub(),
		devicePair:        newDevicePairManager(),
		jukebox:           newJukeboxStateWithBackend(jbBackend, jbLog),
		log:               logger.With("server"),
		logger:            logger,
		startedAt:         time.Now(),
		bgCtx:             bgCtx,
		bgCancel:          bgCancel,
		uploadBatches:     make(map[string]*uploadBatch),
		guestAuthLimiter:  newSharePassRateLimiter(guestAuthMaxFailures, guestAuthWindow),
		inviteAuthLimiter: newSharePassRateLimiter(inviteAuthMaxFailures, inviteAuthWindow),
		lyricProv:         newLyricsProvider(logger.With("lyrics"), conf.DataDir),
		transcoder: newTranscoder(conf.FFmpegPath, conf.TranscodeDir, conf.Cache.TranscodeMB,
			conf.TranscodeWork, logger.With("transcode")),
		sonicCache: sonic.NewCorpusCache(),
	}
	s.transcoder.bgCtx = bgCtx
	s.transcoder.bgWG = &s.bgWG
	s.lyricProv.SetBases(conf.LRCLibBase, conf.LRAredBase, conf.NeteaseBase)
	s.federatedSessions = NewFederatedSessionManager(
		s.sharedSessions,
		conf.DataDir,
		conf.Federation,
		conf.FederationAllowPrivate,
		conf.FederationCacheMB,
		logger.With("federation"),
	)
	s.sharedSessions.SetOnSessionDeleted(s.federatedSessions.CleanupSession)
	s.sharedSessions.SetOnSessionUpdated(s.onSharedSessionUpdated)
	return s, nil
}

func (s *Server) Config() *config.Config { return s.config }

func (s *Server) isFederationEnabled() bool {
	if s.federatedSessions != nil {
		return s.federatedSessions.Enabled()
	}
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	return s.config != nil && s.config.Federation
}

func (s *Server) addWatchTarget(libID int, absPath string) {
	s.scanTrigMu.Lock()
	w := s.watcher
	s.scanTrigMu.Unlock()
	if w != nil {
		if werr := w.AddTarget(libID, absPath); werr != nil {
			s.log.Warn("watcher: add target", "libraryId", libID, "path", absPath, "err", werr)
		}
	}
}

func (s *Server) ensureSonicCache() *sonic.CorpusCache {
	if s == nil {
		return nil
	}
	s.sonicCacheMu.Lock()
	defer s.sonicCacheMu.Unlock()
	if s.sonicCache == nil {
		if s.sonic != nil {
			if c := s.sonic.CorpusCache(); c != nil {
				s.sonicCache = c
			}
		}
		if s.sonicCache == nil {
			s.sonicCache = sonic.NewCorpusCache()
		}
	}
	if s.store != nil && s.store.Users != nil {
		s.sonicCache.SetLibAccessGen(s.store.Users.LibAccessGen)
	}
	return s.sonicCache
}

func (s *Server) invalidateSonicCache() {
	if s == nil {
		return
	}
	if s.store != nil && s.store.Sonic != nil {
		s.store.Sonic.BumpGen()
	}
	if c := s.ensureSonicCache(); c != nil {
		c.InvalidateAll()
	}
}

func (s *Server) invalidateScanCache() {
	if s.cache != nil {
		s.cache.ClearMetadata()
	}
	s.invalidateSonicCache()
}

func (s *Server) Init() (err error) {
	var conn, readConn *sql.DB
	defer func() {
		if err != nil {
			if s.store == nil {
				if readConn != nil && readConn != conn {
					_ = readConn.Close()
				}
				if conn != nil {
					_ = conn.Close()
				}
			}
			s.Shutdown()
		}
	}()

	s.loadRuntimeSettings()

	conn, readConn, err = s.openDB()
	if err != nil {
		return err
	}

	if err = conn.Ping(); err != nil {
		return fmt.Errorf("connecting to %s database: %w", s.config.DBEngine, err)
	}
	if readConn != nil && readConn != conn {
		if err = readConn.Ping(); err != nil {
			return fmt.Errorf("connecting to %s read database: %w", s.config.DBEngine, err)
		}
	}

	s.log.Info("checking database schema")
	switch s.config.DBEngine {
	case config.DBPostgres:
		err = dbpostgres.Migrate(conn, s.log)
	default:
		err = dbsqlite.Apply(conn, s.log)
	}
	if err != nil {
		return err
	}
	s.log.Info("database schema up to date")
	s.store, err = db.NewStoreWithReadPool(conn, readConn)
	if err != nil {
		return err
	}
	if s.config.DBEngine != config.DBPostgres {
		s.store.SetMaintenanceStop(dbsqlite.StartMaintenance(
			conn, dbsqlite.DefaultMaintenanceInterval, s.log.With("scope", "sqlite-maint"),
		))
	}
	s.queue.SetStore(s.store)

	users, err := s.store.Users.GetAllUsers(context.Background())
	if err != nil {
		return err
	}
	if len(users) == 0 {
		adminUser := ""
		adminPass := ""
		if s.config != nil {
			adminUser = strings.TrimSpace(s.config.AdminUser)
			adminPass = s.config.AdminPassword
		}
		if adminUser == "" {
			adminUser = strings.TrimSpace(os.Getenv("ONZOKU_ADMIN_USER"))
		}
		if adminUser == "" {
			adminUser = "admin"
		}
		if !isValidNewUsername(adminUser) {
			return fmt.Errorf("invalid initial admin username %q", adminUser)
		}
		if adminPass == "" {
			adminPass = os.Getenv("ONZOKU_ADMIN_PASSWORD")
		}
		generated := false
		if adminPass == "" {
			var genErr error
			adminPass, genErr = generateInitialAdminPassword()
			if genErr != nil {
				return fmt.Errorf("generate initial admin password: %w", genErr)
			}
			generated = true
		}
		pass, err := subsonic.EncryptPassword(adminPass)
		if err != nil {
			return err
		}
		now := time.Now()
		err = s.store.Users.CreateUser(
			context.Background(),
			&db.UserModel{
				ID:                  subsonic.GenerateID(),
				UserName:            adminUser,
				Name:                adminUser,
				Email:               "",
				Password:            pass,
				LdapAuthenticated:   false,
				LastLoginAt:         sql.NullTime{Time: now, Valid: true},
				LastAccessAt:        sql.NullTime{Time: now, Valid: true},
				RoleAdmin:           true,
				RoleSettings:        true,
				RoleStream:          true,
				RoleJukebox:         true,
				RoleDownload:        true,
				RoleUpload:          true,
				RolePlaylist:        true,
				RoleCoverArt:        true,
				RoleComment:         true,
				RolePodcast:         true,
				RoleShare:           true,
				RoleVideoConversion: true,
				MaxBitRate:          0,
				AvatarLastChanged:   sql.NullTime{Time: now, Valid: true},
				CreatedAt:           now,
				UpdatedAt:           now,
			},
		)
		if err != nil {
			return err
		}
		if generated {
			s.log.Warn(
				"no users found; created initial admin user with one-time generated password — save it now and change it after first login (it will not be logged again)",
				"username", adminUser,
				"password", adminPass,
			)
		} else {
			s.log.Info(
				"no users found; created initial admin user from configuration",
				"username", adminUser,
			)
		}
	}

	if n, err := s.store.NormalizeRelativeLibraryPaths(context.Background()); err != nil {
		s.log.Warn("relative library path normalization", "err", err)
	} else if n > 0 {
		s.log.Warn("normalized relative library root(s) to absolute", "count", n)
	}
	batch := s.config.ScanBatch
	if batch <= 0 {
		if s.config.DBEngine == config.DBPostgres {
			batch = dbpostgres.BatchDefault
		} else {
			batch = dbsqlite.BatchDefault
		}
	}
	s.scanner = scanner.New(s.store, s.config.Libraries, s.config.ScanWorkers, batch, s.config.DataDir, s.log)
	s.scanner.SetContext(s.bgCtx)
	s.scanner.SetCAABase(s.config.CAABase)
	s.scanner.SetReplayGain(s.config.ComputeReplayGain, s.config.FFmpegPath)
	s.sonic = sonic.NewManager(s.config.DataDir, s.store, s.log.With("scope", "sonic"))
	s.sonic.SetCorpusCache(s.ensureSonicCache())
	s.scanner.OnTracksCommitted = s.transcoder.InvalidateTracks
	s.scanner.OnIngest = s.invalidateIngested
	s.webhooks = webhooks.NewDispatcher(s.store.Webhooks, webhooks.Options{
		AllowPrivate: s.config.WebhooksAllowPrivate,
		Logger:       s.log.With("scope", "webhooks"),
	})
	s.lyricsPrefetch = newLyricsPrefetchManager(s)
	s.explicitTagger = newExplicitTaggerManager(s)
	s.scanner.OnScanComplete = func() {
		s.invalidateScanCache()
		if s.sonic != nil && s.sonic.AutoAnalyzeEnabled() {
			if err := s.sonic.StartAnalysis(s.bgCtx, false); err != nil {
				s.log.Debug("post-scan sonic analysis start skipped", "err", err)
			}
		}
	}
	s.scanner.OnScanFinished = func(libraryID int64, libraryPath string, durationMs int64, hasChanges bool) {
		if s.webhooks != nil {
			s.webhooks.Emit(webhooks.EventScanCompleted, map[string]any{
				"libraryId":   libraryID,
				"libraryPath": libraryPath,
				"durationMs":  durationMs,
				"hasChanges":  hasChanges,
			})
		}
	}
	if err := os.MkdirAll(s.config.TranscodeDir, 0o755); err != nil {
		return fmt.Errorf("transcode dir: %w", err)
	}
	if n, err := s.scanner.Resume(context.Background()); err != nil {
		s.log.Warn("scanner resume", "err", err)
	} else if n > 0 {
		s.log.Info("scanner resumed in-flight scan(s)", "count", n)
	}
	latest, err := s.store.Scanner.GetLatestScan(context.Background())
	if err != nil {
		return err
	}
	if len(s.config.Libraries) > 0 && latest == nil {
		s.log.Info("no scan history; starting first full scan", "libraries", s.config.Libraries)
		if _, err := s.scanner.Start(context.Background()); err != nil {
			s.log.Error("auto scan start", "err", err)
		}
	}
	s.startScanTriggers()
	s.startIntegrations()
	if s.federatedSessions != nil {
		if err := s.federatedSessions.Init(); err != nil {
			return fmt.Errorf("federated sessions init: %w", err)
		}
	}
	s.sharedSessions.StartReaper(s.bgCtx)
	s.tagger = tagger.NewManager(s.config.DataDir, s.log.With("scope", "tagger"), func(_ context.Context, libraryID int) {
		if s.scanner == nil {
			return
		}
		if _, _, err := s.scanner.Trigger(s.bgCtx, libraryID); err != nil {
			s.log.Warn("tagger rescan trigger failed", "libraryId", libraryID, "err", err)
		}
	})
	return nil
}

func (s *Server) startIntegrations() {
	s.mb = integrations.NewMusicBrainzClient(s.config.MusicBrainzBase)
	s.mb.Limiter = integrations.NewRateLimiter(s.config.MusicBrainzRate)
	s.listenBz = integrations.NewListenBrainzClient(s.config.ListenBrainzBase)
	s.log.Info("musicbrainz + listenbrainz enabled")

	s.listenBzSync = integrations.NewListenBrainzSyncEngine(
		s.store.Integrations, s.store.Tracks, s.store.Interactions,
		s.listenBz, s.config.ListenBrainzSyncMirror, s.log.With("scope", "listenbrainz-sync"))
	s.listenBzSync.SetContext(s.bgCtx)
	if s.config.ListenBrainzSyncAfterScan {
		s.scanner.SetListenBrainzSyncHook(s.resyncListenBrainz)
	}

	s.artistInfo = integrations.NewArtistInfoEngine(
		s.store.Artists, s.store.Integrations, s.mb, s.listenBz,
		filepath.Join(s.config.DataDir, "art", "artist"),
		s.log.With("scope", "mb-artist-info"))
	s.artistInfo.SetContext(s.bgCtx)
	if s.config.MusicBrainzArtistInfoAfterScan {
		s.scanner.SetArtistInfoHook(func(ctx context.Context) {
			s.artistInfo.StartPass(ctx)
		})
	}

	s.albumInfo = integrations.NewAlbumInfoEngine(
		s.store.Albums, s.store.Integrations, s.mb,
		s.log.With("scope", "mb-album-info"))
	s.albumInfo.SetContext(s.bgCtx)
	s.albumInfo.OnAlbumEnriched = s.scanner.StartCAAFill
	if s.config.MusicBrainzAlbumInfoAfterScan {
		s.scanner.SetAlbumInfoHook(func(ctx context.Context) {
			s.albumInfo.StartPass(ctx)
		})
	}

	s.outbox = integrations.NewOutboxWorker(
		s.store.Integrations, s.listenBz, s.resolveTrackMeta, s.log.With("scope", "outbox"))
	s.outbox.SetScrobbleTargets(s.store.ScrobbleTargets)
	s.outbox.SetAllowPrivateTargets(s.config.WebhooksAllowPrivate)
	s.outboxStop = make(chan struct{})
	s.outboxWait.Add(1)
	go func() {
		defer s.outboxWait.Done()
		ctx, cancel := context.WithCancel(s.bgCtx)
		defer cancel()
		done := make(chan struct{})
		defer func() {
			cancel()
			<-done
		}()
		go func() {
			defer close(done)
			select {
			case <-s.outboxStop:
				cancel()
			case <-ctx.Done():
			}
		}()
		s.outbox.Run(ctx)
	}()

	s.podcastWorker = podcast.NewWorker(
		s.store, s.scanner, s.config.DataDir, s.config.PodcastMaxMB, s.log.With("scope", "podcast"))
	s.podcastWorker.SetRefreshInterval(s.config.PodcastRefreshInterval)
	s.podcastWorker.OnEpisodesPruned = func(ids []string) {
		s.finalizePodcastMediaCleanup(s.bgCtx, ids)
	}
	s.podcastWorker.OnEpisodeDownloaded = func(ep *db.PodcastEpisodeModel, trackID string) {
		if s.webhooks != nil && ep != nil {
			s.webhooks.Emit(webhooks.EventPodcastDownloaded, map[string]any{
				"episodeId": ep.ID,
				"channelId": ep.ChannelID,
				"title":     ep.Title,
				"trackId":   trackID,
			})
		}
	}
	s.podcastWorker.Start()

	s.discordPresence = integrations.NewDiscordPresenceManager(
		s.store.Users, s.log.With("scope", "discord-presence"))
}

func (s *Server) stopIntegrations() {
	if s.podcastWorker != nil {
		s.podcastWorker.Stop()
	}
	if s.outboxStop != nil {
		close(s.outboxStop)
		s.outboxWait.Wait()
	}
}

func (s *Server) resolveTrackMeta(ctx context.Context, userID, trackID string) (integrations.TrackMeta, bool, error) {
	t, err := s.store.Tracks.GetTrack(ctx, userID, trackID)
	if err != nil {
		return integrations.TrackMeta{}, false, err
	}
	if t == nil {
		return integrations.TrackMeta{}, false, nil
	}
	meta := integrations.TrackMeta{
		Track:         t.Title,
		Artist:        t.Artist,
		Album:         t.Album,
		Duration:      int(t.Duration),
		RecordingMBID: t.MusicBrainzRecordingID,
		ReleaseMBID:   t.MBZAlbumReleaseID,
	}
	if len(t.ISRCJSON) > 0 {
		meta.ISRC = t.ISRCJSON[0]
	}
	if t.ArtistID.Valid && t.ArtistID.String != "" {
		if a, aerr := s.store.Artists.GetArtist(ctx, userID, t.ArtistID.String); aerr == nil && a != nil && a.MusicBrainzArtistID != "" {
			meta.ArtistMBIDs = []string{a.MusicBrainzArtistID}
		}
	}
	return meta, true, nil
}

func (s *Server) startScanTriggers() {
	s.settingsMu.RLock()
	watchEnabled := s.config.Watch
	watchDebounce := s.config.WatchDebounce
	scanInterval := s.config.ScanInterval
	inotify := s.config.Inotify
	libs := append([]string(nil), s.config.Libraries...)
	s.settingsMu.RUnlock()

	if watchEnabled {
		s.reconfigureWatcher(true, watchDebounce)
	}
	if scanInterval > 0 {
		s.reconfigureScanTicker(scanInterval)
	}
	if len(libs) > 0 && inotify {
		w := scanner.NewFSWatcher(libs, s.log, func() {
			if _, err := s.scanner.Start(s.bgCtx); err != nil {
				s.log.Debug("fs-triggered rescan", "err", err)
			}
		})
		if err := w.Start(); err != nil {
			s.log.Warn("inotify watcher start", "err", err)
			return
		}
		s.scanTrigMu.Lock()
		s.fsWatcher = w
		s.scanTrigMu.Unlock()
		s.log.Info("filesystem watcher enabled", "libraries", libs)
	}
}

func (s *Server) reconfigureWatcher(enabled bool, debounce time.Duration) {
	s.scanTrigMu.Lock()
	defer s.scanTrigMu.Unlock()

	if s.watcher != nil {
		s.watcher.Stop()
		s.watcher = nil
	}
	if !enabled {
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	targets := s.collectWatchTargets()
	w := scanner.NewWatcher(targets, debounce, s.log.With("scope", "watcher"), func(libraryID int) {
		if s.scanner == nil {
			return
		}
		if _, _, err := s.scanner.Trigger(s.bgCtx, libraryID); err != nil {
			s.log.Debug("watch-triggered rescan", "libraryId", libraryID, "err", err)
		}
	})
	w.SetOnTriggerDirs(func(libraryID int, dirs []string) {
		if s.scanner == nil {
			return
		}
		if _, _, err := s.scanner.TriggerDirs(s.bgCtx, libraryID, dirs); err != nil {
			s.log.Debug("watch-triggered scoped rescan", "libraryId", libraryID, "dirs", len(dirs), "err", err)
		}
	})
	if err := w.Start(); err != nil {
		s.log.Warn("realtime watcher start", "err", err)
		return
	}
	s.watcher = w
	s.log.Info("realtime filesystem watcher enabled", "targets", len(targets), "debounce", debounce)
}

func (s *Server) reconfigureScanTicker(intervalSec int) {
	s.scanTrigMu.Lock()
	defer s.scanTrigMu.Unlock()

	if s.scanStop != nil {
		close(s.scanStop)
		s.scanStop = nil
		s.scanTickerWG.Wait()
	}
	if intervalSec <= 0 || s.scanner == nil {
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	stop := make(chan struct{})
	s.scanStop = stop
	interval := time.Duration(intervalSec) * time.Second
	s.log.Info("periodic rescan enabled", "interval", interval)
	s.scanTickerWG.Add(1)
	go func() {
		defer s.scanTickerWG.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-s.bgCtx.Done():
				return
			case <-t.C:
				if _, err := s.scanner.Start(s.bgCtx); err != nil {
					s.log.Debug("interval rescan", "err", err)
				}
			}
		}
	}()
}

func (s *Server) collectWatchTargets() []scanner.LibraryWatchTarget {
	seen := make(map[string]bool)
	var targets []scanner.LibraryWatchTarget
	if s.store != nil {
		if libs, err := s.store.Core.GetAllLibraries(context.Background()); err == nil {
			for _, l := range libs {
				if l.Path == "" {
					continue
				}
				abs, err := filepath.Abs(l.Path)
				if err != nil {
					abs = l.Path
				}
				abs = filepath.Clean(abs)
				if !seen[abs] {
					seen[abs] = true
					targets = append(targets, scanner.LibraryWatchTarget{ID: l.ID, Path: abs})
				}
			}
		}
	}
	for _, p := range s.config.Libraries {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		abs = filepath.Clean(abs)
		if !seen[abs] {
			seen[abs] = true
			targets = append(targets, scanner.LibraryWatchTarget{ID: 0, Path: abs})
		}
	}
	return targets
}

func (s *Server) stopScanTriggers() {
	s.scanTrigMu.Lock()
	defer s.scanTrigMu.Unlock()
	if s.watcher != nil {
		s.watcher.Stop()
		s.watcher = nil
	}
	if s.fsWatcher != nil {
		s.fsWatcher.Stop()
		s.fsWatcher = nil
	}
	if s.scanStop != nil {
		close(s.scanStop)
		s.scanStop = nil
		s.scanTickerWG.Wait()
	}
}

func (s *Server) listenAddr() string {
	return net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))
}

// Run starts the HTTP server and blocks until SIGINT/SIGTERM, then performs the locked graceful-shutdown sequence.
func (s *Server) Run() error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stop)

	router := s.Router()
	addr := s.listenAddr()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.Shutdown()
		return fmt.Errorf("listening on %s: %w", addr, err)
	}

	httpServer := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	httpServer.RegisterOnShutdown(func() {
		if s.sharedSessions != nil {
			s.sharedSessions.Close()
		}
	})
	s.log.Info("listening", "addr", addr)

	serveErr := make(chan error, 1)
	go func() {
		err := httpServer.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	var sig os.Signal
	select {
	case sig = <-stop:
	case err = <-serveErr:
		signal.Stop(stop)
		s.Shutdown()
		return err
	}
	signal.Stop(stop)
	s.log.Info("shutdown signal received", "signal", sig.String())

	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		s.log.Error("http shutdown", "error", err)
		_ = httpServer.Close()
	}

	s.Shutdown()
	s.log.Info("shutdown complete")
	return nil
}

// Shutdown stops background triggers, cancels background enrichers, pauses and waits
// for active scans, stops integrations, waits for background goroutines, and closes the database.
func (s *Server) Shutdown() {
	s.shutdownOnce.Do(func() {
		if s.bgCancel != nil {
			s.bgCancel()
		}
		s.log.Info("pause scan")
		s.stopScanTriggers()
		s.stopDiscordPresenceWorker()
		if s.federatedSessions != nil {
			s.federatedSessions.Shutdown()
		}
		if s.sharedSessions != nil {
			s.sharedSessions.Close()
		}
		if s.discordPresence != nil {
			s.discordPresence.Close()
		}

		if s.scanner != nil {
			if _, err := s.scanner.Pause(context.Background(), 0); err != nil {
				s.log.Error("pause scan", "error", err)
			}
			s.scanner.Wait()
		}

		s.stopIntegrations()

		if s.listenBzSync != nil {
			s.listenBzSync.Wait()
		}
		if s.artistInfo != nil {
			s.artistInfo.Wait()
		}
		if s.albumInfo != nil {
			s.albumInfo.Wait()
		}

		if s.scanner != nil {
			s.scanner.WaitBackground()
		}

		if s.tagger != nil {
			s.tagger.Close()
			s.tagger.Wait()
		}
		if s.sonic != nil {
			s.sonic.Close()
		}
		if s.lyricsPrefetch != nil {
			s.lyricsPrefetch.Stop()
		}
		if s.explicitTagger != nil {
			s.explicitTagger.Stop()
		}
		if s.webhooks != nil {
			whCtx, whCancel := context.WithTimeout(context.Background(), shutdownGrace)
			_ = s.webhooks.Shutdown(whCtx)
			whCancel()
		}
		if s.jukebox != nil {
			if err := s.jukebox.Close(); err != nil {
				s.log.Warn("closing jukebox backend", "error", err)
			}
		}

		s.bgWG.Wait()

		if s.cache != nil {
			s.cache.Close()
		}

		if s.store != nil {
			if err := s.store.Close(); err != nil {
				s.log.Error("closing database", "error", err)
			}
		}
	})
}

func generateInitialAdminPassword() (string, error) {
	var raw [18]byte // 144 bits -> 24 URL-safe base64 characters without padding
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return s.requestID(s.accessLog(s.recoverPanic(s.cors(mux))))
}
