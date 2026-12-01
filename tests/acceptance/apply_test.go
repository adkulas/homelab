package acceptance_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestApplyStartsQBittorrentOnlyAfterHealthyGluetunWithRuntimeSecrets(t *testing.T) {
	testApplyFlow(t, false)
}

func TestApplyBootstrapsFreshProfilarr(t *testing.T) { testApplyFlow(t, false, "fresh-profilarr") }

func TestApplyReconcilesFlareSolverrLifecycle(t *testing.T) { testApplyFlow(t, false, "flaresolverr") }

func TestApplyRequiresZeroDownloadDelay(t *testing.T) { testApplyFlow(t, false, "delay-drift") }

func TestApplyRequiresOriginalMovieAudio(t *testing.T) {
	testApplyFlow(t, false, "movie-language-drift")
}

func TestApplyRequiresOptional4KMovieProfile(t *testing.T) { testApplyFlow(t, false, "missing-4k") }

func TestApplyBootstrapsCompanionsUsingChosenCredentials(t *testing.T) { testApplyFlow(t, true) }

func TestApplyCompanionBootstrapPreservesStateOnFailure(t *testing.T) {
	for _, scenario := range []string{"sops-write-failure", "interrupted-houndarr", "invalid-existing-password"} {
		t.Run(scenario, func(t *testing.T) { testApplyFlow(t, true, scenario) })
	}
}

