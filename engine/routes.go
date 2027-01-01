package engine

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/webui"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	dbstore "github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/importer"
	mbz "github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

// bindRoutes composes Go documents, actions and JSON routes with their startup services.
func bindRoutes(
	r *chi.Mux,
	ready *atomic.Bool,
	db dbstore.DB,
	mbz mbz.MusicBrainzCaller,
	imageFetcher *catalog.ImageFetcher,
	playback *catalog.PlaybackResolver, // #102: publishes notices and resolves their tracks later.
	imageSources *images.Registry,
	imageCache *imagecache.Cache, // #158: the one cache that handlers and pages save to and read from.
	imports *importer.Importer, // #158: import settings for the upload page; its folder also holds the reconciliation files (#162).
	reconciliationWake chan struct{}, // #156: tells the worker that an import was confirmed.
	forcedTimezone *time.Location, // #162: replaces the time zone of every browser; nil keeps it.
	streams ...context.Context, // ISSUE-084: ends live streams on shutdown.
) {
	// Retired URLs bypass CORS preflight and the document wildcard's 405 fallback.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.Path, "/apis/web/") || retiredProfileRoute351(req.URL.Path) {
				http.NotFound(w, req)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	if !(len(cfg.AllowedOrigins()) == 0) && !(cfg.AllowedOrigins()[0] == "") {
		handler := cors.Handler(cors.Options{
			AllowedOrigins: cfg.AllowedOrigins(),
			AllowedMethods: []string{"GET", "OPTIONS", "HEAD"},
		})
		r.Use(func(next http.Handler) http.Handler {
			corsNext := handler(next)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Protocol routes own their CORS policy.
				if strings.HasPrefix(r.URL.Path, "/apis/listenbrainz/1/") || r.URL.Path == "/apis/tunetrail/v1/stats" {
					next.ServeHTTP(w, r)
					return
				}
				corsNext.ServeHTTP(w, r)
			})
		})
	}
	r.Use(chimiddleware.GetHead)

	// Both current and legacy image URLs must pass the origin visibility gate.
	image := handlers.ImageHandler(db, imageCache)
	r.With(chimiddleware.RequestSize(5<<20), handlers.ImageAccess(db)).
		Get("/image/{image_id}/{filename}", image)
	r.With(chimiddleware.RequestSize(5<<20), handlers.ImageAccess(db)).
		Get("/image/profile/{profile_id}/{image_id}/{filename}", image)

	// The administration login is limited by client and for the whole server (#115).
	loginLimit := func(h http.Handler) http.Handler { return h }
	if !cfg.RateLimitDisabled() {
		loginLimit = middleware.LoginLimit(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, `{"error":"too many requests"}`, http.StatusTooManyRequests)
		})
	}
	r.Route("/apis/tunetrail/v1", func(r chi.Router) {
		// Preserve the stable reads' default method response alongside retired mutation URLs.
		r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/apis/tunetrail/v1/stats", "/apis/tunetrail/v1/listens":
				w.Header().Add("Allow", http.MethodGet)
				if req.URL.Path == "/apis/tunetrail/v1/stats" {
					w.Header().Add("Allow", http.MethodOptions)
				}
				w.WriteHeader(http.StatusMethodNotAllowed)
			default:
				http.NotFound(w, req)
			}
		})
		// Keep the migrated routes' origin policy isolated from the stable machine reads.
		r.Group(func(r chi.Router) {
			r.Use(func(next http.Handler) http.Handler {
				protected := middleware.SameOrigin(next)
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					// Read policies remain unchanged; only surviving relay mutations need origin protection.
					if req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodOptions {
						protected.ServeHTTP(w, req)
						return
					}
					next.ServeHTTP(w, req)
				})
			})
			r.Get("/config", handlers.GetCfgHandler())

			r.Get("/profiles", handlers.ListProfilesHandler(db))
			r.Route("/profiles/{slug}", func(r chi.Router) {
				r.Use(middleware.ProfileScope(db))
				r.Get("/", handlers.GetProfileHandler())
				r.With(middleware.RequireExport(db)).Get("/export", handlers.ExportHandler(db, imageCache))
				r.With(middleware.RequireListening(db)).Get("/stats", handlers.StatsHandler(db, forcedTimezone))
				r.Group(func(r chi.Router) {
					r.Use(middleware.SameOrigin, middleware.RequireManagement(db, admin.ManageProfile))
					if management, ok := db.(handlers.RelayManagementStore); ok {
						r.With(middleware.RequireAdmin(db)).Put("/relay/permissions", handlers.RelayManagementHandler(management, "permission"))
						r.With(middleware.RequireAdmin(db)).Delete("/relay/permissions", handlers.RelayManagementHandler(management, "permission"))
						r.With(middleware.RequireAdmin(db)).Post("/relay/resume", handlers.RelayManagementHandler(management, "resume"))
					}
				})
			})

			r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
				if !ready.Load() {
					http.Error(w, "not ready", http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
			})

			// Export keeps its existing profile and session authorization.
			r.With(middleware.ProfileScope(db), middleware.RequireExport(db)).Get("/export", handlers.ExportHandler(db, imageCache))

		})

		// The stable extension keeps its unlimited legacy reads and isolated advisory budget.
		r.Group(func(r chi.Router) {
			r.Use(middleware.ListenBrainzProtocol)
			r.Use(middleware.StatsRateHeaders(30, 10*time.Second))
			r.Options("/stats", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Add("Vary", "Authorization")
				w.WriteHeader(http.StatusOK)
			})
			r.With(middleware.DashboardStatsRead(db)).Get("/stats", handlers.DashboardStatsHandler(db, forcedTimezone))
		})
		// ISSUE-389: network displays poll state and cover under their own budget, so they
		// never consume the ListenBrainz allowance shared with submissions.
		r.Group(func(r chi.Router) {
			if !cfg.RateLimitDisabled() {
				r.Use(middleware.ListenBrainzRateLimit(30, 10*time.Second))
			}
			r.Use(middleware.DisplayRead(db))
			r.Get("/display", handlers.DisplayHandler(db))
			// ISSUE-392: the same state, pushed as it changes; shutdown ends the streams.
			r.Get("/display/events", handlers.DisplayEventsHandler(db, streamsDone(streams)))
			r.Get("/display/cover", handlers.DisplayCoverHandler(db, imageCache))
		})
		// The other decision-025 read retains its legacy transport unchanged.
		r.With(middleware.PlayerHistoryRead(db)).Get("/listens", handlers.GetListensHandler(db, forcedTimezone))
	})

	r.Route("/apis/listenbrainz/1", func(r chi.Router) {
		r.Use(middleware.ListenBrainzRequests)
		r.Use(middleware.ListenBrainzProtocol)
		lbLimit := func(h http.Handler) http.Handler { return h }
		if !cfg.RateLimitDisabled() {
			lbLimit = middleware.ListenBrainzRateLimit(30, 10*time.Second)
		}
		for _, path := range []string{"/submit-listens", "/delete-listen", "/playing-now/delete", "/validate-token", "/user/{user}/listen-count", "/user/{user}/playing-now", "/user/{user}/listens", "/stats/user/{user}/artists", "/stats/user/{user}/recordings", "/stats/user/{user}/releases", "/stats/user/{user}/listening-activity", "/stats/user/{user}/artist-evolution-activity", "/stats/user/{user}/daily-activity", "/stats/user/{user}/genre-activity", "/search/users"} {
			r.Options(path, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
		}
		r.With(lbLimit, middleware.ListenBrainzIngestion(db)).
			Post("/submit-listens", handlers.LbzSubmitListenHandler(db, playback, cfg.UserAgent()))
		// Deletion uses the submission key and group budget; the profile is the key's.
		r.With(lbLimit, middleware.ListenBrainzIngestion(db)).
			Post("/delete-listen", handlers.LbzDeleteListenHandler(db))
		// ISSUE-394: players clear the key's profile playback on pause or stop.
		r.With(lbLimit, middleware.ListenBrainzIngestion(db)).
			Post("/playing-now/delete", handlers.LbzDeletePlayingNowHandler())
		r.With(lbLimit).Get("/validate-token", handlers.LbzValidateTokenHandler(db))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/user/{user}/listen-count", handlers.LbzListenCountHandler(db))
		// Playing-now and history share the existing profile privacy and transport contract.
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/user/{user}/playing-now", handlers.LbzPlayingNowHandler(db))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/user/{user}/listens", handlers.LbzListensHandler(db))
		// Feedback writes use the token profile; reads use the statistics privacy policy.
		r.With(lbLimit, middleware.ListenBrainzIngestion(db)).Post("/feedback/recording-feedback", handlers.LbzFeedbackWriteHandler(db))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/feedback/user/{user}/get-feedback", handlers.LbzFeedbackHandler(db, false))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/feedback/user/{user}/get-feedback-for-recordings", handlers.LbzFeedbackHandler(db, true))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Post("/feedback/user/{user}/get-feedback-for-recordings", handlers.LbzFeedbackHandler(db, true))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/artists", handlers.LbzStatsHandler(db, "artists"))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/recordings", handlers.LbzStatsHandler(db, "recordings"))
		// Additional statistics reuse the same profile gate and shared request budget.
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/releases", handlers.LbzStatsHandler(db, "releases"))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/listening-activity", handlers.LbzActivityHandler(db))
		// The evolution series, the activity grids and the user directory close the upstream family.
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/artist-evolution-activity", handlers.LbzArtistEvolutionHandler(db))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/daily-activity", handlers.LbzDailyActivityHandler(db))
		r.With(lbLimit, middleware.ListenBrainzStats(db)).Get("/stats/user/{user}/genre-activity", handlers.LbzGenreActivityHandler(db))
		r.With(lbLimit).Get("/search/users", handlers.LbzSearchUsersHandler(db))
		// Unsupported machine routes must never reach HTML actions or ingestion.
		r.NotFound(func(w http.ResponseWriter, r *http.Request) { listenbrainz.WriteError(w, "Not Found", 404) })
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) { listenbrainz.WriteError(w, "Method Not Allowed", 405) })
	})

	// Serve Go documents and the external asset snapshot independently of the working directory.
	var pages *webui.Pages
	var administration *adminui.Handler
	{
		var err error
		langDir, err := i18n.Directory()
		if err != nil {
			panic(fmt.Errorf("locate language catalogs: %w", err))
		}
		catalog, err := i18n.Load(langDir)
		if err != nil {
			panic(fmt.Errorf("load language catalogs: %w", err))
		}
		r.With(adminweb.SameOrigin).Post("/language", catalog.SetLanguage)
		adminStore, ok := db.(adminui.Store)
		if !ok {
			panic("Go administration requires result-aware SQLite store")
		}
		settingsStore, err := cfg.NewSettingsStore(nil)
		if err != nil {
			panic(fmt.Errorf("initialize settings: %w", err))
		}
		// Bind configuration operations and private file paths at the composition boundary.
		administration, err = adminui.New(adminStore, adminui.Options{Languages: catalog, Settings: adminSettings{settingsStore}, ImageSources: imageSources, ImageCache: imageCache, UserAgent: cfg.UserAgent(), Imports: imports, ForcedTimezone: forcedTimezone, ReconciliationRoot: imports.ConfigDir, ReconciliationWake: reconciliationWake, RequireSubmissionToken: true, MusicBrainz: mbz, RelayClient: relay.Client{UserAgent: cfg.UserAgent()}, LoginMiddleware: loginLimit, DisableRateLimit: cfg.RateLimitDisabled(), AutomaticNews: cfg.ShowNews(), DefaultTheme: cfg.DefaultTheme()})
		if err != nil {
			panic(fmt.Errorf("initialize Go administration: %w", err))
		}
		pages, err = webui.NewHandler(db, webui.Options{EnrichmentEnabled: settingsStore.ActiveEnrichmentEnabled, Languages: catalog, DefaultTheme: cfg.DefaultTheme(), ForcedTimezone: forcedTimezone, AutomaticNews: cfg.ShowNews(), Sessions: db, StreamsDone: streamsDone(streams), RequestImage: imageFetcher.Request, ImageCache: imageCache})
		if err != nil {
			panic(fmt.Errorf("initialize Go pages: %w", err))
		}
		r.Post("/{slug}/favorite/{id}", pages.FavoriteAction)
		r.Post("/admin/*", administration.ServeHTTP)
		r.Post("/{slug}/manage/{kind}/{id}/{action}", administration.ServeHTTP)
		r.Handle("/web-assets/*", http.StripPrefix("/web-assets", webui.Assets()))
		r.Handle("/favicon.svg", webui.LegacyAssets())
		// ISSUE-076: some clients request these fixed root URLs without reading the document links.
		r.Handle("/apple-touch-icon.png", webui.PublicAssets())
		r.Handle("/favicon.ico", webui.PublicAssets())
		goPageServer(r, pages, administration)
	}

	publicServer(r, "/public", webui.PublicAssets())
}