func testApplyFlow(t *testing.T, bootstrap bool, scenarios ...string) {
	scenario := ""
	if len(scenarios) > 0 {
		scenario = scenarios[0]
	}

	liveProfilarr := strings.Contains(scenario, "-live")
	fault := strings.TrimPrefix(scenario, "fresh-profilarr-live-")
	if fault == scenario {
		fault = ""
	}
	freshProfilarr := strings.HasPrefix(scenario, "fresh-profilarr")
	profilarrURL, profilarrID, realDocker := "", "", ""
	if liveProfilarr {
		profilarrURL, profilarrID, realDocker = pinnedProfilarrFixture(t)
	}
	temporary := t.TempDir()
	configPath := filepath.Join(temporary, "media-stack.yaml")
	flare := &flareSolverrFixture{helper: filepath.Join(temporary, "flaresolverr")}
	preferences := map[string]any{}
	categories := map[string]map[string]string{}
	var rootFolders []map[string]any
	var downloadClients []map[string]any
	moviePolicyObservations := map[string]int{
		"qualityprofile":    0,
		"customformat":      0,
		"qualitydefinition": 0,
		"naming":            0,
		"mediamanagement":   0,
	}
	movieQualityProfiles := []map[string]any{
		{
			"name":              "HD Bluray + WEB",
			"language":          map[string]any{"id": -2, "name": "Original"},
			"upgradeAllowed":    true,
			"cutoff":            7,
			"minFormatScore":    0,
			"cutoffFormatScore": 10000,
			"items": []any{
				map[string]any{"quality": map[string]any{"id": 7, "name": "Bluray-1080p"}, "allowed": true},
				map[string]any{"name": "WEB 1080p", "allowed": true, "items": []any{}},
				map[string]any{"quality": map[string]any{"id": 6, "name": "Bluray-720p"}, "allowed": true},
			},
			"formatItems": []any{
				map[string]any{"format": 101, "score": 1800},
				map[string]any{"format": 102, "score": 1700},
				map[string]any{"format": 103, "score": -10000},
			},
		},
	}
	if scenario != "missing-4k" {
		movieQualityProfiles = append(movieQualityProfiles, map[string]any{
			"name": "Remux 2160p (Alternative)", "language": map[string]any{"id": -2, "name": "Original"}, "upgradeAllowed": true, "cutoff": 19, "minFormatScore": 0, "cutoffFormatScore": 10000,
			"items": []any{
				map[string]any{"quality": map[string]any{"id": 19, "name": "Remux-2160p"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 101, "name": "Bluray-2160p"}, "allowed": true},
				map[string]any{"name": "WEB 2160p", "allowed": true, "items": []any{}},
				map[string]any{"quality": map[string]any{"id": 103, "name": "Remux-1080p"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 104, "name": "Bluray-1080p"}, "allowed": true},
				map[string]any{"name": "WEB 1080p", "allowed": true, "items": []any{}},
				map[string]any{"quality": map[string]any{"id": 106, "name": "HDTV-1080p"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 107, "name": "Bluray-720p"}, "allowed": true},
				map[string]any{"name": "WEB 720p", "allowed": true, "items": []any{}},
				map[string]any{"quality": map[string]any{"id": 109, "name": "HDTV-720p"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 110, "name": "Bluray-576p"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 111, "name": "Bluray-480p"}, "allowed": true},
				map[string]any{"name": "WEB 480p", "allowed": true, "items": []any{}},
				map[string]any{"quality": map[string]any{"id": 113, "name": "DVD"}, "allowed": true},
				map[string]any{"quality": map[string]any{"id": 114, "name": "SDTV"}, "allowed": true},
			},
			"formatItems": []any{map[string]any{"format": 104, "score": 1950}, map[string]any{"format": 103, "score": -10000}},
		})
	}
	if scenario == "movie-language-drift" {
		movieQualityProfiles[0]["language"] = map[string]any{"id": 1, "name": "English"}
	}
	movieCustomFormats := []map[string]any{
		{"id": 101, "name": "HD Bluray Tier 01"},
		{"id": 102, "name": "WEB Tier 01"},
		{"id": 103, "name": "BR-DISK"},
		{"id": 104, "name": "Remux Tier 01"},
	}
	movieQualityDefinitions := []map[string]any{
		{"quality": map[string]any{"name": "Bluray-1080p"}, "minSize": 50.8, "maxSize": nil, "preferredSize": 1999},
		{"quality": map[string]any{"name": "WEBDL-1080p"}, "minSize": 12.5, "maxSize": nil, "preferredSize": 1999},
	}
	movieNaming := map[string]any{
		"renameMovies":             true,
		"standardMovieFormat":      "{Movie CleanTitle} {(Release Year)} [tmdbid-{TmdbId}] - {{Edition Tags}} {[MediaInfo 3D]}{[Custom Formats]}{[Quality Full]}{[Mediainfo AudioCodec}{ Mediainfo AudioChannels]}{[MediaInfo VideoDynamicRangeType]}{[Mediainfo VideoCodec]}{-Release Group}",
		"movieFolderFormat":        "{Movie CleanTitle} ({Release Year}) [tmdbid-{TmdbId}]",
		"replaceIllegalCharacters": false,
		"colonReplacementFormat":   "smart",
	}
	movieMediaManagement := map[string]any{
		"downloadPropersAndRepacks": "doNotPrefer",
		"enableMediaInfo":           true,
	}
	var indexers []map[string]any
	var applications []map[string]any
	profilarrInstances := []map[string]any{
		{"id": 1, "name": "Radarr", "type": "radarr", "url": "http://radarr:7878", "enabled": 1},
		{"id": 2, "name": "Sonarr", "type": "sonarr", "url": "http://sonarr:8989", "enabled": 1},
	}
	if freshProfilarr {
		profilarrInstances = []map[string]any{}
	}
	profilarrReady := filepath.Join(temporary, "profilarr-ready")
	profilarrObservations := 0
	var seriesRootFolders []map[string]any
	var seriesDownloadClients []map[string]any
	var movieRefreshConnection, seriesRefreshConnection map[string]any
	refreshConnectionWrites := 0
	refreshConnectionAPI := func(writer http.ResponseWriter, request *http.Request, connection *map[string]any) bool {
		if request.URL.Path != "/api/v3/notification" {
			return false
		}
		if request.Method == http.MethodGet {
			result := []map[string]any{}
			if *connection != nil {
				result = append(result, *connection)
			}
			_ = json.NewEncoder(writer).Encode(result)
			return true
		}
		_ = json.NewDecoder(request.Body).Decode(connection)
		(*connection)["id"] = 1
		refreshConnectionWrites++
		writer.WriteHeader(http.StatusCreated)
		return true
	}
	seriesPolicyObservations := map[string]int{
		"qualityprofile":    0,
		"customformat":      0,
		"qualitydefinition": 0,
		"naming":            0,
		"mediamanagement":   0,
	}
	seriesQualityProfiles := []map[string]any{
		{
			"name":              "WEB-1080p",
			"upgradeAllowed":    true,
			"cutoff":            1001,
			"minFormatScore":    0,
			"cutoffFormatScore": 10000,
			"items": []any{
				map[string]any{
					"id":      1001,
					"name":    "WEB 1080p",
					"allowed": true,
					"items": []any{
						map[string]any{"quality": map[string]any{"id": 3, "name": "WEBDL-1080p"}, "allowed": true},
						map[string]any{"quality": map[string]any{"id": 15, "name": "WEBRip-1080p"}, "allowed": true},
					},
				},
				map[string]any{"quality": map[string]any{"id": 7, "name": "Bluray-1080p"}, "allowed": false},
			},
			"formatItems": []any{
				map[string]any{"format": 201, "score": 1700},
				map[string]any{"format": 202, "score": -10000},
				map[string]any{"format": 203, "score": -10000},
				map[string]any{"format": 204, "score": 5},
			},
		},
	}
	seriesCustomFormats := []map[string]any{
		{"id": 201, "name": "WEB Tier 01"},
		{"id": 202, "name": "BR-DISK"},
		{"id": 203, "name": "Language: Not Original"},
		{"id": 204, "name": "Repack/Proper"},
	}
	seriesQualityDefinitions := []map[string]any{
		{"quality": map[string]any{"name": "WEBDL-1080p"}, "minSize": 15, "maxSize": nil, "preferredSize": 995},
		{"quality": map[string]any{"name": "WEBRip-1080p"}, "minSize": 15, "maxSize": nil, "preferredSize": 995},
		{"quality": map[string]any{"name": "Bluray-1080p"}, "minSize": 50.4, "maxSize": nil, "preferredSize": 995},
	}
	seriesNaming := map[string]any{
		"renameEpisodes":           true,
		"standardEpisodeFormat":    "{Series CleanTitleWithoutYear} {(Series Year)} - S{season:00}E{episode:00} - {Episode CleanTitle:90} {[Custom Formats]}{[Quality Full]}{[Mediainfo AudioCodec}{ Mediainfo AudioChannels]}{[MediaInfo VideoDynamicRangeType]}{[Mediainfo VideoCodec]}{-Release Group}",
		"dailyEpisodeFormat":       "{Series CleanTitleWithoutYear} {(Series Year)} - {Air-Date} - {Episode CleanTitle:90} {[Custom Formats]}{[Quality Full]}{[Mediainfo AudioCodec}{ Mediainfo AudioChannels]}{[MediaInfo VideoDynamicRangeType]}{[Mediainfo VideoCodec]}{-Release Group}",
		"animeEpisodeFormat":       "{Series CleanTitleWithoutYear} {(Series Year)} - S{season:00}E{episode:00} - {absolute:000} - {Episode CleanTitle:90} {[Custom Formats]}{[Quality Full]}{[Mediainfo AudioCodec}{ Mediainfo AudioChannels]}{MediaInfo AudioLanguages}{[MediaInfo VideoDynamicRangeType]}[{Mediainfo VideoCodec }{MediaInfo VideoBitDepth}bit]{-Release Group}",
		"seriesFolderFormat":       "{Series CleanTitleWithoutYear} {(Series Year)} [tvdbid-{TvdbId}]",
		"seasonFolderFormat":       "Season {season:00}",
		"replaceIllegalCharacters": false,
		"colonReplacementFormat":   4,
		"multiEpisodeStyle":        5,
	}
	seriesMediaManagement := map[string]any{
		"downloadPropersAndRepacks": "doNotPrefer",
		"enableMediaInfo":           true,
	}
	movieDelay := []map[string]any{{"id": float64(1), "torrentDelay": 600, "usenetDelay": 600}}
	seriesDelay := []map[string]any{{"id": float64(1), "torrentDelay": 600, "usenetDelay": 600}}
	if !liveProfilarr && scenario != "delay-drift" {
		movieDelay[0]["torrentDelay"] = 0
		movieDelay[0]["usenetDelay"] = 0
		seriesDelay[0]["torrentDelay"] = 0
		seriesDelay[0]["usenetDelay"] = 0
	}
	if liveProfilarr {
		movieQualityProfiles = []map[string]any{}
		seriesQualityProfiles = []map[string]any{}
		movieCustomFormats = []map[string]any{}
		seriesCustomFormats = []map[string]any{}
		movieNaming = map[string]any{"id": 1}
		seriesNaming = map[string]any{"id": 1}
		movieMediaManagement = map[string]any{"id": 1}
		seriesMediaManagement = map[string]any{"id": 1}
	}
	qbittorrentCredentialsInstalled := false
	sonarrAPI := applyArrServer(t, liveProfilarr, 8989, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("X-Api-Key") != "fixture-sonarr-api-key" {
			http.Error(writer, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if (liveProfilarr || request.URL.Path == "/api/v3/delayprofile") && acceptProfilarrMutation(writer, request, &seriesQualityProfiles, &seriesCustomFormats, &seriesQualityDefinitions, &seriesNaming, &seriesMediaManagement, &seriesDelay) {
			return
		}
		if refreshConnectionAPI(writer, request, &seriesRefreshConnection) {
			return
		}
		switch request.Method + " " + request.URL.Path {
		case "GET /api/v3/system/status":
			_ = json.NewEncoder(writer).Encode(map[string]string{"appName": "Sonarr", "version": "4.0.19.2979"})
		case "GET /api/v3/qualityprofile":
			seriesPolicyObservations["qualityprofile"]++
			_ = json.NewEncoder(writer).Encode(seriesQualityProfiles)
		case "GET /api/v3/customformat":
			seriesPolicyObservations["customformat"]++
			_ = json.NewEncoder(writer).Encode(seriesCustomFormats)
		case "GET /api/v3/qualitydefinition":
			seriesPolicyObservations["qualitydefinition"]++
			_ = json.NewEncoder(writer).Encode(seriesQualityDefinitions)
		case "GET /api/v3/config/naming":
			seriesPolicyObservations["naming"]++
			_ = json.NewEncoder(writer).Encode(seriesNaming)
		case "GET /api/v3/config/mediamanagement":
			seriesPolicyObservations["mediamanagement"]++
			_ = json.NewEncoder(writer).Encode(seriesMediaManagement)
		case "GET /api/v3/rootfolder":
			_ = json.NewEncoder(writer).Encode(seriesRootFolders)
		case "POST /api/v3/rootfolder":
			var root map[string]any
			_ = json.NewDecoder(request.Body).Decode(&root)
			seriesRootFolders = append(seriesRootFolders, root)
			writer.WriteHeader(http.StatusCreated)
		case "GET /api/v3/downloadclient":
			_ = json.NewEncoder(writer).Encode(seriesDownloadClients)
		case "POST /api/v3/downloadclient":
			var client map[string]any
			_ = json.NewDecoder(request.Body).Decode(&client)
			seriesDownloadClients = append(seriesDownloadClients, client)
			writer.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer sonarrAPI.Close()
	var interruptOnce sync.Once
	api := applyArrServer(t, liveProfilarr, 7878, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if liveProfilarr && fault == "interrupted" && request.URL.Path == "/api/v1/status" {
			interruptOnce.Do(func() {
				data, err := os.ReadFile(filepath.Join(temporary, "operation-pid"))
				if err != nil {
					t.Error(err)
					return
				}
				pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
				if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
					t.Error(err)
				}
			})
			http.Error(writer, "interrupted", http.StatusServiceUnavailable)
			return
		}
		if liveProfilarr && fault == "verification" && request.URL.Path == "/api/v1/status" {
			_ = json.NewEncoder(writer).Encode(map[string]any{"arrs": []any{map[string]any{"type": "radarr", "sync": map[string]any{"qualityProfiles": map[string]any{"status": "failed"}}}, map[string]any{"type": "sonarr"}}})
			return
		}
		if liveProfilarr && (request.URL.Path == "/api/v1/arr" || request.URL.Path == "/api/v1/status" || request.URL.Path == "/api/v1/health") {
			target, _ := url.Parse(profilarrURL)
			httputil.NewSingleHostReverseProxy(target).ServeHTTP(writer, request)
			return
		}
		if request.URL.Path == "/api/v1/health" {
			_ = json.NewEncoder(writer).Encode(map[string]string{"status": "healthy"})
			return
		}
		if request.URL.Path == "/api/v1/status" {
			_ = json.NewEncoder(writer).Encode(map[string]any{"arrs": []any{
				map[string]any{"type": "radarr", "sync": map[string]any{"qualityProfiles": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}, "delayProfiles": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}, "mediaManagement": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}}},
				map[string]any{"type": "sonarr", "sync": map[string]any{"qualityProfiles": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}, "delayProfiles": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}, "mediaManagement": map[string]any{"status": "idle", "lastSyncedAt": "2026-11-03T00:00:00Z"}}}}})
			return
		}
		if request.URL.Path == "/api/v1/arr" {
			profilarrObservations++
			if profilarrObservations == 1 {
				http.Error(writer, "starting", http.StatusServiceUnavailable)
				return
			}
			if request.Header.Get("X-Api-Key") != "fixture-profilarr-api-key-32-characters" {
				http.Error(writer, "Unauthorized", http.StatusUnauthorized)
				return
			}
			if freshProfilarr && len(profilarrInstances) == 0 {
				if _, err := os.Stat(profilarrReady); err == nil {
					profilarrInstances = []map[string]any{{"type": "radarr", "url": "http://radarr:7878", "enabled": 1}, {"type": "sonarr", "url": "http://sonarr:8989", "enabled": 1}}
				}
			}
			_ = json.NewEncoder(writer).Encode(profilarrInstances)
			return
		}
		if strings.HasPrefix(request.URL.Path, "/api/v1/") {
			if request.Header.Get("X-Api-Key") != "fixture-prowlarr-api-key" {
				http.Error(writer, "Unauthorized", http.StatusUnauthorized)
				return
			}
			if flare.serve(t, writer, request) {
				return
			}
			switch request.Method + " " + request.URL.Path {
			case "GET /api/v1/system/status":
				_ = json.NewEncoder(writer).Encode(map[string]string{"appName": "Prowlarr"})
			case "GET /api/v1/indexer":
				_ = json.NewEncoder(writer).Encode(indexers)
			case "POST /api/v1/indexer":
				var indexer map[string]any
				_ = json.NewDecoder(request.Body).Decode(&indexer)
				indexer["id"] = len(indexers) + 1
				indexers = append(indexers, indexer)
				writer.WriteHeader(http.StatusCreated)
			case "GET /api/v1/applications":
				_ = json.NewEncoder(writer).Encode(applications)
			case "POST /api/v1/applications":
				var application map[string]any
				_ = json.NewDecoder(request.Body).Decode(&application)
				applications = append(applications, application)
				writer.WriteHeader(http.StatusCreated)
			default:
				http.NotFound(writer, request)
			}
			return
		}
		if strings.HasPrefix(request.URL.Path, "/api/v3/") {
			if request.Header.Get("X-Api-Key") != "fixture-radarr-api-key" {
				http.Error(writer, "Unauthorized", http.StatusUnauthorized)
				return
			}
			if (liveProfilarr || request.URL.Path == "/api/v3/delayprofile") && acceptProfilarrMutation(writer, request, &movieQualityProfiles, &movieCustomFormats, &movieQualityDefinitions, &movieNaming, &movieMediaManagement, &movieDelay) {
				return
			}
			if refreshConnectionAPI(writer, request, &movieRefreshConnection) {
				return
			}
			switch request.Method + " " + request.URL.Path {
			case "GET /api/v3/system/status":
				_ = json.NewEncoder(writer).Encode(map[string]string{"appName": "Radarr", "version": "6.3.0.10514"})
			case "GET /api/v3/rootfolder":
				_ = json.NewEncoder(writer).Encode(rootFolders)
			case "POST /api/v3/rootfolder":
				var root map[string]any
				_ = json.NewDecoder(request.Body).Decode(&root)
				rootFolders = append(rootFolders, root)
				writer.WriteHeader(http.StatusCreated)
			case "GET /api/v3/downloadclient":
				_ = json.NewEncoder(writer).Encode(downloadClients)
			case "POST /api/v3/downloadclient":
				var client map[string]any
				_ = json.NewDecoder(request.Body).Decode(&client)
				downloadClients = append(downloadClients, client)
				writer.WriteHeader(http.StatusCreated)
			case "GET /api/v3/qualityprofile":
				moviePolicyObservations["qualityprofile"]++
				_ = json.NewEncoder(writer).Encode(movieQualityProfiles)
			case "GET /api/v3/customformat":
				moviePolicyObservations["customformat"]++
				_ = json.NewEncoder(writer).Encode(movieCustomFormats)
			case "GET /api/v3/qualitydefinition":
				moviePolicyObservations["qualitydefinition"]++
				_ = json.NewEncoder(writer).Encode(movieQualityDefinitions)
			case "GET /api/v3/config/naming":
				moviePolicyObservations["naming"]++
				_ = json.NewEncoder(writer).Encode(movieNaming)
			case "GET /api/v3/config/mediamanagement":
				moviePolicyObservations["mediamanagement"]++
				_ = json.NewEncoder(writer).Encode(movieMediaManagement)
			default:
				http.NotFound(writer, request)
			}
			return
		}
		if request.URL.Path == "/api/v2/auth/login" {
			body, _ := io.ReadAll(request.Body)
			values, _ := url.ParseQuery(string(body))
			if qbittorrentCredentialsInstalled && values.Get("username") == "household" && values.Get("password") == "fixture-qbittorrent-password" {
				writer.WriteHeader(http.StatusNoContent)
				return
			}
			if values.Get("username") != "admin" || values.Get("password") != "fixture-temporary-password" {
				http.Error(writer, "Fails.", http.StatusForbidden)
				return
			}
			http.SetCookie(writer, &http.Cookie{Name: "SID", Value: "acceptance-session", Path: "/"})
			_, _ = writer.Write([]byte("Ok."))
			return
		}
		cookie, err := request.Cookie("SID")
		if !qbittorrentCredentialsInstalled && (err != nil || cookie.Value != "acceptance-session") {
			http.Error(writer, "Forbidden", http.StatusForbidden)
			return
		}
		switch request.URL.Path {
		case "/api/v2/app/version":
			_, _ = writer.Write([]byte("v5.1.2"))
		case "/api/v2/app/preferences":
			_ = json.NewEncoder(writer).Encode(preferences)
		case "/api/v2/app/setPreferences":
			body, _ := io.ReadAll(request.Body)
			values, _ := url.ParseQuery(string(body))
			var update map[string]any
			_ = json.Unmarshal([]byte(values.Get("json")), &update)
			if update["web_ui_username"] == "household" && update["web_ui_password"] == "fixture-qbittorrent-password" {
				qbittorrentCredentialsInstalled = true
			}
			for key, value := range update {
				preferences[key] = value
			}
		case "/api/v2/torrents/categories":
			_ = json.NewEncoder(writer).Encode(categories)
		case "/api/v2/torrents/createCategory":
			body, _ := io.ReadAll(request.Body)
			values, _ := url.ParseQuery(string(body))
			name := values.Get("category")
			categories[name] = map[string]string{"name": name, "savePath": values.Get("savePath")}
		default:
			http.NotFound(writer, request)
		}
	}))
	defer api.Close()
	jellyfinLibraries := []map[string]any{}
	jellyfinPolicy := map[string]any{"IsAdministrator": true, "EnableMediaPlayback": true, "EnableContentDeletion": true, "EnableContentDeletionFromFolders": []any{"old-library"}}
	jellyfinPolicyWrites := 0
	jellyfinScanWrites := 0
	jellyfinKeyCreates := 0
	refreshKeyExists := bootstrap || scenario != ""
	jellyfinScanTriggers := json.RawMessage(`[{"Type":"IntervalTrigger","IntervalTicks":432000000000}]`)
	jellyfinAPI := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.Method + " " + request.URL.Path {
		case "GET /System/Info/Public":
			_ = json.NewEncoder(writer).Encode(map[string]any{"StartupWizardCompleted": true})
		case "POST /Users/AuthenticateByName":
			_ = json.NewEncoder(writer).Encode(map[string]any{"AccessToken": "fixture-jellyfin-token", "User": map[string]any{"Id": "jellyfin-user", "Policy": jellyfinPolicy}})
		case "GET /Users":
			_ = json.NewEncoder(writer).Encode([]any{map[string]any{"Id": "jellyfin-user", "Policy": jellyfinPolicy}})
		case "GET /Library/VirtualFolders":
			_ = json.NewEncoder(writer).Encode(jellyfinLibraries)
		case "POST /Library/VirtualFolders":
			name := request.URL.Query().Get("name")
			collectionType := request.URL.Query().Get("collectionType")
			path := request.URL.Query().Get("paths")
			var body struct{ LibraryOptions map[string]any }
			_ = json.NewDecoder(request.Body).Decode(&body)
			jellyfinLibraries = append(jellyfinLibraries, map[string]any{"Name": name, "CollectionType": collectionType, "Locations": []string{path}, "LibraryOptions": body.LibraryOptions})
			writer.WriteHeader(http.StatusNoContent)
		case "GET /ScheduledTasks":
			_ = json.NewEncoder(writer).Encode([]map[string]any{{"Key": "RefreshLibrary", "Id": "scan", "Triggers": jellyfinScanTriggers}})
		case "POST /ScheduledTasks/scan/Triggers":
			_ = json.NewDecoder(request.Body).Decode(&jellyfinScanTriggers)
			jellyfinScanWrites++
			writer.WriteHeader(http.StatusNoContent)
		case "GET /Auth/Keys":
			keys := []map[string]string{}
			if refreshKeyExists {
				keys = append(keys, map[string]string{"AppName": "Media Stack Library Refresh (media-staging)", "AccessToken": "fixture-jellyfin-refresh-key"})
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"Items": keys})
		case "POST /Auth/Keys":
			if request.URL.Query().Get("app") != "Media Stack Library Refresh (media-staging)" {
				t.Error("Jellyfin key creation did not select Staging")
			}
			jellyfinKeyCreates++
			refreshKeyExists = true
			writer.WriteHeader(http.StatusNoContent)
		case "POST /Users/jellyfin-user/Policy":
			jellyfinPolicyWrites++
			_ = json.NewDecoder(request.Body).Decode(&jellyfinPolicy)
			writer.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer jellyfinAPI.Close()
	shelfarrInitialized := false
	var shelfarrToken string
	var shelfarrAcquisitionConfigured bool
	shelfarrDownloadClients := 0
	shelfarrAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /session/new":
			if !shelfarrInitialized {
				http.Redirect(w, r, "/sign_up", http.StatusFound)
				return
			}
			fmt.Fprint(w, "<meta name=\"csrf-token\" content=\"login\">")
		case "GET /sign_up":
			fmt.Fprint(w, "<meta name=\"csrf-token\" content=\"signup\">")
		case "POST /sign_up":
			if shelfarrInitialized || r.FormValue("user[password]") != "fixture-jellyfin-password" || r.Header.Get("X-CSRF-Token") != "signup" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			shelfarrInitialized = true
			http.Redirect(w, r, "/admin/setup_wizard", http.StatusFound)
		case "POST /session":
			if !shelfarrInitialized || r.FormValue("password") != "fixture-jellyfin-password" || r.Header.Get("X-CSRF-Token") != "login" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session_id", Value: "fixture", Path: "/"})
			http.Redirect(w, r, "/", http.StatusFound)
		case "GET /admin/settings":
			if _, err := r.Cookie("session_id"); err != nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, "<meta name=\"csrf-token\" content=\"settings\">")
			fmt.Fprint(w, `<input id="settings_open_library_enabled" type="checkbox" checked>
				<input id="settings_immediate_search_enabled" type="checkbox" checked>
				<select id="settings_metadata_source"><option value="auto" selected>Auto</option></select>`)
			if shelfarrToken != "" {
				fmt.Fprint(w, `<input id="settings_hardcover_enabled" type="checkbox" checked>
					<input id="settings_hardcover_api_token" type="password" placeholder="********">`)
			}
		case "GET /admin/download_clients":
			if shelfarrDownloadClients > 0 {
				fmt.Fprint(w, `<table><tr><td>Media Stack Books</td><td><a href="/admin/download_clients/1/edit">Edit</a></td></tr></table>`)
			}
		case "GET /admin/download_clients/new", "GET /admin/download_clients/1/edit":
			fmt.Fprint(w, `<meta name="csrf-token" content="client">`)
		case "POST /admin/download_clients", "PATCH /admin/download_clients/1":
			if r.Header.Get("X-CSRF-Token") != "client" ||
				r.FormValue("download_client[client_type]") != "qbittorrent" ||
				r.FormValue("download_client[category]") != "books" ||
				r.FormValue("download_client[download_path]") != "/data/torrents/books" ||
				r.FormValue("download_client[password]") != "fixture-qbittorrent-password" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			if r.Method == http.MethodPost {
				shelfarrDownloadClients++
			}
			http.Redirect(w, r, "/admin/download_clients", http.StatusFound)
		case "PATCH /admin/settings/bulk_update":
			if _, err := r.Cookie("session_id"); err != nil || r.Header.Get("X-CSRF-Token") != "settings" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if token := r.FormValue("settings[hardcover_api_token]"); token != "" {
				shelfarrToken = token
			}
			if r.FormValue("settings[indexer_provider]") == "prowlarr" {
				shelfarrAcquisitionConfigured = r.FormValue("settings[prowlarr_url]") == "http://prowlarr:9696" &&
					r.FormValue("settings[auto_approve_requests]") == "true" &&
					r.FormValue("settings[auto_select_enabled]") == "true" &&
					r.FormValue("settings[librivox_enabled]") == "false" &&
					r.FormValue("settings[completed_download_import_mode]") == "hardlink" &&
					r.FormValue("settings[audiobook_output_path]") == "/data/books/audiobooks"
			}
			fmt.Fprint(w, "<turbo-stream>Settings updated successfully.</turbo-stream>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer shelfarrAPI.Close()
	audioInitialized := false
	audioLibrary := false
	audioWatcherDisabled := true
	audioAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /status":
			json.NewEncoder(w).Encode(map[string]any{"app": "audiobookshelf", "isInit": audioInitialized})
		case "POST /init":
			var payload struct {
				NewRoot struct{ Username, Password string }
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if audioInitialized || payload.NewRoot.Username != "household" || payload.NewRoot.Password != "fixture-jellyfin-password" {
				http.Error(w, "invalid first login", 400)
				return
			}
			audioInitialized = true
		case "POST /login":
			var payload struct{ Username, Password string }
			json.NewDecoder(r.Body).Decode(&payload)
			if !audioInitialized || payload.Username != "household" || payload.Password != "fixture-jellyfin-password" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"user":{"accessToken":"fixture-audio-token"}}`)
		case "GET /api/libraries":
			if r.Header.Get("Authorization") != "Bearer fixture-audio-token" {
				w.WriteHeader(401)
				return
			}
			if audioLibrary {
				fmt.Fprintf(w, `{"libraries":[{"id":"books","name":"Audiobooks","mediaType":"book","folders":[{"fullPath":"/audiobooks"}],"settings":{"disableWatcher":%t}}]}`, audioWatcherDisabled)
			} else {
				fmt.Fprint(w, `{"libraries":[]}`)
			}
		case "POST /api/libraries":
			var payload struct {
				Name, MediaType string
				Folders         []struct{ FullPath string }
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if audioLibrary || r.Header.Get("Authorization") != "Bearer fixture-audio-token" || payload.Name != "Audiobooks" || payload.MediaType != "book" || len(payload.Folders) != 1 || payload.Folders[0].FullPath != "/audiobooks" {
				w.WriteHeader(400)
				return
			}
			audioLibrary = true
		case "PATCH /api/libraries/books":
			var update struct{ Settings map[string]bool }
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil || r.Header.Get("Authorization") != "Bearer fixture-audio-token" {
				w.WriteHeader(400)
				return
			}
			if disabled, exists := update.Settings["disableWatcher"]; exists {
				audioWatcherDisabled = disabled
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer audioAPI.Close()
	seerrInitialized := false
	seerrLocalPassword := ""
	seerrMain := map[string]any{"localLogin": false, "mediaServerLogin": false, "newPlexLogin": false, "defaultPermissions": float64(0), "mediaServerType": float64(4)}
	var seerrRadarr []map[string]any
	var seerrSonarr []map[string]any
	seerrWrites := 0
	viewerPermissions := 32 | 128
	movieOnlyPermissions := 262144
	restrictedPermissions := 0
	seerrAPI := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.Method + " " + request.URL.Path {
		case "GET /api/v1/user":
			_ = json.NewEncoder(writer).Encode(map[string]any{"pageInfo": map[string]int{"results": 4}, "results": []any{map[string]int{"id": 1, "permissions": 2}, map[string]int{"id": 2, "permissions": viewerPermissions}, map[string]int{"id": 3, "permissions": movieOnlyPermissions}, map[string]int{"id": 4, "permissions": restrictedPermissions}}})
		case "POST /api/v1/user/3/settings/permissions":
			var body struct {
				Permissions int `json:"permissions"`
			}
			_ = json.NewDecoder(request.Body).Decode(&body)
			movieOnlyPermissions = body.Permissions
			seerrWrites++
			_ = json.NewEncoder(writer).Encode(body)
		case "POST /api/v1/user/4/settings/permissions":
			t.Error("restricted user must not gain profile-choice permissions")
			writer.WriteHeader(http.StatusForbidden)
		case "POST /api/v1/user/2/settings/permissions":
			var body struct {
				Permissions int `json:"permissions"`
			}
			_ = json.NewDecoder(request.Body).Decode(&body)
			viewerPermissions = body.Permissions
			seerrWrites++
			_ = json.NewEncoder(writer).Encode(body)
		case "GET /api/v1/settings/public":
			_ = json.NewEncoder(writer).Encode(map[string]any{"initialized": seerrInitialized, "mediaServerType": seerrMain["mediaServerType"]})
		case "POST /api/v1/auth/jellyfin":
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			if body["username"] != "household" || body["password"] != "fixture-jellyfin-password" {
				t.Errorf("Seerr Jellyfin authentication = %#v", body)
			}
			http.SetCookie(writer, &http.Cookie{Name: "connect.sid", Value: "apply-seerr-session", Path: "/"})
			seerrMain["mediaServerType"] = float64(2)
			_ = json.NewEncoder(writer).Encode(map[string]any{"id": 1, "email": "household", "permissions": 2})
		case "POST /api/v1/auth/local":
			var body map[string]string
			_ = json.NewDecoder(request.Body).Decode(&body)
			if body["email"] != "household" || body["password"] != seerrLocalPassword || seerrLocalPassword == "" {
				http.Error(writer, "Access denied", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"id": 1, "email": "household", "permissions": 2})
		case "GET /api/v1/settings/main":
			_ = json.NewEncoder(writer).Encode(seerrMain)
		case "GET /api/v1/auth/me":
			_ = json.NewEncoder(writer).Encode(map[string]any{"id": 1, "email": "household", "permissions": 2})
		case "POST /api/v1/settings/main":
			seerrWrites++
			_ = json.NewDecoder(request.Body).Decode(&seerrMain)
			_ = json.NewEncoder(writer).Encode(seerrMain)
		case "GET /api/v1/settings/radarr":
			_ = json.NewEncoder(writer).Encode(seerrRadarr)
		case "GET /api/v1/settings/sonarr":
			_ = json.NewEncoder(writer).Encode(seerrSonarr)
		case "POST /api/v1/settings/radarr/test":
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			if body["hostname"] != "radarr" || body["port"] != float64(7878) || body["apiKey"] != "fixture-radarr-api-key" || body["useSsl"] != false {
				http.Error(writer, "unexpected Radarr connection", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"profiles":    []any{map[string]any{"id": 7, "name": "HD Bluray + WEB"}},
				"rootFolders": []any{map[string]any{"id": 1, "path": "/data/media/movies"}},
				"tags":        []any{},
				"urlBase":     "",
			})
		case "POST /api/v1/settings/radarr":
			seerrWrites++
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			body["id"] = float64(0)
			seerrRadarr = append(seerrRadarr, body)
			writer.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(writer).Encode(body)
		case "POST /api/v1/settings/sonarr/test":
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			if body["hostname"] != "sonarr" || body["port"] != float64(8989) || body["apiKey"] != "fixture-sonarr-api-key" || body["useSsl"] != false {
				http.Error(writer, "unexpected Sonarr connection", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"profiles":    []any{map[string]any{"id": 11, "name": "WEB-1080p"}},
				"rootFolders": []any{map[string]any{"id": 2, "path": "/data/media/series"}},
				"tags":        []any{},
				"urlBase":     "",
			})
		case "PUT /api/v1/settings/sonarr/0":
			seerrWrites++
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			body["id"] = float64(0)
			seerrSonarr[0] = body
			_ = json.NewEncoder(writer).Encode(body)
		case "POST /api/v1/settings/sonarr":
			seerrWrites++
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			body["id"] = float64(0)
			seerrSonarr = append(seerrSonarr, body)
			writer.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(writer).Encode(body)
		case "POST /api/v1/user/1/settings/password":
			seerrWrites++
			var body map[string]string
			_ = json.NewDecoder(request.Body).Decode(&body)
			seerrLocalPassword = body["newPassword"]
			writer.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/settings/initialize":
			seerrWrites++
			seerrInitialized = true
			_ = json.NewEncoder(writer).Encode(map[string]any{"initialized": true})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer seerrAPI.Close()
	seerrURL, err := url.Parse(seerrAPI.URL)
	if err != nil {
		t.Fatal(err)
	}
	jellyfinURL, err := url.Parse(jellyfinAPI.URL)
	if err != nil {
		t.Fatal(err)
	}
	apiURL, err := url.Parse(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	declared := strings.Replace(string(readFile(t, filepath.Join(repositoryRoot(t), "tests", "fixtures", "media-stack.yaml"))), "qbittorrent: 18080", "qbittorrent: "+apiURL.Port(), 1)
	declared = strings.Replace(declared, "runtimeUID: 1000", fmt.Sprintf("runtimeUID: %d", os.Getuid()), 1)
	declared = strings.Replace(declared, "runtimeGID: 1000", fmt.Sprintf("runtimeGID: %d", os.Getgid()), 1)
	declared = strings.Replace(declared, "/srv/media/staging", filepath.Join(temporary, "staging"), 1)
	if freshProfilarr {
		declared = strings.Replace(declared, "/mnt/backups/media/staging", filepath.Join(temporary, "backups"), 1)
	}
	declared = strings.Replace(declared, "radarr: 17878", "radarr: "+apiURL.Port(), 1)
	declared = strings.Replace(declared, "prowlarr: 19696", "prowlarr: "+apiURL.Port(), 1)
	declared = strings.Replace(declared, "profilarr: 16868", "profilarr: "+apiURL.Port(), 1)
	declared = strings.Replace(declared, "jellyfin: 18096", "jellyfin: "+jellyfinURL.Port(), 1)
	declared = strings.Replace(declared, "seerr: 15055", "audiobookshelf: "+strconv.Itoa(fixturePort(t, audioAPI.URL))+"\n                shelfarr: "+strconv.Itoa(fixturePort(t, shelfarrAPI.URL))+"\n                seerr: "+seerrURL.Port(), 1)
	sonarrURL, err := url.Parse(sonarrAPI.URL)
	if err != nil {
		t.Fatal(err)
	}
	declared = strings.Replace(declared, "sonarr: 18989", "sonarr: "+sonarrURL.Port(), 1)
	companions := newCompanionAPIFixture(t, fixturePort(t, api.URL))
	if bootstrap {
		companions.bootstrap = &companionBootstrapFixture{}
	}
	declared = strings.Replace(declared, "houndarr: 18877", "houndarr: "+strconv.Itoa(fixturePort(t, companions.hound.URL)), 1)
	declared = strings.Replace(declared, "cleanuparr: 21011", "cleanuparr: "+strconv.Itoa(fixturePort(t, companions.cleanup.URL)), 1)
	writeFile(t, configPath, []byte(declared), 0o600)
	if err := os.Mkdir(filepath.Join(temporary, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(temporary, "secrets", "staging.sops.yaml"), []byte("encrypted: true\n"), 0o600)

	binDirectory := filepath.Join(temporary, "bin")
	if err := os.Mkdir(binDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(binDirectory, "sops"), []byte(`#!/bin/sh
cat <<'EOF'
nordvpn:
  openvpn:
    serviceUsername: apply-service-user
    servicePassword: apply-service-password
houndarr:
  username: companion-admin
  password: fixture-houndarr-password
cleanuparr:
  apiKey: fixture-cleanuparr-key
profilarr:
  apiKey: fixture-profilarr-api-key-32-characters
jellyfin:
  username: household
  password: fixture-jellyfin-password
jellyfinRefresh:
  apiKey: fixture-jellyfin-refresh-key
qbittorrent:
  username: household
  password: fixture-qbittorrent-password
EOF
`), 0o700)
	if bootstrap || scenario == "" {
		installApplySOPSFixture(t, binDirectory, filepath.Join(temporary, "secrets", "staging.sops.yaml"), bootstrap)
	}
	if liveProfilarr && fault != "" {
		installProfilarrFault(t, filepath.Join(binDirectory, "profilarr-fault"))
	}
	dockerLog := filepath.Join(temporary, "docker-arguments")
	composeCapture := filepath.Join(temporary, "compose.yaml")
	healthCount := filepath.Join(temporary, "health-count")
	topologyReady := filepath.Join(temporary, "topology-ready")
	libraryMarkers := filepath.Join(temporary, "jellyfin-library-markers")
	writeFile(t, filepath.Join(binDirectory, "docker"), []byte(`#!/bin/sh
  case "$*" in
    "compose -f - exec -T calibre-web /lsiopy/bin/python -c "*" observe") cat >/dev/null; echo "${CALIBRE_POLICY:-calibre-ready}"; exit 0 ;;
    "compose -f "*"/calibre-compose-"*" run --rm --no-deps -T --entrypoint "*) test "$(cat)" = fixture-jellyfin-password || exit 1; printf 'calibre-ready\n'; exit 0 ;;
  esac
  if [ -n "$APPLY_REAL_PROFILARR" ]; then
    if [ "$1" = start ] && [ "$APPLY_PROFILARR_FAULT" = restart ]; then exit 1; fi
    if [ "$1" = start ] && [ "$APPLY_PROFILARR_FAULT" = interrupted ]; then printf '%s\n' "$PPID" > "$APPLY_PROFILARR_PID"; fi
    case "$*" in
      "compose -f - ps --all -q profilarr") cat >/dev/null; printf '%s\n' "$APPLY_REAL_PROFILARR"; exit 0 ;;
      "compose -f - up -d profilarr") cat >/dev/null; "$APPLY_REAL_DOCKER" start "$APPLY_REAL_PROFILARR" >/dev/null; exit $? ;;
      "inspect $APPLY_REAL_PROFILARR"|"stop --time 30 $APPLY_REAL_PROFILARR"|"start $APPLY_REAL_PROFILARR"|"image inspect --format "*|"ps --filter volume="*|"rm -f media-stack-profilarr-bootstrap-"*) exec "$APPLY_REAL_DOCKER" "$@" ;;
    esac
    if [ "$1" = run ]; then
      printf '%s\n' 'helper invocation' >> "$APPLY_DOCKER_LOG"
      if [ -n "$APPLY_PROFILARR_FAULT" ]; then exec "$APPLY_PROFILARR_HELPER" "$@"; fi
      exec "$APPLY_REAL_DOCKER" "$@"
    fi
  fi
  if [ "$1" = run ]; then
    payload=$(cat)
    case "$payload" in *'"mode":"bootstrap"'*) touch "$APPLY_PROFILARR_READY" ;; esac
    printf '%s\n' 'helper invocation' >> "$APPLY_DOCKER_LOG"
    printf '%s\n' '{"code":"ok"}'
    exit 0
  fi
	printf '%s\n' "$*" >> "$APPLY_DOCKER_LOG"
  case "$*" in
    "inspect fixture-profilarr-id") printf '%s\n' '[{"Image":"fixture-image","Config":{"Image":"ghcr.io/dictionarry-hub/profilarr@sha256:352e42dec74ecfd68d13bb198fbc6d9346e3a8c55003026e1814e59319a2176d"},"State":{"Running":false,"Pid":0,"Status":"exited"},"Mounts":[{"Destination":"/config","Type":"volume","Name":"fixture-profilarr-config"}]}]'; exit 0 ;;
    "image inspect --format {{.Id}} "*) printf '%s\n' 'fixture-image'; exit 0 ;;
    "stop --time 30 fixture-profilarr-id"|"start fixture-profilarr-id"|"ps --filter volume=fixture-profilarr-config --format {{.ID}}") exit 0 ;;
  esac
	case "$*" in
	  "compose -f - config --hash *")
	    if grep -q '^    flaresolverr:$'; then printf '%s\n' 'flaresolverr hash-flaresolverr'; fi
	    printf '%s\n' \
	      'shelfarr hash-shelfarr' \
	      'audiobookshelf hash-audiobookshelf' \
          'houndarr hash-houndarr' \
          'cleanuparr hash-cleanuparr' \
          'gluetun hash-gluetun' \
	      'jellyfin hash-jellyfin' \
	      'profilarr hash-profilarr' \
	      'prowlarr hash-prowlarr' \
	      'qbittorrent hash-qbittorrent' \
	      'radarr hash-radarr' \
	      'calibre-web hash-calibre-web' \
	      'seerr hash-seerr' \
	      'sonarr hash-sonarr'
	    exit 0 ;;
	  "ps --all --filter label=com.docker.compose.project=media-staging --format {{json .}}")
	    if [ -f "$APPLY_FLARE_HELPER" ]; then
	      printf '%s\n' '{"ID":"fixture-flare-id","Labels":"com.docker.compose.project=media-staging,com.docker.compose.service=flaresolverr,com.docker.compose.config-hash=hash-flaresolverr,io.homelab.media-stack.flaresolverr=true","State":"running"}'
	    fi
	    if [ -f "$APPLY_FLARE_HELPER.unowned" ]; then
	      printf '%s\n' '{"Names":"operator-helper","Labels":"com.docker.compose.project=media-staging,com.docker.compose.service=flaresolverr","State":"running"}'
	    fi
	    printf '%s\n' '{"Labels":"com.docker.compose.project=media-staging,com.docker.compose.service=debug-shell","Names":"media-staging-debug-shell-1","State":"running"}'
	    [ -f "$APPLY_TOPOLOGY_READY" ] || exit 0
	    printf '%s\n' \
	      '{"Labels":"com.docker.compose.service=shelfarr,com.docker.compose.config-hash=hash-shelfarr","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=audiobookshelf,com.docker.compose.config-hash=hash-audiobookshelf","State":"running"}' \
          '{"Labels":"com.docker.compose.service=houndarr,com.docker.compose.config-hash=hash-houndarr","State":"running"}' \
          '{"Labels":"com.docker.compose.service=cleanuparr,com.docker.compose.config-hash=hash-cleanuparr","State":"running"}' \
          '{"Labels":"com.docker.compose.service=gluetun,com.docker.compose.config-hash=hash-gluetun","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=jellyfin,com.docker.compose.config-hash=hash-jellyfin","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=profilarr,com.docker.compose.config-hash=hash-profilarr","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=prowlarr,com.docker.compose.config-hash=hash-prowlarr","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=qbittorrent,com.docker.compose.config-hash=hash-qbittorrent","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=radarr,com.docker.compose.config-hash=hash-radarr","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=calibre-web,com.docker.compose.config-hash=hash-calibre-web","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=seerr,com.docker.compose.config-hash=hash-seerr","State":"running"}' \
	      '{"Labels":"com.docker.compose.service=sonarr,com.docker.compose.config-hash=hash-sonarr","State":"running"}'
	    exit 0 ;;
	  "ps --all --no-trunc --filter label=com.docker.compose.project=media-staging --filter label=com.docker.compose.service=flaresolverr --format {{json .}}")
	    printf '%s\n' '{"ID":"fixture-production-flare","Labels":"com.docker.compose.project=media-production,com.docker.compose.service=flaresolverr,io.homelab.media-stack.flaresolverr=true","State":"running"}'
	    if [ -f "$APPLY_FLARE_HELPER" ]; then
	      state=running
	      if [ -f "$APPLY_FLARE_HELPER.stopped" ]; then state=exited; fi
	      printf '%s\n' '{"ID":"fixture-flare-id","Labels":"com.docker.compose.project=media-staging,com.docker.compose.service=flaresolverr,io.homelab.media-stack.flaresolverr=true","State":"'"$state"'"}'
	    fi
	    if [ -f "$APPLY_FLARE_HELPER.unowned" ]; then
	      printf '%s\n' '{"ID":"fixture-unowned-flare","Labels":"com.docker.compose.project=media-staging,com.docker.compose.service=flaresolverr","State":"running"}'
	    fi
	    exit 0 ;;
	  "stop fixture-flare-id")
	    test ! -f "$APPLY_FLARE_HELPER.proxy" || exit 45
	    touch "$APPLY_FLARE_HELPER.stopped"; exit 0 ;;
	  "rm fixture-flare-id")
	    test -f "$APPLY_FLARE_HELPER.stopped" || exit 46
	    if [ -f "$APPLY_FLARE_HELPER.fail-remove" ]; then rm "$APPLY_FLARE_HELPER.fail-remove"; exit 47; fi
	    rm "$APPLY_FLARE_HELPER" "$APPLY_FLARE_HELPER.stopped"; exit 0 ;;
	  "network ls --filter label=com.docker.compose.project=media-staging --format {{json .}}")
	    printf '%s\n' '{"Labels":"com.docker.compose.project=media-staging,com.docker.compose.network=debug","Name":"media-staging_debug"}'
	    [ -f "$APPLY_TOPOLOGY_READY" ] && printf '%s\n' '{"Labels":"com.docker.compose.project=media-staging,com.docker.compose.network=application","Name":"media-staging_application"}'
	    exit 0 ;;
	  "volume ls --filter label=com.docker.compose.project=media-staging --format {{json .}}")
	    printf '%s\n' '{"Labels":"com.docker.compose.project=media-staging,com.docker.compose.volume=scratch","Name":"media-staging_scratch"}'
	    [ -f "$APPLY_TOPOLOGY_READY" ] && printf '%s\n' \
	      '{"Labels":"com.docker.compose.volume=shelfarr-config","Name":"media-staging_shelfarr-config"}' \
	      '{"Labels":"com.docker.compose.volume=audiobookshelf-config","Name":"media-staging_audiobookshelf-config"}' \
          '{"Labels":"com.docker.compose.volume=audiobookshelf-metadata","Name":"media-staging_audiobookshelf-metadata"}' \
          '{"Labels":"com.docker.compose.volume=houndarr-config","Name":"media-staging_houndarr-config"}' \
          '{"Labels":"com.docker.compose.volume=cleanuparr-config","Name":"media-staging_cleanuparr-config"}' \
          '{"Labels":"com.docker.compose.volume=gluetun-config","Name":"media-staging_gluetun-config"}' \
	      '{"Labels":"com.docker.compose.volume=jellyfin-config","Name":"media-staging_jellyfin-config"}' \
	      '{"Labels":"com.docker.compose.volume=profilarr-config","Name":"media-staging_profilarr-config"}' \
	      '{"Labels":"com.docker.compose.volume=prowlarr-config","Name":"media-staging_prowlarr-config"}' \
	      '{"Labels":"com.docker.compose.volume=qbittorrent-config","Name":"media-staging_qbittorrent-config"}' \
	      '{"Labels":"com.docker.compose.volume=radarr-config","Name":"media-staging_radarr-config"}' \
	      '{"Labels":"com.docker.compose.volume=calibre-web-config","Name":"media-staging_calibre-web-config"}' \
	      '{"Labels":"com.docker.compose.volume=seerr-config","Name":"media-staging_seerr-config"}' \
	      '{"Labels":"com.docker.compose.volume=sonarr-config","Name":"media-staging_sonarr-config"}'
	    exit 0 ;;
	esac
	cat > "$APPLY_COMPOSE_CAPTURE"
	case "$*" in
	  "compose -f - up -d gluetun") exit 0 ;;
	  "compose -f - up -d qbittorrent") exit 0 ;;
	  "compose -f - ps -q qbittorrent") printf 'fixture-qbittorrent-id\n'; exit 0 ;;
	  "inspect --format {{.State.StartedAt}} fixture-qbittorrent-id") printf '2026-08-28T12:34:56.123456789Z\n'; exit 0 ;;
	  "compose -f - logs --no-color --since 2026-08-28T12:34:56.123456789Z qbittorrent") printf 'A temporary password is provided for this session: fixture-temporary-password\n'; exit 0 ;;
	  "compose -f - logs --no-color qbittorrent") printf 'A temporary password is provided for this session: stale-historical-password\n'; exit 0 ;;
	  "compose -f - up -d radarr") exit 0 ;;
	  "compose -f - exec -T radarr cat /config/config.xml") printf '<Config><ApiKey>fixture-radarr-api-key</ApiKey></Config>\n'; exit 0 ;;
	  "compose -f - up -d houndarr cleanuparr") exit 0 ;;
      "compose -f - up -d sonarr") exit 0 ;;
	  "compose -f - exec -T sonarr cat /config/config.xml") printf '<Config><ApiKey>fixture-sonarr-api-key</ApiKey></Config>\n'; exit 0 ;;
	  "compose -f - up -d prowlarr") exit 0 ;;
	  "compose -f - up -d --wait --wait-timeout 120 flaresolverr") touch "$APPLY_FLARE_HELPER"; exit 0 ;;
	  "compose -f - exec -T prowlarr cat /config/config.xml") printf '<Config><ApiKey>fixture-prowlarr-api-key</ApiKey></Config>\n'; exit 0 ;;
	  "compose -f - exec -T prowlarr sh -c "*" read-flaresolverr-ownership /config/.media-stack-flaresolverr.json")
	    if [ -f "$APPLY_FLARE_HELPER.ownership" ]; then cat "$APPLY_FLARE_HELPER.ownership"; else printf 'null\n'; fi; exit 0 ;;
	  "compose -f - exec -T prowlarr sh -c "*" write-flaresolverr-ownership /config/.media-stack-flaresolverr.json "*)
	    printf '%s\n' "${12}" > "$APPLY_FLARE_HELPER.ownership"; exit 0 ;;
	  "compose -f - exec -T prowlarr rm -f /config/.media-stack-flaresolverr.json") rm -f "$APPLY_FLARE_HELPER.ownership"; exit 0 ;;
	  "compose -f - ps --all -q profilarr") printf 'fixture-profilarr-id\n'; exit 0 ;;
	  "compose -f - up -d profilarr") exit 0 ;;
	  "compose -f - up -d jellyfin"|"compose -f - restart jellyfin") exit 0 ;;
	  "compose -f - exec -T --user "*" media-stack-library-markers check")
	    [ -f "$APPLY_LIBRARY_MARKERS" ] || printf '%s\n' 'missing-marker'
	    exit 0 ;;
	  "compose -f - exec -T --user "*" media-stack-library-markers create")
	    touch "$APPLY_LIBRARY_MARKERS"
	    exit $? ;;
	  "compose -f - up -d --wait calibre-web") exit 0 ;;
	  "network ls -q --filter label=com.docker.compose.project=media-staging --filter label=com.docker.compose.network=audiobookshelf-setup") exit 0 ;;
   "network ls -q --filter label=com.docker.compose.project=media-staging --filter label=com.docker.compose.network=shelfarr-setup") exit 0 ;;
   "compose -f - ps -q shelfarr") [ ! -f "$APPLY_TOPOLOGY_READY.shelfarr" ] || echo fixture-shelfarr; exit 0 ;;
   "compose -f - up -d shelfarr") touch "$APPLY_TOPOLOGY_READY.shelfarr"; exit 0 ;;
   "compose -f - port shelfarr 80") echo "$SHELFARR_LISTENER"; exit 0 ;;
   "compose -f - ps -q audiobookshelf") [ ! -f "$APPLY_TOPOLOGY_READY.audio" ] || echo fixture-abs; exit 0 ;;
   "compose -f - up -d audiobookshelf") touch "$APPLY_TOPOLOGY_READY.audio"; exit 0 ;;
   "compose -f - port audiobookshelf 80") echo "$AUDIO_LISTENER"; exit 0 ;;
   "compose -f - up -d seerr") touch "$APPLY_TOPOLOGY_READY"; exit 0 ;;
	  "compose -f - ps --format json gluetun")
	    count=0
	    [ -f "$APPLY_HEALTH_COUNT" ] && count=$(cat "$APPLY_HEALTH_COUNT")
	    count=$((count + 1))
	    printf '%s' "$count" > "$APPLY_HEALTH_COUNT"
	    [ "$count" -eq 1 ] && printf '{"Health":"unhealthy","State":"running"}\n' || printf '{"Health":"healthy","State":"running"}\n'
	    exit 0 ;;
	  *) exit 99 ;;
	esac
`), 0o700)

	command := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	command.Dir = repositoryRoot(t)
	command.Env = append(os.Environ(),
		"PATH="+binDirectory+string(os.PathListSeparator)+os.Getenv("PATH"),
		"XDG_RUNTIME_DIR="+filepath.Join(temporary, "runtime"),
		"APPLY_DOCKER_LOG="+dockerLog,
		"APPLY_COMPOSE_CAPTURE="+composeCapture,
		"APPLY_HEALTH_COUNT="+healthCount,
		"APPLY_TOPOLOGY_READY="+topologyReady,
		"APPLY_FLARE_HELPER="+flare.helper,
		"SHELFARR_LISTENER="+strings.TrimPrefix(shelfarrAPI.URL, "http://"),
		"AUDIO_LISTENER="+strings.TrimPrefix(audioAPI.URL, "http://"),
		"APPLY_LIBRARY_MARKERS="+libraryMarkers,
		"APPLY_PROFILARR_READY="+profilarrReady,
		"APPLY_REAL_PROFILARR="+profilarrID,
		"APPLY_REAL_DOCKER="+realDocker,
		"APPLY_PROFILARR_FAULT="+fault,
		"APPLY_PROFILARR_HELPER="+filepath.Join(binDirectory, "profilarr-fault"),
		"APPLY_PROFILARR_ATOMIC="+filepath.Join(temporary, "atomic"),
		"APPLY_PROFILARR_PID="+filepath.Join(temporary, "operation-pid"),
	)
	initialPlan := exec.Command("go", "run", "./cmd/media-stack", "plan", "--environment", "staging", "--config", configPath)
	initialPlan.Dir = command.Dir
	initialPlan.Env = command.Env
	initialPlanOutput, err := initialPlan.CombinedOutput()
	if err != nil {
		t.Fatalf("initial media-stack plan failed: %v\n%s", err, initialPlanOutput)
	}
	for _, want := range []string{
		"# create gluetun: declared service is absent",
		"# unknown service/debug-shell: project resource is outside the Service Configuration Contract; retained",
		"# unknown network/debug: project resource is outside the Service Configuration Contract; retained",
		"# unknown volume/scratch: project resource is outside the Service Configuration Contract; retained",
	} {
		if !strings.Contains(string(initialPlanOutput), want) {
			t.Errorf("initial plan output does not contain %q:\n%s", want, initialPlanOutput)
		}
	}
	if bootstrap && companions.bootstrap.accounts != 0 {
		t.Fatal("plan created companion accounts")
	}
	writeFile(t, dockerLog, nil, 0o600)

	if scenario == "sops-write-failure" {
		sopsPath := filepath.Join(binDirectory, "sops")
		if err := os.Rename(sopsPath, sopsPath+"-working"); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, sopsPath, "#!/bin/sh\nif [ \"$1\" = set ]; then exit 1; fi\nexec \"$0-working\" \"$@\"\n")
	}
	if scenario == "interrupted-houndarr" {
		companions.bootstrap.failOnce = "/settings/instances/1"
	}
	if scenario == "invalid-existing-password" {
		companions.bootstrap.cleanupUser = "chosen-clean-admin"
		companions.bootstrap.cleanupPassword = "existing-password-preserved"
		companions.bootstrap.cleanupComplete = true
	}
	secretsBeforeFailure := readFile(t, filepath.Join(temporary, "secrets/staging.sops.yaml"))
	output, err := command.CombinedOutput()
	if liveProfilarr && fault != "" {
		verifyProfilarrFault(t, fault, profilarrID, realDocker, temporary, filepath.Join(temporary, "backups", "profilarr-bootstrap", "media-staging"), output, err, seerrInitialized)
		return
	}
	if scenario == "delay-drift" {
		if err == nil || !strings.Contains(string(output), "zero-delay") {
			t.Fatalf("delay drift must block apply: %v\n%s", err, output)
		}
		if seerrInitialized {
			t.Fatal("delay drift continued downstream")
		}
		return
	}
	if scenario == "movie-language-drift" {
		if err == nil || !strings.Contains(string(output), "original language") {
			t.Fatalf("original-audio drift must block apply: %v\n%s", err, output)
		}
		if seerrInitialized {
			t.Fatal("language drift continued downstream")
		}
		return
	}
	if scenario == "missing-4k" {
		if err == nil || !strings.Contains(string(output), "Remux 2160p (Alternative)") {
			t.Fatalf("missing optional movie profile must block downstream apply: %v\n%s", err, output)
		}
		if seerrInitialized {
			t.Fatal("policy failure continued to downstream setup")
		}
		return
	}
	if bootstrap && scenario != "" {
		if err == nil {
			t.Fatal("bootstrap unexpectedly succeeded")
		}
		for _, secret := range []string{"chosen-hound-password", "chosen-clean-password", "fixture-cleanuparr-key"} {
			if strings.Contains(string(output), secret) {
				t.Fatal("bootstrap failure exposed a credential")
			}
		}
		if companions.documents["queue_cleaner"]["enabled"] == true || companions.bootstrap.houndEnabled {
			t.Fatal("failed bootstrap enabled automation")
		}
		switch scenario {
		case "sops-write-failure":
			if companions.bootstrap.accounts != 1 || companions.bootstrap.houndUser != "" {
				t.Fatal("automation continued after encrypted persistence failed")
			}
			if string(secretsBeforeFailure) != string(readFile(t, filepath.Join(temporary, "secrets/staging.sops.yaml"))) {
				t.Fatal("failed persistence changed the original document")
			}
			sopsPath := filepath.Join(binDirectory, "sops")
			if err := os.Rename(sopsPath+"-working", sopsPath); err != nil {
				t.Fatal(err)
			}
		case "interrupted-houndarr":
			if companions.bootstrap.accounts != 2 || !companions.bootstrap.houndInstance {
				t.Fatal("fixture did not interrupt a partial first run")
			}
		case "invalid-existing-password":
			if companions.bootstrap.accounts != 0 || companions.bootstrap.cleanupPassword != "existing-password-preserved" || companions.bootstrap.houndUser != "" {
				t.Fatal("authentication failure altered an existing account")
			}
			return
		}
		retry := exec.Command(command.Path, command.Args[1:]...)
		retry.Dir = command.Dir
		retry.Env = command.Env
		retried, err := retry.CombinedOutput()
		if err != nil {
			t.Fatalf("resume bootstrap: %v\n%s", err, retried)
		}
		if companions.bootstrap.accounts != 2 || !companions.bootstrap.houndEnabled || companions.documents["queue_cleaner"]["enabled"] != true {
			t.Fatal("retry failed to resume without duplicate accounts")
		}
		return
	}
	if err != nil {
		t.Fatalf("media-stack apply failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "Applied the pinned Movie Library policy through Profilarr in the staging Environment.") {
		t.Errorf("apply output = %q, want completed Movie Library policy", output)
	}
	if !strings.Contains(string(output), "Applied the pinned Series Library policy through Profilarr in the staging Environment.") {
		t.Errorf("apply output = %q, want completed Series Library policy", output)
	}

	dockerLines := strings.Split(strings.TrimSpace(string(readFile(t, dockerLog))), "\n")
	wantDocker := "compose -f - up -d gluetun\ncompose -f - ps --format json gluetun\ncompose -f - ps --format json gluetun\ncompose -f - up -d qbittorrent\ncompose -f - ps -q qbittorrent\ninspect --format {{.State.StartedAt}} fixture-qbittorrent-id\ncompose -f - logs --no-color --since 2026-08-28T12:34:56.123456789Z qbittorrent\ncompose -f - up -d radarr\ncompose -f - exec -T radarr cat /config/config.xml\ncompose -f - up -d sonarr\ncompose -f - exec -T sonarr cat /config/config.xml\ncompose -f - up -d prowlarr\ncompose -f - exec -T prowlarr cat /config/config.xml\ncompose -f - up -d profilarr\ncompose -f - up -d jellyfin\ncompose -f - restart jellyfin\ncompose -f - up -d seerr"
	wantDocker += "\ncompose -f - ps -q shelfarr\ncompose -f - up -d shelfarr\ncompose -f - port shelfarr 80\ncompose -f - up -d shelfarr\ncompose -f - port shelfarr 80\nnetwork ls -q --filter label=com.docker.compose.project=media-staging --filter label=com.docker.compose.network=shelfarr-setup"
	wantDocker += "\ncompose -f - ps -q audiobookshelf\ncompose -f - up -d audiobookshelf\ncompose -f - port audiobookshelf 80\ncompose -f - up -d audiobookshelf\ncompose -f - port audiobookshelf 80\nnetwork ls -q --filter label=com.docker.compose.project=media-staging --filter label=com.docker.compose.network=audiobookshelf-setup\ncompose -f - up -d houndarr cleanuparr"
	wantDocker += "\ncompose -f - up -d --wait calibre-web"
	if !slices.ContainsFunc(dockerLines, func(line string) bool {
		return strings.Contains(line, "exec -T --user ") && strings.Contains(line, "media-stack-library.keep")
	}) {
		t.Error("apply did not prepare empty Movie and Series Library roots under the runtime identity")
	}
	dockerLines = slices.DeleteFunc(dockerLines, func(line string) bool { return strings.Contains(line, "media-stack-library.keep") })
	dockerLines = slices.DeleteFunc(dockerLines, func(line string) bool {
		return strings.HasPrefix(line, "ps --all --no-trunc ") && strings.Contains(line, "com.docker.compose.service=flaresolverr")
	})
	dockerLines = slices.DeleteFunc(dockerLines, func(line string) bool {
		return strings.HasPrefix(line, "compose -f - exec -T prowlarr sh -c ") && strings.Contains(line, " read-flaresolverr-ownership ")
	})
	if got := strings.Join(dockerLines, "\n"); !freshProfilarr && got != wantDocker {
		t.Errorf("Docker invocation = %q", got)
	}
	rendered := string(readFile(t, composeCapture))
	for _, secret := range []string{"apply-service-user", "apply-service-password", "fixture-profilarr-api-key-32-characters", "fixture-jellyfin-password", "fixture-qbittorrent-password", "fixture-radarr-api-key", "fixture-sonarr-api-key", "chosen-hound-password", "chosen-clean-password", "fixture-cleanuparr-key", "fixture-jellyfin-refresh-key"} {
		if strings.Contains(rendered, secret) || strings.Contains(string(output), secret) {
			t.Errorf("apply exposed secret %q\noutput: %s\nCompose: %s", secret, output, rendered)
		}
	}
	if strings.Contains(string(output), "fixture-temporary-password") {
		t.Errorf("apply exposed qBittorrent temporary password: %s", output)
	}

	runtimeDirectory := filepath.Join(temporary, "runtime", "media-stack", "media-staging")
	if info, statErr := os.Stat(runtimeDirectory); statErr != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("runtime secret directory mode = %v, %v; want 0700", info, statErr)
	}
	for name, want := range map[string]string{
		"openvpn_user":     "apply-service-user",
		"openvpn_password": "apply-service-password",
		"profilarr.env":    "PROFILARR_API_KEY=fixture-profilarr-api-key-32-characters",
	} {
		path := filepath.Join(runtimeDirectory, name)
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("runtime secret %s mode = %v, %v; want 0600", name, info, statErr)
		}
		if got := strings.TrimSpace(string(readFile(t, path))); got != want {
			t.Errorf("runtime secret %s = %q, want selected credential", name, got)
		}
	}
	if audioWatcherDisabled {
		t.Error("apply did not enable the Audiobookshelf library watcher")
	}

	if !shelfarrAcquisitionConfigured || shelfarrDownloadClients != 1 {
		t.Error("apply did not configure Shelfarr for automatic Prowlarr torrent acquisition and audiobook import")
	}

	if preferences["save_path"] != "/data/torrents" || categories["movies"]["savePath"] != "movies" || categories["series"]["savePath"] != "series" || categories["books"]["savePath"] != "books" {
		t.Errorf("apply did not reconcile qBittorrent acquisition policy: preferences=%v categories=%v", preferences, categories)
	}
	if len(rootFolders) != 1 || rootFolders[0]["path"] != "/data/media/movies" {
		t.Errorf("apply did not reconcile the Movie Library root folder: %v", rootFolders)
	}
	if len(downloadClients) != 1 {
		t.Fatalf("apply did not reconcile Radarr's qBittorrent client: %v", downloadClients)
	}
	fields := map[string]any{}
	for _, item := range downloadClients[0]["fields"].([]any) {
		field := item.(map[string]any)
		fields[field["name"].(string)] = field["value"]
	}
	qbittorrentPort, _ := strconv.Atoi(apiURL.Port())
	if fields["host"] != "qbittorrent" || fields["port"] != float64(qbittorrentPort) || fields["username"] != "household" || fields["password"] != "fixture-qbittorrent-password" || fields["movieCategory"] != "movies" {
		t.Errorf("Radarr qBittorrent contract = %v", fields)
	}
	if len(seriesRootFolders) != 1 || seriesRootFolders[0]["path"] != "/data/media/series" {
		t.Errorf("apply did not reconcile the Series Library root folder: %v", seriesRootFolders)
	}
	if len(seriesDownloadClients) != 1 {
		t.Fatalf("apply did not reconcile Sonarr's qBittorrent client: %v", seriesDownloadClients)
	}
	seriesFields := map[string]any{}
	for _, item := range seriesDownloadClients[0]["fields"].([]any) {
		field := item.(map[string]any)
		seriesFields[field["name"].(string)] = field["value"]
	}
	if seriesFields["host"] != "qbittorrent" || seriesFields["port"] != float64(qbittorrentPort) || seriesFields["username"] != "household" || seriesFields["password"] != "fixture-qbittorrent-password" || seriesFields["tvCategory"] != "series" {
		t.Errorf("Sonarr qBittorrent contract = %v", seriesFields)
	}
	if len(indexers) != 1 || indexers[0]["definitionName"] != "internetarchive" {
		t.Fatalf("apply did not reconcile the approved Public Torrent Source: %v", indexers)
	}
	if len(applications) != 2 {
		t.Fatalf("apply did not reconcile Prowlarr application links: %v", applications)
	}
	applicationsByName := map[string]map[string]any{}
	for _, application := range applications {
		applicationFields := map[string]any{}
		for _, item := range application["fields"].([]any) {
			field := item.(map[string]any)
			applicationFields[field["name"].(string)] = field["value"]
		}
		applicationsByName[application["name"].(string)] = applicationFields
	}
	if fields := applicationsByName["Radarr"]; fields["baseUrl"] != "http://radarr:7878" || fields["prowlarrUrl"] != "http://prowlarr:9696" || fields["apiKey"] != "fixture-radarr-api-key" {
		t.Errorf("Prowlarr Radarr application contract = %v", fields)
	}
	if fields := applicationsByName["Sonarr"]; fields["baseUrl"] != "http://sonarr:8989" || fields["prowlarrUrl"] != "http://prowlarr:9696" || fields["apiKey"] != "fixture-sonarr-api-key" {
		t.Errorf("Prowlarr Sonarr application contract = %v", fields)
	}
	if len(jellyfinLibraries) != 2 || jellyfinLibraries[0]["Name"] != "Movie Library" || jellyfinLibraries[0]["CollectionType"] != "movies" ||
		jellyfinLibraries[1]["Name"] != "Series Library" || jellyfinLibraries[1]["CollectionType"] != "tvshows" || jellyfinLibraries[1]["Locations"].([]string)[0] != "/data/media/series" {
		t.Errorf("apply did not reconcile Jellyfin Movie and Series Libraries: %v", jellyfinLibraries)
	}
	if string(jellyfinScanTriggers) != `[{"Type":"DailyTrigger","TimeOfDayTicks":144000000000}]` || jellyfinScanWrites != 1 {
		t.Errorf("Staging recovery triggers = %s, writes = %d", jellyfinScanTriggers, jellyfinScanWrites)
	}
	if movieRefreshConnection["onMovieDelete"] != true || seriesRefreshConnection["onSeriesDelete"] != true {
		t.Error("apply did not configure native Jellyfin updates in both Arr services")
	}
	if jellyfinPolicy["EnableContentDeletion"] != false || jellyfinPolicyWrites != 1 {
		t.Errorf("apply did not disable destructive Jellyfin deletion: policy=%v writes=%d", jellyfinPolicy, jellyfinPolicyWrites)
	}
	if !audioInitialized || !audioLibrary {
		t.Error("apply did not initialize the Audiobookshelf household account and library")
	}
	if scenario == "flaresolverr" {
		flare.exercise(t, command, configPath, dockerLog, &indexers, &applications)
		return
	}
	if !shelfarrInitialized || shelfarrToken != "" {
		t.Error("apply did not initialize Shelfarr without a Hardcover token")
	}
	if !seerrInitialized || seerrMain["localLogin"] != true || seerrMain["mediaServerLogin"] != true || seerrMain["newPlexLogin"] != true || seerrMain["defaultPermissions"] != float64(8224) {
		t.Errorf("apply did not reconcile Seerr authentication: initialized=%t main=%v", seerrInitialized, seerrMain)
	}
	if movieOnlyPermissions != 270336 || restrictedPermissions != 0 {
		t.Error("profile choices must preserve movie-only and restricted request access")
	}
	if viewerPermissions != 8352 {
		t.Errorf("household profile choice must preserve other permissions: %d", viewerPermissions)
	}
	if seerrLocalPassword != "fixture-jellyfin-password" {
		t.Error("apply did not preserve an emergency local Seerr administrator")
	}
	if len(seerrRadarr) != 1 {
		t.Fatalf("apply did not reconcile one Seerr Radarr destination: %v", seerrRadarr)
	}
	if destination := seerrRadarr[0]; destination["hostname"] != "radarr" || destination["port"] != float64(7878) || destination["activeProfileId"] != float64(7) ||
		destination["activeProfileName"] != "HD Bluray + WEB" || destination["activeDirectory"] != "/data/media/movies" || destination["isDefault"] != true ||
		destination["is4k"] != false || destination["preventSearch"] != false {
		t.Errorf("Seerr Radarr destination = %v", destination)
	}
	if len(seerrSonarr) != 1 {
		t.Fatalf("apply did not reconcile one Seerr Sonarr destination: %v", seerrSonarr)
	}
	if destination := seerrSonarr[0]; destination["hostname"] != "sonarr" || destination["port"] != float64(8989) || destination["activeProfileId"] != float64(11) ||
		destination["activeProfileName"] != "WEB-1080p" || destination["activeDirectory"] != "/data/media/series" || destination["seriesType"] != "standard" ||
		destination["isDefault"] != true || destination["is4k"] != false || destination["enableSeasonFolders"] != true || destination["preventSearch"] != true {
		t.Errorf("Seerr Sonarr destination = %v", destination)
	}
	if !freshProfilarr && profilarrObservations != 2 {
		t.Errorf("apply observed Profilarr connections %d times, want startup retry plus successful verification", profilarrObservations)
	}
	for observation, count := range moviePolicyObservations {
		if !freshProfilarr && count != 1 {
			t.Errorf("apply observed Radarr %s %d times, want once", observation, count)
		}
	}
	for observation, count := range seriesPolicyObservations {
		if !freshProfilarr && count != 1 {
			t.Errorf("apply observed Sonarr %s %d times, want once", observation, count)
		}
	}
	if companions.documents["seeker"]["proactiveSearchEnabled"] != false || companions.documents["queue_cleaner"]["enabled"] != true {
		t.Fatal("companion ownership and recovery policy not reconciled")
	}
	if bootstrap {
		if companions.bootstrap.accounts != 2 || companions.bootstrap.houndUser != "chosen-hound-admin" || companions.bootstrap.cleanupUser != "chosen-clean-admin" {
			t.Fatal("apply did not create exactly the chosen companion accounts")
		}
		if companions.bootstrap.houndFields.Get("batch_size") != "12" || companions.bootstrap.houndFields.Get("sonarr_search_mode") != "episode" || !companions.bootstrap.houndEnabled {
			t.Fatal("apply did not automatically configure Houndarr")
		}
		if companions.bootstrap.houndPassword != "chosen-hound-password" || companions.bootstrap.cleanupPassword != "chosen-clean-password" {
			t.Fatal("apply changed the chosen passwords")
		}
	}
	companionWrites := companions.writes
	seerrWritesAfterFirstRun := seerrWrites
	preferences["save_path"] = "/data/torrents/drifted"
	driftPlan := exec.Command("go", "run", "./cmd/media-stack", "plan", "--environment", "staging", "--config", configPath)
	driftPlan.Dir = command.Dir
	driftPlan.Env = append(slices.Clone(command.Env), "CALIBRE_POLICY=drift")
	driftPlanOutput, err := driftPlan.CombinedOutput()
	if err != nil {
		t.Fatalf("media-stack drift plan failed: %v\n%s", err, driftPlanOutput)
	}
	if !strings.Contains(string(driftPlanOutput), "# update qbittorrent: application settings differ from Declared Configuration") {
		t.Errorf("plan did not report qBittorrent application drift:\n%s", driftPlanOutput)
	}
	if !strings.Contains(string(driftPlanOutput), "# update calibre-web: application settings differ") {
		t.Error("plan missed Calibre conversion settings drift")
	}
	if preferences["save_path"] != "/data/torrents/drifted" {
		t.Errorf("plan mutated qBittorrent preferences: %v", preferences)
	}

	secondCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	const hardcoverToken = "fixture-staging-hardcover-token"
	if !bootstrap && scenario == "" {
		if err := os.Remove(libraryMarkers); err != nil {
			t.Fatal(err)
		}
		secretPath := filepath.Join(temporary, "secrets/staging.sops.yaml")
		var document map[string]json.RawMessage
		if err := json.Unmarshal(readFile(t, secretPath), &document); err != nil {
			t.Fatal(err)
		}
		document["hardcover"] = json.RawMessage(`{"apiToken":"` + hardcoverToken + `"}`)
		updated, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, secretPath, updated, 0o600)
	}
	secondCommand.Dir = command.Dir
	secondCommand.Env = command.Env
	secondOutput, err := secondCommand.CombinedOutput()
	if err != nil {
		t.Fatalf("repeated media-stack apply failed: %v\n%s", err, secondOutput)
	}
	if !bootstrap && scenario == "" && (shelfarrToken != hardcoverToken || strings.Contains(string(secondOutput), hardcoverToken)) {
		t.Error("apply did not configure the selected Environment's Hardcover token privately")
	}
	if len(rootFolders) != 1 || len(downloadClients) != 1 || len(seriesRootFolders) != 1 || len(seriesDownloadClients) != 1 || len(indexers) != 1 || len(applications) != 2 || len(jellyfinLibraries) != 2 || jellyfinPolicyWrites != 1 {
		t.Errorf("repeated apply did not converge: movieRoots=%v movieDownloadClients=%v seriesRoots=%v seriesDownloadClients=%v indexers=%v applications=%v", rootFolders, downloadClients, seriesRootFolders, seriesDownloadClients, indexers, applications)
	}
	if bootstrap && companions.bootstrap.accounts != 2 {
		t.Fatal("repeated apply recreated a companion account")
	}
	if refreshConnectionWrites != 2 || jellyfinScanWrites != 1 {
		t.Errorf("repeated apply rewrote refresh settings: connector writes = %d, scan writes = %d", refreshConnectionWrites, jellyfinScanWrites)
	}
	if !bootstrap && scenario == "" {
		if got := strings.Count(string(readFile(t, dockerLog)), "compose -f - restart jellyfin\n"); got != 2 {
			t.Errorf("apply restarted Jellyfin %d times, want one for first setup and one after repairing a missing root marker", got)
		}
		var document struct{ JellyfinRefresh struct{ APIKey string } }
		if err := json.Unmarshal(readFile(t, filepath.Join(temporary, "secrets/staging.sops.yaml")), &document); err != nil || document.JellyfinRefresh.APIKey != "fixture-jellyfin-refresh-key" || jellyfinKeyCreates != 1 {
			t.Fatalf("Apply did not persist the new Staging connector credential through SOPS exactly once: %v", err)
		}
	}
	if companions.writes != companionWrites {
		t.Errorf("repeated apply mutated companion policy %d times", companions.writes-companionWrites)
	}
	if seerrWrites != seerrWritesAfterFirstRun {
		t.Errorf("repeated apply made %d Seerr policy writes, want none", seerrWrites-seerrWritesAfterFirstRun)
	}

	convergedPlan := exec.Command("go", "run", "./cmd/media-stack", "plan", "--environment", "staging", "--config", configPath)
	convergedPlan.Dir = command.Dir
	convergedPlan.Env = command.Env
	planOutput, err := convergedPlan.CombinedOutput()
	if err != nil {
		t.Fatalf("media-stack plan after apply failed: %v\n%s", err, planOutput)
	}
	if strings.Contains(string(planOutput), hardcoverToken) {
		t.Error("plan exposed the Hardcover token")
	}
	wantPlan := "# plan: no changes"
	if !bootstrap && scenario == "" {
		wantPlan = "# deferred shelfarr: Shelfarr masks the Hardcover token."
	}
	if !strings.Contains(string(planOutput), wantPlan) {
		t.Errorf("plan after apply is not empty:\n%s", planOutput)
	}
	for _, unexpected := range []string{"# create ", "# update ", "# restart "} {
		if strings.Contains(string(planOutput), unexpected) {
			t.Errorf("plan after apply contains %q:\n%s", unexpected, planOutput)
		}
	}

	// Ownership drift must converge symmetrically across both scheduling controls
	// and Seerr, while Houndarr's unsupported settings writes remain guided.
	if liveProfilarr {
		if strings.Count(string(readFile(t, dockerLog)), "helper invocation") != 3 {
			t.Fatal("repeated apply performed private database operations")
		}
		if movieDelay[0]["torrentDelay"] != float64(0) || seriesDelay[0]["torrentDelay"] != float64(0) {
			t.Fatal("Profilarr did not synchronize zero-delay policy")
		}
		return
	}
	companions.documents["seeker"]["proactiveSearchEnabled"] = true
	companions.documents["seeker"]["instances"].([]any)[0].(map[string]any)["enabled"] = true
	seerrSonarr[0]["preventSearch"] = false
	ownershipCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	ownershipCommand.Dir = command.Dir
	ownershipCommand.Env = command.Env
	ownershipOutput, ownershipErr := ownershipCommand.CombinedOutput()
	if ownershipErr != nil {
		t.Fatalf("ownership drift repair: %v\n%s", ownershipErr, ownershipOutput)
	}
	if companions.documents["seeker"]["proactiveSearchEnabled"] != false || companions.documents["seeker"]["instances"].([]any)[0].(map[string]any)["enabled"] != false || seerrSonarr[0]["preventSearch"] != true {
		t.Fatal("apply did not repair all competing proactive owners")
	}
	companions.mode = "season_context"
	contextCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	contextCommand.Dir = command.Dir
	contextCommand.Env = command.Env
	contextOutput, contextErr := contextCommand.CombinedOutput()
	companions.mode = "episode"
	if contextErr == nil || !strings.Contains(string(contextOutput), "VERIFY_EPISODE_SEARCH_CONTEXT_INVALID") {
		t.Fatalf("Houndarr drift did not require guided correction: %v\n%s", contextErr, contextOutput)
	}
	originalMovieMinimum := movieQualityDefinitions[1]["minSize"]
	movieQualityDefinitions[1]["minSize"] = 11.5
	decimalDriftCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	decimalDriftCommand.Dir = command.Dir
	decimalDriftCommand.Env = command.Env
	decimalDriftOutput, err := decimalDriftCommand.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted material decimal quality-definition drift: %s", decimalDriftOutput)
	}
	if !strings.Contains(string(decimalDriftOutput), `Movie Library policy drift: quality definition "WEBDL-1080p" differs`) {
		t.Errorf("decimal quality-definition drift = %q, want affected quality", decimalDriftOutput)
	}
	movieQualityDefinitions[1]["minSize"] = originalMovieMinimum

	originalSeriesPreferred := seriesQualityDefinitions[0]["preferredSize"]
	seriesQualityDefinitions[0]["preferredSize"] = nil
	nullDriftCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	nullDriftCommand.Dir = command.Dir
	nullDriftCommand.Env = command.Env
	nullDriftOutput, err := nullDriftCommand.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted null finite quality-definition size: %s", nullDriftOutput)
	}
	if !strings.Contains(string(nullDriftOutput), `Series Library policy drift: quality definition "WEBDL-1080p" differs`) {
		t.Errorf("null quality-definition drift = %q, want affected quality", nullDriftOutput)
	}
	seriesQualityDefinitions[0]["preferredSize"] = originalSeriesPreferred

	originalMovieQualityProfiles := movieQualityProfiles
	originalSeriesQualityProfiles := seriesQualityProfiles
	movieQualityProfiles = nil
	policyCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	policyCommand.Dir = command.Dir
	policyCommand.Env = command.Env
	policyOutput, err := policyCommand.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted Movie Library policy drift: %s", policyOutput)
	}
	for _, want := range []string{
		"manual action required",
		"http://127.0.0.1:" + apiURL.Port(),
		"https://github.com/Dictionarry-Hub/trash-pcd",
		"9e424382191de7d507efc9806ac3c807793d1c60",
		"HD Bluray + WEB",
		"Jellyfin TMDB",
		"Movie quality definitions",
		"Default",
		"run sync",
		"rerun media-stack apply",
		"Movie Library policy drift",
	} {
		if !strings.Contains(string(policyOutput), want) {
			t.Errorf("Movie Library policy guidance = %q, want %q", policyOutput, want)
		}
	}
	movieQualityProfiles = originalMovieQualityProfiles
	seriesQualityProfiles = nil
	seriesPolicyCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	seriesPolicyCommand.Dir = command.Dir
	seriesPolicyCommand.Env = command.Env
	seriesPolicyOutput, err := seriesPolicyCommand.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted Series Library policy drift: %s", seriesPolicyOutput)
	}
	for _, want := range []string{
		"manual action required",
		"http://127.0.0.1:" + apiURL.Port(),
		"https://github.com/Dictionarry-Hub/trash-pcd",
		"9e424382191de7d507efc9806ac3c807793d1c60",
		"WEB-1080p",
		"Jellyfin TVDB",
		"Series quality definitions",
		"Default",
		"run sync",
		"rerun media-stack apply",
		"Series Library policy drift",
	} {
		if !strings.Contains(string(seriesPolicyOutput), want) {
			t.Errorf("Series Library policy guidance = %q, want %q", seriesPolicyOutput, want)
		}
	}
	seriesQualityProfiles = originalSeriesQualityProfiles
	profilarrInstances = profilarrInstances[:1]
	seriesQualityProfiles = nil
	seriesPolicyObservationsBeforeBootstrap := make(map[string]int, len(seriesPolicyObservations))
	for observation, count := range seriesPolicyObservations {
		seriesPolicyObservationsBeforeBootstrap[observation] = count
	}
	thirdCommand := exec.Command("go", "run", "./cmd/media-stack", "apply", "--environment", "staging", "--config", configPath)
	thirdCommand.Dir = command.Dir
	thirdCommand.Env = command.Env
	thirdOutput, err := thirdCommand.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted an incomplete Profilarr bootstrap: %s", thirdOutput)
	}
	for _, want := range []string{"PROFILARR_NON_FRESH_STATE", "guided Profilarr setup"} {
		if !strings.Contains(string(thirdOutput), want) {
			t.Errorf("incomplete Profilarr guidance = %q, want %q", thirdOutput, want)
		}
	}
	if strings.Contains(string(thirdOutput), "Series Library policy drift") {
		t.Errorf("apply checked Series Library policy before Profilarr bootstrap: %s", thirdOutput)
	}
	for observation, count := range seriesPolicyObservations {
		if count != seriesPolicyObservationsBeforeBootstrap[observation] {
			t.Errorf("apply observed Sonarr %s before Profilarr bootstrap", observation)
		}
	}
}

func TestApplyRedactsCredentialsFromUnhealthyGluetunFailure(t *testing.T) {
	temporary := t.TempDir()
	binary := filepath.Join(temporary, "media-stack")
	build := exec.Command("go", "build", "-o", binary, "./cmd/media-stack")
	build.Dir = repositoryRoot(t)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build media-stack: %v\n%s", err, output)
	}
	configPath := filepath.Join(temporary, "media-stack.yaml")
	writeFile(t, configPath, readFile(t, filepath.Join(repositoryRoot(t), "tests", "fixtures", "media-stack.yaml")), 0o600)
	if err := os.Mkdir(filepath.Join(temporary, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(temporary, "secrets", "staging.sops.yaml"), []byte("encrypted: true\n"), 0o600)
	binDirectory := filepath.Join(temporary, "bin")
	if err := os.Mkdir(binDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(binDirectory, "sops"), []byte(`#!/bin/sh