// streamsDone is nil, and so never fires, when no shutdown context was given.
func streamsDone(streams []context.Context) <-chan struct{} {
	if len(streams) == 0 {
		return nil
	}
	return streams[0].Done()
}

// goPageServer uses the shared task allowlist for GET and HEAD documents; POST contracts remain separate.
func goPageServer(r chi.Router, pages *webui.Pages, administration *adminui.Handler) {
	serve := func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			w = documentHeadWriter{w}
		}
		w.Header().Set("Cache-Control", "no-store")
		if adminui.IsPage(req.URL.Path) {
			administration.ServeHTTP(w, req)
			return
		}
		if pages.RedirectLegacy(w, req) {
			return
		}
		if webui.IsPage(req.URL.Path) {
			pages.ServeHTTP(w, req)
			return
		}
		pages.NotFound(w, req)
	}
	r.Get("/*", serve)
}

// documentHeadWriter keeps the same status and headers as GET without a document body.
type documentHeadWriter struct{ http.ResponseWriter }

func (w documentHeadWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w documentHeadWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// publicServer mounts revalidatable legacy assets without exposing the underlying filesystem.
func publicServer(r chi.Router, path string, handler http.Handler) {
	if strings.ContainsAny(path, "{}*") {
		panic("FileServer does not permit any URL parameters.")
	}
	r.Get(path+"*", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, path)
		handler.ServeHTTP(w, r)
	})
}

// retiredProfileRoute351 rejects removed adapters before profile, origin and CORS middleware.
func retiredProfileRoute351(path string) bool {
	relative, ok := strings.CutPrefix(path, "/apis/tunetrail/v1/profiles/")
	if !ok {
		return false
	}
	parts := strings.Split(strings.TrimSuffix(relative, "/"), "/")
	if len(parts) < 2 {
		return false
	}
	switch parts[1] {
	case "summary", "search", "first-activity", "relay":
		return len(parts) == 2 || (parts[1] == "relay" && len(parts) == 3 && parts[2] == "test")
	case "artist", "album", "track":
		if len(parts) == 3 {
			return true
		}
		if len(parts) == 4 {
			return parts[3] == "aliases" || parts[3] == "interest" || (parts[1] != "artist" && parts[3] == "artists")
		}
	}
	return false
}