printf 'nordvpn:\n  openvpn:\n    serviceUsername: failure-service-user\n    servicePassword: failure-service-password\nprofilarr:\n  apiKey: fixture-profilarr-api-key-32-characters\njellyfin:\n  username: household\n  password: fixture-jellyfin-password\nqbittorrent:\n  username: household\n  password: fixture-qbittorrent-password\n'
`), 0o700)
	writeFile(t, filepath.Join(binDirectory, "docker"), []byte(`#!/bin/sh
cat >/dev/null
printf 'authentication failed for failure-service-user with failure-service-password\n' >&2
exit 1
`), 0o700)

	command := exec.Command(binary, "apply", "--environment", "staging", "--config", configPath)
	command.Dir = repositoryRoot(t)
	command.Env = append(os.Environ(),
		"PATH="+binDirectory+string(os.PathListSeparator)+os.Getenv("PATH"),
		"XDG_RUNTIME_DIR="+filepath.Join(temporary, "runtime"),
	)
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("apply accepted unhealthy Gluetun: %s", output)
	}
	if exitError, ok := err.(*exec.ExitError); !ok || exitError.ExitCode() != 1 {
		t.Errorf("unhealthy Gluetun exit = %v, want operational exit 1", err)
	}
	for _, secret := range []string{"failure-service-user", "failure-service-password"} {
		if strings.Contains(string(output), secret) {
			t.Errorf("apply failure exposed secret %q: %s", secret, output)
		}
	}
	if !strings.Contains(string(output), "start healthy Gluetun") || !strings.Contains(string(output), "[REDACTED]") {
		t.Errorf("apply failure is not actionable and redacted: %s", output)
	}
}
