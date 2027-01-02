package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"javboss/internal/common"
	"javboss/internal/common/logging"
	"javboss/internal/db"
	"javboss/internal/jav/enrichment"
	"javboss/internal/jav/scrape/cover"
	"javboss/internal/models"
	"javboss/internal/video/screenshot"
)

const (
	defaultListLimit = 1000
	maxListLimit     = 2000
	defaultLatestCap = 20
	imageWaitTimeout = 5 * time.Second
)

// Handler serves a read-only, Jellyfin-compatible HTTP API backed by JavBoss data.
type Handler struct {
	store    *db.Store
	auth     AuthVerifier
	serverID string
	ids      *IDCodec
	tokens   *TokenSigner
	userID   string
	playback *playbackTracker
}

// NewHandler creates a Handler using persisted server ID and secret keys.
func NewHandler(ctx context.Context, store *db.Store, auth AuthVerifier) (*Handler, error) {
	serverID, secret, err := EnsureServerSecrets(ctx, store)
	if err != nil {
		return nil, err
	}
	return NewHandlerWithSecrets(store, auth, serverID, secret)
}

// NewHandlerWithSecrets builds a Handler with explicit server ID and secret (useful in tests).
func NewHandlerWithSecrets(store *db.Store, auth AuthVerifier, serverID string, secret []byte) (*Handler, error) {
	ids, err := NewIDCodec(secret)
	if err != nil {
		return nil, err
	}
	tokens, err := NewTokenSigner(secret)
	if err != nil {
		return nil, err
	}
	return &Handler{
		store:    store,
		auth:     auth,
		serverID: serverID,
		ids:      ids,
		tokens:   tokens,
		userID:   ids.Encode(KindUser, 1),
		playback: newPlaybackTracker(store),
	}, nil
}

func (handler *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, HEAD, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	rawPath := r.URL.Path
	segments := splitPathSegments(rawPath)
	if len(segments) > 0 && strings.EqualFold(segments[0], "emby") {
		segments = segments[1:]
	}
	lower := make([]string, len(segments))
	for i, seg := range segments {
		lower[i] = strings.ToLower(seg)
	}

	// Public endpoints required before login.
	switch {
	case matchPath(lower, "system", "info", "public") && isReadMethod(r.Method):
		handler.handlePublicSystemInfo(w, r)
		return
	case matchPath(lower, "system", "ping") && (isReadMethod(r.Method) || r.Method == http.MethodPost):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("JavBoss"))
		}
		return
	case matchPath(lower, "quickconnect", "enabled") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, false)
		return
	case matchPath(lower, "branding", "configuration") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, map[string]any{"LoginDisclaimer": "", "CustomCss": "", "SplashscreenEnabled": false})
		return
	case matchPath(lower, "users", "public") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []UserDto{})
		return
	case matchPath(lower, "users", "authenticatebyname") && r.Method == http.MethodPost:
		handler.handleAuthenticateByName(w, r)
		return
	}

	clientAuth := ExtractClientAuth(r)

	// Media and image routes are addressed by unguessable AES-128 GUIDs (matching real Jellyfin).
	// If a token is supplied on stream or subtitle URLs, reject invalid or revoked tokens.
	if isReadMethod(r.Method) {
		if len(lower) >= 4 && lower[0] == "items" && lower[2] == "images" && (len(lower) == 4 || len(lower) == 5) {
			handler.handleItemImage(w, r, segments[1], lower[3])
			return
		}
		if len(lower) == 3 && lower[0] == "videos" && (lower[2] == "stream" || strings.HasPrefix(lower[2], "stream.")) {
			if clientAuth.Token != "" && !handler.tokens.Verify(clientAuth.Token, handler.auth.SessionVersion()) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Unauthorized"})
				return
			}
			handler.handleVideoStream(w, r, segments[1])
			return
		}
		if len(lower) == 6 && lower[0] == "videos" && lower[3] == "subtitles" && (lower[5] == "stream" || strings.HasPrefix(lower[5], "stream.")) {
			if clientAuth.Token != "" && !handler.tokens.Verify(clientAuth.Token, handler.auth.SessionVersion()) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Unauthorized"})
				return
			}
			_, ext, _ := strings.Cut(lower[5], ".")
			handler.handleSubtitleStream(w, r, segments[1], segments[2], segments[4], ext)
			return
		}
		if len(lower) == 7 && lower[0] == "videos" && lower[3] == "subtitles" && (lower[6] == "stream" || strings.HasPrefix(lower[6], "stream.")) {
			if clientAuth.Token != "" && !handler.tokens.Verify(clientAuth.Token, handler.auth.SessionVersion()) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Unauthorized"})
				return
			}
			_, ext, _ := strings.Cut(lower[6], ".")
			handler.handleSubtitleStream(w, r, segments[1], segments[2], segments[4], ext)
			return
		}
	}

	// All remaining endpoints require a valid signed token.
	if !handler.tokens.Verify(clientAuth.Token, handler.auth.SessionVersion()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Unauthorized"})
		return
	}

	switch {
	case len(lower) == 3 && lower[0] == "items" && (lower[2] == "download" || lower[2] == "file") && isReadMethod(r.Method):
		handler.handleVideoStream(w, r, segments[1])
	case matchPath(lower, "sessions", "logout") && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusNoContent)
	case matchPath(lower, "system", "info") && isReadMethod(r.Method):
		handler.handleSystemInfo(w, r)
	case matchPath(lower, "system", "endpoint") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, map[string]any{"IsLocal": false, "IsInNetwork": true})
	case matchPath(lower, "localization", "options") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []map[string]string{{"Name": "Chinese (Simplified)", "Value": "zh-CN"}, {"Name": "English", "Value": "en-US"}})
	case matchPath(lower, "localization", "cultures") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []map[string]any{})
	case (matchPath(lower, "users", "me") || (len(lower) == 2 && lower[0] == "users")) && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, handler.userDTO())
	case (matchPath(lower, "userviews") || matchPath(lower, "library", "mediafolders") || (len(lower) == 3 && lower[0] == "users" && lower[2] == "views")) && isReadMethod(r.Method):
		handler.handleViews(w, r)
	case len(lower) == 3 && lower[0] == "users" && lower[2] == "groupingoptions" && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []any{})
	case len(lower) == 3 && lower[0] == "users" && lower[2] == "suggestions" && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
	case matchPath(lower, "library", "virtualfolders") && isReadMethod(r.Method):
		handler.handleVirtualFolders(w, r)
	case len(lower) == 2 && lower[0] == "displaypreferences" && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, map[string]any{
			"Id":          segments[1],
			"SortBy":      "SortName",
			"SortOrder":   "Ascending",
			"CustomPrefs": map[string]string{},
		})
	case (matchPath(lower, "shows", "nextup") || matchPath(lower, "shows", "upcoming") || matchPath(lower, "years")) && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
	case matchPath(lower, "movies", "recommendations") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []RecommendationDto{})
	case (matchPath(lower, "items", "latest") || (len(lower) == 4 && lower[0] == "users" && lower[2] == "items" && lower[3] == "latest")) && isReadMethod(r.Method):
		handler.handleLatestItems(w, r, clientAuth.Token)
	case (matchPath(lower, "useritems", "resume") || (len(lower) == 4 && lower[0] == "users" && lower[2] == "items" && lower[3] == "resume")) && isReadMethod(r.Method):
		handler.handleResumeItems(w, r, clientAuth.Token)
	case (matchPath(lower, "items", "filters") || matchPath(lower, "items", "filters2") ||
		(len(lower) == 4 && lower[0] == "users" && lower[2] == "items" && (lower[3] == "filters" || lower[3] == "filters2"))) && isReadMethod(r.Method):
		handler.handleFilters(w, r)
	case (matchPath(lower, "items", "counts") ||
		(len(lower) == 4 && lower[0] == "users" && lower[2] == "items" && lower[3] == "counts")) && isReadMethod(r.Method):
		handler.handleItemCounts(w, r)
	case (matchPath(lower, "items") || (len(lower) == 3 && lower[0] == "users" && lower[2] == "items")) && isReadMethod(r.Method):
		handler.handleItems(w, r, clientAuth.Token)
	case len(lower) == 3 && lower[0] == "items" && lower[2] == "playbackinfo" && (isReadMethod(r.Method) || r.Method == http.MethodPost):
		handler.handlePlaybackInfo(w, r, segments[1], clientAuth.Token)
	case len(lower) == 3 && (lower[0] == "items" || lower[0] == "movies") && lower[2] == "similar" && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
	case ((len(lower) == 3 && lower[0] == "items" && lower[2] == "intros") ||
		(len(lower) == 5 && lower[0] == "users" && lower[2] == "items" && lower[4] == "intros")) && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
	case ((len(lower) == 3 && lower[0] == "items" && (lower[2] == "localtrailers" || lower[2] == "specialfeatures" || lower[2] == "ancestors")) ||
		(len(lower) == 5 && lower[0] == "users" && lower[2] == "items" && (lower[4] == "localtrailers" || lower[4] == "specialfeatures"))) && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []BaseItemDto{})
	case len(lower) == 3 && lower[0] == "items" && lower[2] == "thememedia" && isReadMethod(r.Method):
		empty := ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0}
		writeJSON(w, http.StatusOK, map[string]ItemsResult{
			"ThemeVideosResult":     empty,
			"ThemeSongsResult":      empty,
			"SoundtrackSongsResult": empty,
		})
	case len(lower) == 3 && lower[0] == "items" && (lower[2] == "themesongs" || lower[2] == "themevideos") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
	case len(lower) == 3 && lower[0] == "videos" && lower[2] == "additionalparts" && isReadMethod(r.Method):
		handler.handleAdditionalParts(w, r, segments[1], clientAuth.Token)
	case matchPath(lower, "videos", "activeencodings") && r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case (len(lower) == 5 && lower[0] == "users" && lower[2] == "items" && lower[4] == "userdata" ||
		len(lower) == 3 && lower[0] == "useritems" && lower[2] == "userdata") && isReadMethod(r.Method):
		itemID := segments[1]
		if len(segments) == 5 {
			itemID = segments[3]
		}
		handler.handleUserData(w, r, itemID)
	case (len(lower) == 5 && lower[0] == "users" && lower[2] == "items" && lower[4] == "userdata" ||
		len(lower) == 3 && lower[0] == "useritems" && lower[2] == "userdata") && r.Method == http.MethodPost:
		itemID := segments[1]
		if len(segments) == 5 {
			itemID = segments[3]
		}
		handler.handleUpdateUserData(w, r, itemID)
	case (len(lower) == 4 && lower[0] == "users" && lower[2] == "playeditems" ||
		len(lower) == 2 && lower[0] == "userplayeditems") && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		itemID := segments[1]
		if len(segments) == 4 {
			itemID = segments[3]
		}
		if video, err := handler.resolveTargetVideo(r.Context(), itemID, ""); err == nil && video != nil {
			handler.playback.SetResumePosition(video.LocationID, 0, 0)
		}
		handler.handleUserData(w, r, itemID)
	case (len(lower) == 4 && lower[0] == "users" && lower[2] == "favoriteitems" ||
		len(lower) == 2 && lower[0] == "userfavoriteitems") && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		itemID := segments[1]
		if len(segments) == 4 {
			itemID = segments[3]
		}
		handler.handleUserData(w, r, itemID)
	case (len(lower) == 2 && lower[0] == "items" || (len(lower) == 4 && lower[0] == "users" && lower[2] == "items")) && isReadMethod(r.Method):
		itemID := segments[1]
		if len(segments) == 4 {
			itemID = segments[3]
		}
		handler.handleItemDetail(w, r, itemID, clientAuth.Token)
	case matchPath(lower, "search", "hints") && isReadMethod(r.Method):
		handler.handleSearchHints(w, r)
	case matchPath(lower, "genres") && isReadMethod(r.Method):
		handler.handleGenres(w, r)
	case matchPath(lower, "studios") && isReadMethod(r.Method):
		handler.handleStudios(w, r)
	case matchPath(lower, "persons") && isReadMethod(r.Method):
		handler.handlePersons(w, r)
	case len(lower) == 4 && lower[0] == "persons" && lower[2] == "images" && lower[3] == "primary" && isReadMethod(r.Method):
		handler.handlePersonImage(w, r, segments[1])
	case len(lower) == 2 && lower[0] == "persons" && isReadMethod(r.Method):
		handler.handlePersonByName(w, r, segments[1])
	case matchPath(lower, "sessions") && isReadMethod(r.Method):
		writeJSON(w, http.StatusOK, []SessionInfo{handler.sessionInfo(clientAuth)})
	case (matchPath(lower, "sessions", "capabilities") || matchPath(lower, "sessions", "capabilities", "full")) && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusNoContent)
	case matchPath(lower, "sessions", "playing") && r.Method == http.MethodPost:
		handler.handlePlaying(w, r, clientAuth)
	case matchPath(lower, "sessions", "playing", "progress") && r.Method == http.MethodPost:
		handler.handlePlayingProgress(w, r, clientAuth)
	case matchPath(lower, "sessions", "playing", "stopped") && r.Method == http.MethodPost:
		handler.handlePlayingStopped(w, r, clientAuth)
	case matchPath(lower, "sessions", "playing", "ping") && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		writeJSON(w, http.StatusForbidden, map[string]string{"Message": "Read-only server"})
	default:
		logging.Info("jellyfin unhandled: %s %s", r.Method, r.URL.RequestURI())
		writeJSON(w, http.StatusNotFound, map[string]any{})
	}
}

func (handler *Handler) handlePublicSystemInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, handler.publicSystemInfo(r))
}

func (handler *Handler) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, SystemInfo{
		PublicSystemInfo:           handler.publicSystemInfo(r),
		OperatingSystemDisplayName: runtime.GOOS,
		SupportsLibraryMonitor:     false,
		WebSocketPortNumber:        0,
		HasUpdateAvailable:         false,
	})
}

func (handler *Handler) publicSystemInfo(r *http.Request) PublicSystemInfo {
	localAddr := ""
	if r.Host != "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		localAddr = scheme + "://" + r.Host
	}
	return PublicSystemInfo{
		LocalAddress:           localAddr,
		ServerName:             "JavBoss",
		Version:                "10.10.3",
		ProductName:            "Jellyfin Server",
		OperatingSystem:        runtime.GOOS,
		Id:                     handler.serverID,
		StartupWizardCompleted: true,
	}
}

func (handler *Handler) userDTO() UserDto {
	return UserDto{
		Name:                  DefaultUsername,
		ServerId:              handler.serverID,
		Id:                    handler.userID,
		HasPassword:           true,
		HasConfiguredPassword: true,
		Configuration: UserConfiguration{
			PlayDefaultAudioTrack:      true,
			SubtitleLanguagePreference: "chi",
			GroupedFolders:             []string{},
			SubtitleMode:               "Default",
			OrderedViews:               []string{},
			LatestItemsExcludes:        []string{},
			MyMediaExcludes:            []string{},
			RememberAudioSelections:    true,
			RememberSubtitleSelections: true,
		},
		Policy: UserPolicy{
			IsAdministrator:                  false,
			EnableUserPreferenceAccess:       true,
			EnableRemoteAccess:               true,
			EnableMediaPlayback:              true,
			EnableContentDownloading:         true,
			EnableAllDevices:                 true,
			EnableAllChannels:                true,
			EnableAllFolders:                 true,
			EnabledFolders:                   []string{},
			LoginAttemptsBeforeLockout:       5,
			AuthenticationProviderId:         "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider",
			PasswordResetProviderId:          "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider",
			SyncPlayAccess:                   "None",
			BlockedTags:                      []string{},
			AllowedTags:                      []string{},
			EnableMediaDeletionFromFolders:   []string{},
			EnableContentDeletionFromFolders: []string{},
		},
	}
}

func (handler *Handler) sessionInfo(clientAuth ClientAuth) SessionInfo {
	client := clientAuth.Client
	if client == "" {
		client = "Jellyfin Client"
	}
	device := clientAuth.Device
	if device == "" {
		device = "VR Device"
	}
	deviceID := clientAuth.DeviceID
	if deviceID == "" {
		deviceID = "default-device"
	}
	return SessionInfo{
		Id:                    deviceID,
		UserId:                handler.userID,
		UserName:              DefaultUsername,
		Client:                client,
		DeviceId:              deviceID,
		DeviceName:            device,
		ApplicationVersion:    clientAuth.Version,
		LastActivityDate:      time.Now().UTC().Format(timeFormatISO),
		IsActive:              true,
		SupportsRemoteControl: false,
		SupportsMediaControl:  false,
		PlayableMediaTypes:    []string{"Video"},
		SupportedCommands:     []string{},
	}
}

func (handler *Handler) handleAuthenticateByName(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req struct {
		Username string `json:"Username"`
		Pw       string `json:"Pw"`
		Password string `json:"Password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"Message": "Invalid login payload"})
		return
	}
	if !strings.EqualFold(strings.TrimSpace(req.Username), DefaultUsername) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Invalid username or password"})
		return
	}
	password := req.Pw
	if password == "" {
		password = req.Password
	}
	clientIP := requestClientIP(r)
	version, retryAfter, err := handler.auth.VerifyPassword(clientIP, password)
	if err != nil {
		if errors.Is(err, ErrLoginLocked) {
			secs := max(int(retryAfter.Seconds()), 1)
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"Message": "Too many login attempts"})
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"Message": "Invalid username or password"})
		return
	}
	token, err := handler.tokens.Issue(version)
	if err != nil {
		logging.Error("issue jellyfin token: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"Message": "Failed to issue token"})
		return
	}
	writeJSON(w, http.StatusOK, AuthenticationResult{
		User:        handler.userDTO(),
		SessionInfo: handler.sessionInfo(ExtractClientAuth(r)),
		AccessToken: token,
		ServerId:    handler.serverID,
	})
}

func (handler *Handler) loadDisplayPrefs(ctx context.Context, token string, includeDetail, includeMediaSrc bool) displayPreferences {
	prefs := displayPreferences{
		preferZhTitle:   true,
		preferZhIdol:    true,
		simplifyTags:    true,
		subtitleLangs:   []string{"zh-CN", "zh-TW"},
		includeDetail:   includeDetail,
		includeMediaSrc: includeMediaSrc,
		token:           token,
	}
	if cfg, err := handler.store.ListConfig(ctx); err == nil {
		if cfg["jav_title_translation_enabled"] == "false" {
			prefs.preferZhTitle = false
		}
		if cfg["jav_idol_prefer_chinese_name"] == "false" {
			prefs.preferZhIdol = false
		}
		if cfg["jav_tag_show_simplified"] == "false" {
			prefs.simplifyTags = false
		}
		if cfg["subtitle_language"] == "zh-TW" {
			prefs.subtitleLangs = []string{"zh-TW", "zh-CN"}
		}
	}
	if appCfg := common.CurrentConfig(); appCfg != nil && strings.TrimSpace(appCfg.DatabasePath) != "" {
		prefs.dataDir = filepath.Dir(appCfg.DatabasePath)
		prefs.avatarDir = filepath.Join(prefs.dataDir, "avatars")
	}
	return prefs
}

func (handler *Handler) buildViews(ctx context.Context) ([]BaseItemDto, error) {
	views := []BaseItemDto{
		handler.viewDTO(KindView, ViewVRJav, "VR 专区"),
	}
	if vrIdolCount, err := handler.store.CountVisibleJavIdols(ctx, true); err == nil && vrIdolCount > 0 {
		vrIdolsView := handler.viewDTOWithCollectionType(KindView, ViewVRIdols, "VR 女优", "homevideos")
		vrIdolsView.ChildCount = vrIdolCount
		vrIdolsView.RecursiveItemCount = vrIdolCount
		views = append(views, vrIdolsView)
	} else if err != nil {
		logging.Error("jellyfin count vr idols: %v", err)
	}
	if vrVideoCount, err := handler.store.CountVideos(ctx, nil, "", nil, db.VideoFilter{HideJav: true, VROnly: true}); err == nil && vrVideoCount > 0 {
		vrVideosView := handler.viewDTO(KindView, ViewVRVideos, "VR 其它视频")
		vrVideosView.ChildCount = vrVideoCount
		vrVideosView.RecursiveItemCount = vrVideoCount
		views = append(views, vrVideosView)
	} else if err != nil {
		logging.Error("jellyfin count vr videos: %v", err)
	}
	views = append(views, handler.viewDTO(KindView, ViewAllJav, "全部 JAV"))
	if allIdolCount, err := handler.store.CountVisibleJavIdols(ctx, false); err == nil && allIdolCount > 0 {
		allIdolsView := handler.viewDTOWithCollectionType(KindView, ViewAllIdols, "全部女优", "homevideos")
		allIdolsView.ChildCount = allIdolCount
		allIdolsView.RecursiveItemCount = allIdolCount
		views = append(views, allIdolsView)
	} else if err != nil {
		logging.Error("jellyfin count all idols: %v", err)
	}
	views = append(views, handler.viewDTO(KindView, ViewAllVideos, "全部视频"))
	if groups, err := handler.store.ListJavFavoriteGroups(ctx, db.JavFavoriteEntityJav, nil); err == nil {
		for _, group := range groups {
			view := handler.viewDTO(KindFavoriteGroup, group.ID, "收藏 · "+group.Name)
			view.ChildCount = group.Count
			view.RecursiveItemCount = group.Count
			views = append(views, view)
		}
	} else {
		logging.Error("jellyfin list favorite groups: %v", err)
	}
	if presets, err := handler.store.ListJavFilterPresets(ctx); err == nil && presets != nil {
		for _, preset := range presets.Items {
			views = append(views, handler.viewDTO(KindPreset, preset.ID, "筛选 · "+preset.Name))
		}
	} else if err != nil {
		logging.Error("jellyfin list filter presets: %v", err)
	}
	return views, nil
}

func (handler *Handler) viewDTO(kind byte, id int64, name string) BaseItemDto {
	return handler.viewDTOWithCollectionType(kind, id, name, "movies")
}

func (handler *Handler) viewDTOWithCollectionType(kind byte, id int64, name, collectionType string) BaseItemDto {
	itemID := handler.ids.Encode(kind, id)
	return BaseItemDto{
		Name:              name,
		SortName:          name,
		ServerId:          handler.serverID,
		Id:                itemID,
		Etag:              itemID,
		IsFolder:          true,
		Type:              "CollectionFolder",
		CollectionType:    collectionType,
		LocationType:      "FileSystem",
		ImageTags:         map[string]string{"Primary": itemID},
		BackdropImageTags: []string{},
	}
}

func (handler *Handler) handleViews(w http.ResponseWriter, r *http.Request) {
	views, err := handler.buildViews(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, ItemsResult{
		Items:            views,
		TotalRecordCount: int64(len(views)),
		StartIndex:       0,
	})
}

func (handler *Handler) handleVirtualFolders(w http.ResponseWriter, r *http.Request) {
	views, err := handler.buildViews(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	folders := make([]map[string]any, 0, len(views))
	for _, view := range views {
		collectionType := view.CollectionType
		if collectionType == "" {
			collectionType = "movies"
		}
		folders = append(folders, map[string]any{
			"Name":           view.Name,
			"ItemId":         view.Id,
			"CollectionType": collectionType,
			"Locations":      []string{},
		})
	}
	writeJSON(w, http.StatusOK, folders)
}

const maxSearchMatchIdolIDs = 200

func (handler *Handler) idolSearchIDs(ctx context.Context, search string, vrOnly bool) ([]int64, []db.VisibleIdolMatch) {
	if strings.TrimSpace(search) == "" {
		return nil, nil
	}
	matches, err := handler.store.SearchVisibleJavIdols(ctx, search, vrOnly)
	if err != nil {
		logging.Error("jellyfin search idols: %v", err)
		return nil, nil
	}
	capLen := min(len(matches), maxSearchMatchIdolIDs)
	ids := make([]int64, capLen)
	for i := 0; i < capLen; i++ {
		ids[i] = matches[i].ID
	}
	return ids, matches
}

func (handler *Handler) filterAndSortIdols(idols []db.VisibleIdolMatch, query url.Values, prefs displayPreferences) []db.VisibleIdolMatch {
	startsWith := strings.ToLower(strings.TrimSpace(getQueryCI(query, "NameStartsWith")))
	startsOrGreater := strings.ToLower(strings.TrimSpace(getQueryCI(query, "NameStartsWithOrGreater")))
	filtered := idols
	if startsWith != "" || startsOrGreater != "" {
		filtered = make([]db.VisibleIdolMatch, 0, len(idols))
		for _, idol := range idols {
			display := strings.ToLower(visibleIdolDisplayName(idol, prefs.preferZhIdol))
			if startsWith != "" && !strings.HasPrefix(display, startsWith) {
				continue
			}
			if startsOrGreater != "" && display < startsOrGreater {
				continue
			}
			filtered = append(filtered, idol)
		}
	}
	sortBy := ""
	if parts := splitCSV(getQueryCI(query, "SortBy")); len(parts) > 0 {
		sortBy = strings.ToLower(parts[0])
	}
	if sortBy == "sortname" || sortBy == "name" {
		desc := strings.EqualFold(strings.TrimSpace(getQueryCI(query, "SortOrder")), "Descending")
		out := slices.Clone(filtered)
		slices.SortFunc(out, func(left, right db.VisibleIdolMatch) int {
			leftName := strings.ToLower(visibleIdolDisplayName(left, prefs.preferZhIdol))
			rightName := strings.ToLower(visibleIdolDisplayName(right, prefs.preferZhIdol))
			order := strings.Compare(leftName, rightName)
			if desc {
				return -order
			}
			return order
		})
		return out
	}
	return filtered
}

func visibleIdolDisplayName(idol db.VisibleIdolMatch, preferZh bool) string {
	if preferZh && strings.TrimSpace(idol.ChineseName) != "" {
		return strings.TrimSpace(idol.ChineseName)
	}
	return strings.TrimSpace(idol.Name)
}

func (handler *Handler) serveIdolFolderList(w http.ResponseWriter, r *http.Request, parentID string, vrOnly bool, startIndex, limit int, search string, prefs displayPreferences) {
	idols, err := handler.store.SearchVisibleJavIdols(r.Context(), search, vrOnly)
	if err != nil {
		logging.Error("jellyfin list idol folders: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	idols = handler.filterAndSortIdols(idols, r.URL.Query(), prefs)
	total := int64(len(idols))
	idols = slicePage(idols, startIndex, limit)
	kind := KindIdol
	if vrOnly {
		kind = KindVRIdol
	}
	items := make([]BaseItemDto, 0, len(idols))
	for _, idol := range idols {
		name := visibleIdolDisplayName(idol, prefs.preferZhIdol)
		items = append(items, BaseItemDto{
			Name:               name,
			OriginalTitle:      idol.Name,
			SortName:           name,
			ServerId:           handler.serverID,
			Id:                 handler.ids.Encode(kind, idol.ID),
			ParentId:           parentID,
			Type:               "Folder",
			IsFolder:           true,
			LocationType:       "FileSystem",
			ChildCount:         idol.WorkCount,
			RecursiveItemCount: idol.WorkCount,
			ImageTags:          map[string]string{"Primary": fmt.Sprintf("a%d", idol.ID)},
			BackdropImageTags:  []string{},
		})
	}
	writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: total, StartIndex: startIndex})
}

func (handler *Handler) handleItems(w http.ResponseWriter, r *http.Request, token string) {
	ctx := r.Context()
	query := r.URL.Query()
	startIndex := parseQueryInt(query, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := parseQueryInt(query, "Limit", defaultListLimit)
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	includeMediaSrc := queryIncludesField(query, "MediaSources")
	prefs := handler.loadDisplayPrefs(ctx, token, false, includeMediaSrc)

	if rawIDs := strings.TrimSpace(getQueryCI(query, "Ids")); rawIDs != "" {
		items := handler.loadItemsByGUIDs(ctx, splitCSV(rawIDs), prefs)
		writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: int64(len(items)), StartIndex: 0})
		return
	}

	parentRaw := strings.TrimSpace(getQueryCI(query, "ParentId"))
	recursive := strings.EqualFold(getQueryCI(query, "Recursive"), "true")
	search := strings.TrimSpace(getQueryCI(query, "SearchTerm"))
	personIDsRaw := splitCSV(getQueryCI(query, "PersonIds"))
	personName := strings.TrimSpace(getQueryCI(query, "Person"))
	genreIDsRaw := splitCSV(getQueryCI(query, "GenreIds"))
	genreNames := splitCSV(getQueryCI(query, "Genres"))
	studioIDsRaw := splitCSV(getQueryCI(query, "StudioIds"))
	studioNames := splitCSV(getQueryCI(query, "Studios"))
	years := parseYearsCSV(getQueryCI(query, "Years"))
	includeTypes := splitCSV(getQueryCI(query, "IncludeItemTypes"))
	filterFlags := parseFilterFlags(query)

	hasAnyFilter := search != "" || len(personIDsRaw) > 0 || personName != "" ||
		len(genreIDsRaw) > 0 || len(genreNames) > 0 || len(studioIDsRaw) > 0 ||
		len(studioNames) > 0 || len(years) > 0 || filterFlags.any()

	if parentRaw == "" && !recursive && !hasAnyFilter && (len(includeTypes) == 0 || includesAnyType(includeTypes, "CollectionFolder", "UserView", "Folder")) {
		views, err := handler.buildViews(ctx)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{})
			return
		}
		writeJSON(w, http.StatusOK, ItemsResult{Items: views, TotalRecordCount: int64(len(views)), StartIndex: 0})
		return
	}

	var parentKind byte
	var parentID int64
	if parentRaw != "" {
		var ok bool
		parentKind, parentID, ok = handler.ids.Decode(parentRaw)
		if !ok {
			writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
			return
		}
	}

	if parentKind == KindView && (parentID == ViewVRIdols || parentID == ViewAllIdols) {
		vrOnly := parentID == ViewVRIdols
		movieOnlySearch := recursive && search != "" && len(includeTypes) > 0 && includesAnyType(includeTypes, "Movie", "Video") && !includesAnyType(includeTypes, "Folder", "Person")
		if !movieOnlySearch {
			handler.serveIdolFolderList(w, r, parentRaw, vrOnly, startIndex, limit, search, prefs)
			return
		}
	}

	if !includesAnyType(includeTypes, "Movie", "Video") {
		switch {
		case includesAnyType(includeTypes, "Person"):
			handler.handlePersons(w, r)
		case includesAnyType(includeTypes, "Genre"):
			handler.handleGenres(w, r)
		case includesAnyType(includeTypes, "Studio"):
			handler.handleStudios(w, r)
		default:
			writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
		}
		return
	}

	if parentKind == KindView && parentID == ViewVRVideos {
		if len(personIDsRaw) > 0 || personName != "" || len(genreIDsRaw) > 0 || len(studioIDsRaw) > 0 || len(studioNames) > 0 || len(years) > 0 {
			writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
			return
		}
		handler.serveVideoList(w, r, parentRaw, startIndex, limit, search, prefs, filterFlags, db.VideoFilter{HideJav: true, VROnly: true})
		return
	}
	if parentKind == KindView && parentID == ViewAllVideos && len(personIDsRaw) == 0 && len(genreIDsRaw) == 0 && len(studioIDsRaw) == 0 && personName == "" && len(studioNames) == 0 && len(years) == 0 {
		handler.serveVideoList(w, r, parentRaw, startIndex, limit, search, prefs, filterFlags, db.VideoFilter{})
		return
	}

	// Build JAV query filters from view + query params.
	var idolIDs, tagIDs []int64
	var prefix string
	searchFilters := db.JavSearchFilters{StudioID: -1}

	switch parentKind {
	case KindView:
		if parentID == ViewVRJav || parentID == ViewVRIdols {
			searchFilters.VROnly = true
		}
	case KindFavoriteGroup:
		searchFilters.FavoriteGroupID = parentID
	case KindPreset:
		preset, err := handler.store.GetJavFilterPreset(ctx, parentID)
		if err != nil || preset == nil {
			writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
			return
		}
		var presetSearch string
		idolIDs, tagIDs, presetSearch, prefix, searchFilters = PresetToSearchFilters(preset.Filters)
		if search == "" {
			search = presetSearch
		} else if presetSearch != "" {
			search = presetSearch + " " + search
		}
	case KindIdol:
		idolIDs = append(idolIDs, parentID)
	case KindVRIdol:
		idolIDs = append(idolIDs, parentID)
		searchFilters.VROnly = true
	case KindTag:
		tagIDs = append(tagIDs, parentID)
	case KindStudio:
		searchFilters.StudioID = parentID
	}

	for _, raw := range personIDsRaw {
		if kind, id, ok := handler.ids.Decode(raw); ok && (kind == KindIdol || kind == KindVRIdol) {
			idolIDs = append(idolIDs, id)
		}
	}
	if personName != "" {
		if idol, err := handler.store.GetJavIdolByName(ctx, personName); err == nil && idol != nil {
			idolIDs = append(idolIDs, idol.ID)
		}
	}
	for _, raw := range genreIDsRaw {
		if kind, id, ok := handler.ids.Decode(raw); ok && kind == KindTag {
			tagIDs = append(tagIDs, id)
		}
	}
	if len(genreNames) > 0 {
		if allTags, err := handler.store.ListJavTags(ctx, nil); err == nil {
			for _, gName := range genreNames {
				for _, tag := range allTags {
					if strings.EqualFold(tag.Name, gName) || strings.EqualFold(tag.SimplifiedName, gName) {
						tagIDs = append(tagIDs, tag.ID)
					}
				}
			}
		}
	}
	for _, raw := range studioIDsRaw {
		if kind, id, ok := handler.ids.Decode(raw); ok && kind == KindStudio {
			searchFilters.StudioID = id
		}
	}
	if len(studioNames) > 0 && searchFilters.StudioID < 0 {
		if studios, _, err := handler.store.ListJavStudios(ctx, studioNames[0], "", 5, 0, nil); err == nil {
			for _, studio := range studios {
				if strings.EqualFold(studio.Name, studioNames[0]) {
					searchFilters.StudioID = studio.ID
					break
				}
			}
		}
	}

	if filterFlags.played && filterFlags.unplayed {
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
		return
	}

	sortKey := mapJavSort(getQueryCI(query, "SortBy"), getQueryCI(query, "SortOrder"))
	if search != "" {
		matchedIDs, _ := handler.idolSearchIDs(ctx, search, searchFilters.VROnly)
		searchFilters.SearchMatchIdolIDs = matchedIDs
	}

	partFilter := db.JavPartFilter{
		Years:        years,
		FavoriteOnly: filterFlags.favorite,
	}
	if filterFlags.played {
		played := true
		partFilter.Played = &played
	} else if filterFlags.unplayed {
		played := false
		partFilter.Played = &played
	}
	if filterFlags.resumable {
		partFilter.RestrictLocations = true
		partFilter.LocationIDs = handler.playback.ResumeLocationIDs()
	}

	parts, total, err := handler.store.SearchJavParts(ctx, idolIDs, tagIDs, search, prefix, sortKey, limit, startIndex, nil, nil, searchFilters, partFilter)
	if err != nil {
		logging.Error("jellyfin search jav parts: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}

	items := make([]BaseItemDto, 0, len(parts))
	for i := range parts {
		items = append(items, handler.javPartToBaseItem(&parts[i], parentRaw, prefs, nil))
	}

	writeJSON(w, http.StatusOK, ItemsResult{
		Items:            items,
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (handler *Handler) serveVideoList(w http.ResponseWriter, r *http.Request, parentID string, startIndex, limit int, search string, prefs displayPreferences, flags itemFilterFlags, videoFilter db.VideoFilter) {
	ctx := r.Context()
	query := r.URL.Query()
	sortKey := mapVideoSort(getQueryCI(query, "SortBy"), getQueryCI(query, "SortOrder"))
	genreNames := splitCSV(getQueryCI(query, "Genres"))
	dbLimit, dbOffset := limit, startIndex
	if flags.any() {
		dbLimit = maxListLimit
		dbOffset = 0
	}
	videos, err := handler.store.ListVideos(ctx, dbLimit, dbOffset, genreNames, search, sortKey, nil, nil, videoFilter)
	if err != nil {
		logging.Error("jellyfin list videos: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	total, err := handler.store.CountVideos(ctx, genreNames, search, nil, videoFilter)
	if err != nil {
		logging.Error("jellyfin count videos: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	if err := handler.store.HydrateVideosJavMetadata(ctx, videos); err != nil {
		logging.Error("jellyfin hydrate video jav metadata: %v", err)
	}
	partInfoByLoc, err := handler.store.GetJavLocationPartInfo(ctx, videos)
	if err != nil {
		logging.Error("jellyfin load video part info: %v", err)
	}
	items := make([]BaseItemDto, 0, len(videos))
	for i := range videos {
		dto := handler.videoToBaseItemWithPart(&videos[i], partInfoByLoc[videos[i].LocationID], parentID, prefs, nil)
		if !matchesPostFilter(dto, nil, flags) {
			continue
		}
		items = append(items, dto)
	}
	if flags.any() {
		total = int64(len(items))
		if startIndex >= len(items) {
			items = []BaseItemDto{}
		} else {
			end := min(startIndex+limit, len(items))
			items = items[startIndex:end]
		}
	}
	writeJSON(w, http.StatusOK, ItemsResult{
		Items:            items,
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (handler *Handler) handleLatestItems(w http.ResponseWriter, r *http.Request, token string) {
	ctx := r.Context()
	query := r.URL.Query()
	limit := parseQueryInt(query, "Limit", defaultLatestCap)
	if limit <= 0 {
		limit = defaultLatestCap
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	prefs := handler.loadDisplayPrefs(ctx, token, false, queryIncludesField(query, "MediaSources"))
	parentRaw := strings.TrimSpace(getQueryCI(query, "ParentId"))

	var parentKind byte
	var parentID int64
	if parentRaw != "" {
		var ok bool
		parentKind, parentID, ok = handler.ids.Decode(parentRaw)
		if !ok {
			writeJSON(w, http.StatusOK, []BaseItemDto{})
			return
		}
	}

	if parentKind == KindView && (parentID == ViewVRIdols || parentID == ViewAllIdols) {
		writeJSON(w, http.StatusOK, []BaseItemDto{})
		return
	}
	if parentKind == KindView && (parentID == ViewAllVideos || parentID == ViewVRVideos) {
		var filter db.VideoFilter
		if parentID == ViewVRVideos {
			filter = db.VideoFilter{HideJav: true, VROnly: true}
		}
		videos, err := handler.store.ListVideos(ctx, limit, 0, nil, "", "recent", nil, nil, filter)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{})
			return
		}
		if err := handler.store.HydrateVideosJavMetadata(ctx, videos); err != nil {
			logging.Error("jellyfin hydrate latest video jav metadata: %v", err)
		}
		partInfoByLoc, err := handler.store.GetJavLocationPartInfo(ctx, videos)
		if err != nil {
			logging.Error("jellyfin load latest video part info: %v", err)
		}
		items := make([]BaseItemDto, 0, len(videos))
		for i := range videos {
			items = append(items, handler.videoToBaseItemWithPart(&videos[i], partInfoByLoc[videos[i].LocationID], parentRaw, prefs, nil))
		}
		writeJSON(w, http.StatusOK, items)
		return
	}

	var idolIDs, tagIDs []int64
	var search, prefix string
	searchFilters := db.JavSearchFilters{StudioID: -1}
	switch parentKind {
	case KindView:
		if parentID == ViewVRJav {
			searchFilters.VROnly = true
		}
	case KindFavoriteGroup:
		searchFilters.FavoriteGroupID = parentID
	case KindPreset:
		preset, err := handler.store.GetJavFilterPreset(ctx, parentID)
		if err != nil || preset == nil {
			writeJSON(w, http.StatusOK, []BaseItemDto{})
			return
		}
		idolIDs, tagIDs, search, prefix, searchFilters = PresetToSearchFilters(preset.Filters)
	}
	parts, _, err := handler.store.SearchJavParts(ctx, idolIDs, tagIDs, search, prefix, "recent", limit, 0, nil, nil, searchFilters)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	items := make([]BaseItemDto, 0, len(parts))
	for i := range parts {
		items = append(items, handler.javPartToBaseItem(&parts[i], parentRaw, prefs, nil))
	}
	// Jellyfin's /Items/Latest returns a bare JSON array, not ItemsResult.
	writeJSON(w, http.StatusOK, items)
}

func (handler *Handler) handleResumeItems(w http.ResponseWriter, r *http.Request, token string) {
	ctx := r.Context()
	query := r.URL.Query()
	startIndex := max(parseQueryInt(query, "StartIndex", 0), 0)
	limit := parseQueryInt(query, "Limit", 20)
	if limit <= 0 {
		limit = 20
	}
	prefs := handler.loadDisplayPrefs(ctx, token, false, queryIncludesField(query, "MediaSources"))
	locIDs := handler.playback.ResumeLocationIDs()
	total := int64(len(locIDs))
	items := make([]BaseItemDto, 0)
	if startIndex < len(locIDs) {
		end := min(startIndex+limit, len(locIDs))
		for _, locID := range locIDs[startIndex:end] {
			video, err := handler.store.GetActiveVideoForLocationID(ctx, locID)
			if err != nil || video == nil {
				continue
			}
			if video.JavID != nil && *video.JavID > 0 {
				if jav, err := handler.store.GetJav(ctx, *video.JavID, nil); err == nil && jav != nil {
					partIndex, partCount := javVideoPartPosition(jav.Videos, video.LocationID)
					items = append(items, handler.javPartToBaseItem(&db.JavPart{
						Jav:       *jav,
						Video:     *video,
						PartIndex: partIndex,
						PartCount: partCount,
					}, handler.ids.Encode(KindView, ViewAllJav), prefs, nil))
					continue
				}
			}
			items = append(items, handler.videoToBaseItem(video, handler.ids.Encode(KindView, ViewAllVideos), prefs, nil))
		}
	}
	writeJSON(w, http.StatusOK, ItemsResult{
		Items:            items,
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (handler *Handler) loadItemsByGUIDs(ctx context.Context, rawIDs []string, prefs displayPreferences) []BaseItemDto {
	items := make([]BaseItemDto, 0, len(rawIDs))
	for _, raw := range rawIDs {
		kind, id, ok := handler.ids.Decode(raw)
		if !ok {
			continue
		}
		dto, found := handler.loadSingleItem(ctx, kind, id, prefs)
		if found {
			items = append(items, dto)
		}
	}
	return items
}

func (handler *Handler) loadSingleItem(ctx context.Context, kind byte, id int64, prefs displayPreferences) (BaseItemDto, bool) {
	switch kind {
	case KindView:
		switch id {
		case ViewVRJav:
			return handler.viewDTO(KindView, ViewVRJav, "VR 专区"), true
		case ViewVRIdols:
			return handler.viewDTOWithCollectionType(KindView, ViewVRIdols, "VR 女优", "homevideos"), true
		case ViewVRVideos:
			return handler.viewDTO(KindView, ViewVRVideos, "VR 其它视频"), true
		case ViewAllJav:
			return handler.viewDTO(KindView, ViewAllJav, "全部 JAV"), true
		case ViewAllIdols:
			return handler.viewDTOWithCollectionType(KindView, ViewAllIdols, "全部女优", "homevideos"), true
		case ViewAllVideos:
			return handler.viewDTO(KindView, ViewAllVideos, "全部视频"), true
		}
	case KindFavoriteGroup:
		group, err := handler.store.GetJavFavoriteGroup(ctx, db.JavFavoriteEntityJav, id)
		if err == nil && group != nil {
			return handler.viewDTO(KindFavoriteGroup, group.ID, "收藏 · "+group.Name), true
		}
	case KindPreset:
		preset, err := handler.store.GetJavFilterPreset(ctx, id)
		if err == nil && preset != nil {
			return handler.viewDTO(KindPreset, preset.ID, "筛选 · "+preset.Name), true
		}
	case KindIdol, KindVRIdol:
		summary, err := handler.store.GetJavIdolSummary(ctx, id, nil)
		if err != nil || summary == nil {
			return BaseItemDto{}, false
		}
		displayName := strings.TrimSpace(summary.Name)
		if prefs.preferZhIdol && strings.TrimSpace(summary.ChineseName) != "" {
			displayName = strings.TrimSpace(summary.ChineseName)
		}
		var overviewParts []string
		if summary.Name != "" && summary.Name != displayName {
			overviewParts = append(overviewParts, "原名: "+summary.Name)
		}
		if strings.TrimSpace(summary.RomanName) != "" {
			overviewParts = append(overviewParts, "罗马音: "+strings.TrimSpace(summary.RomanName))
		}
		if len(summary.Aliases) > 0 {
			overviewParts = append(overviewParts, "别名: "+strings.Join(summary.Aliases, " / "))
		}
		itemType := "Person"
		if kind == KindVRIdol {
			itemType = "Folder"
		}
		return BaseItemDto{
			Name:               displayName,
			OriginalTitle:      summary.Name,
			SortName:           displayName,
			Overview:           strings.Join(overviewParts, " | "),
			ServerId:           handler.serverID,
			Id:                 handler.ids.Encode(kind, summary.ID),
			Type:               itemType,
			IsFolder:           true,
			LocationType:       "FileSystem",
			ChildCount:         summary.WorkCount,
			RecursiveItemCount: summary.WorkCount,
			ImageTags:          map[string]string{"Primary": fmt.Sprintf("a%d", summary.ID)},
			BackdropImageTags:  []string{},
		}, true
	case KindTag:
		tag, err := handler.store.GetJavTag(ctx, id)
		if err != nil || tag == nil {
			return BaseItemDto{}, false
		}
		name := tagDisplayName(*tag, prefs.simplifyTags)
		return BaseItemDto{
			Name:              name,
			SortName:          name,
			ServerId:          handler.serverID,
			Id:                handler.ids.Encode(KindTag, tag.ID),
			Type:              "Genre",
			IsFolder:          true,
			LocationType:      "FileSystem",
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
		}, true
	case KindStudio:
		studio, err := handler.store.GetJavStudioSummary(ctx, id, nil)
		if err != nil || studio == nil {
			return BaseItemDto{}, false
		}
		return BaseItemDto{
			Name:               studio.Name,
			SortName:           studio.Name,
			ServerId:           handler.serverID,
			Id:                 handler.ids.Encode(KindStudio, studio.ID),
			Type:               "Studio",
			IsFolder:           true,
			LocationType:       "FileSystem",
			ChildCount:         studio.WorkCount,
			RecursiveItemCount: studio.WorkCount,
			ImageTags:          map[string]string{},
			BackdropImageTags:  []string{},
		}, true
	case KindJav:
		jav, err := handler.store.GetJav(ctx, id, nil)
		if err != nil || jav == nil {
			return BaseItemDto{}, false
		}
		var subsByLoc map[int64][]ExternalSubtitle
		if prefs.includeMediaSrc {
			subsByLoc = make(map[int64][]ExternalSubtitle, len(jav.Videos))
			for i := range jav.Videos {
				vid := &jav.Videos[i]
				if fullPath, err := resolveSafePath(vid.Path, vid.DirectoryRef.Path); err == nil {
					subsByLoc[vid.LocationID] = DiscoverSubtitles(ctx, vid, fullPath, prefs.dataDir, prefs.subtitleLangs, 2)
				}
			}
		}
		return handler.javToBaseItem(jav, handler.ids.Encode(KindView, ViewAllJav), prefs, subsByLoc), true
	case KindLocation:
		video, err := handler.store.GetActiveVideoForLocationID(ctx, id)
		if err != nil || video == nil {
			return BaseItemDto{}, false
		}
		var subs []ExternalSubtitle
		if prefs.includeMediaSrc {
			if fullPath, err := resolveSafePath(video.Path, video.DirectoryRef.Path); err == nil {
				subs = DiscoverSubtitles(ctx, video, fullPath, prefs.dataDir, prefs.subtitleLangs, 2)
			}
		}
		if video.JavID != nil && *video.JavID > 0 {
			if jav, err := handler.store.GetJav(ctx, *video.JavID, nil); err == nil && jav != nil {
				partIndex, partCount := javVideoPartPosition(jav.Videos, video.LocationID)
				return handler.javPartToBaseItemWithID(&db.JavPart{
					Jav:       *jav,
					Video:     *video,
					PartIndex: partIndex,
					PartCount: partCount,
				}, handler.ids.Encode(KindLocation, video.LocationID), handler.ids.Encode(KindView, ViewAllJav), prefs, subs), true
			}
		}
		return handler.videoToBaseItem(video, handler.ids.Encode(KindView, ViewAllVideos), prefs, subs), true
	}
	return BaseItemDto{}, false
}

func (handler *Handler) handleItemDetail(w http.ResponseWriter, r *http.Request, rawID, token string) {
	kind, id, ok := handler.ids.Decode(rawID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	prefs := handler.loadDisplayPrefs(r.Context(), token, true, true)
	dto, found := handler.loadSingleItem(r.Context(), kind, id, prefs)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (handler *Handler) handleUserData(w http.ResponseWriter, r *http.Request, rawID string) {
	kind, id, ok := handler.ids.Decode(rawID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	prefs := handler.loadDisplayPrefs(r.Context(), "", false, false)
	dto, found := handler.loadSingleItem(r.Context(), kind, id, prefs)
	if !found || dto.UserData == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, dto.UserData)
}

func (handler *Handler) handleUpdateUserData(w http.ResponseWriter, r *http.Request, rawID string) {
	var payload struct {
		PlaybackPositionTicks *int64 `json:"PlaybackPositionTicks"`
		Played                *bool  `json:"Played"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&payload)

	if video, err := handler.resolveTargetVideo(r.Context(), rawID, ""); err == nil && video != nil {
		durationTicks := video.DurationSec * ticksPerSecond
		if payload.PlaybackPositionTicks != nil {
			handler.playback.SetResumePosition(video.LocationID, *payload.PlaybackPositionTicks, durationTicks)
		} else if payload.Played != nil && *payload.Played {
			handler.playback.SetResumePosition(video.LocationID, 0, durationTicks)
		}
	}
	handler.handleUserData(w, r, rawID)
}

func (handler *Handler) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, rawID, token string) {
	kind, id, ok := handler.ids.Decode(rawID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	prefs := handler.loadDisplayPrefs(r.Context(), token, true, true)
	dto, found := handler.loadSingleItem(r.Context(), kind, id, prefs)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	sources := dto.MediaSources
	if sources == nil {
		sources = []MediaSourceInfo{}
	}
	writeJSON(w, http.StatusOK, PlaybackInfoResponse{
		MediaSources:  sources,
		PlaySessionId: dto.Id,
	})
}

func (handler *Handler) handleAdditionalParts(w http.ResponseWriter, r *http.Request, rawID, token string) {
	kind, id, ok := handler.ids.Decode(rawID)
	if !ok || kind != KindJav {
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
		return
	}
	jav, err := handler.store.GetJav(r.Context(), id, nil)
	if err != nil || jav == nil || len(jav.Videos) <= 1 {
		writeJSON(w, http.StatusOK, ItemsResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0})
		return
	}
	sortedVideos := sortedVideosByFilename(jav.Videos)
	prefs := handler.loadDisplayPrefs(r.Context(), token, false, true)
	items := make([]BaseItemDto, 0, len(sortedVideos)-1)
	for i := 1; i < len(sortedVideos); i++ {
		vid := &sortedVideos[i]
		vid.Jav = jav
		var subs []ExternalSubtitle
		if fullPath, err := resolveSafePath(vid.Path, vid.DirectoryRef.Path); err == nil {
			subs = DiscoverSubtitles(r.Context(), vid, fullPath, prefs.dataDir, prefs.subtitleLangs, 2)
		}
		items = append(items, handler.videoToBaseItemWithPart(vid, db.JavLocationPartInfo{
			PartIndex: i + 1,
			PartCount: len(sortedVideos),
		}, rawID, prefs, subs))
	}
	writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: int64(len(items)), StartIndex: 0})
}

func (handler *Handler) handleSearchHints(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	term := strings.TrimSpace(getQueryCI(query, "SearchTerm"))
	limit := parseQueryInt(query, "Limit", 20)
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	includePeople := !strings.EqualFold(getQueryCI(query, "IncludePeople"), "false")
	includeMedia := !strings.EqualFold(getQueryCI(query, "IncludeMedia"), "false")
	includeTypes := splitCSV(getQueryCI(query, "IncludeItemTypes"))
	wantPeople := includePeople && includesAnyType(includeTypes, "Person")
	wantMovies := includeMedia && includesAnyType(includeTypes, "Movie", "Video")

	prefs := handler.loadDisplayPrefs(ctx, "", false, false)
	hints := make([]SearchHint, 0)

	var matchedIDs []int64
	var matchedIdols []db.VisibleIdolMatch
	if term != "" && (wantPeople || wantMovies) {
		matchedIDs, matchedIdols = handler.idolSearchIDs(ctx, term, false)
	}
	if wantPeople && term != "" {
		personCap := len(matchedIdols)
		if wantMovies {
			personCap = min(personCap, max(limit/3, 5))
		}
		personCap = min(personCap, limit)
		for i := 0; i < personCap; i++ {
			idol := matchedIdols[i]
			idolID := handler.ids.Encode(KindIdol, idol.ID)
			hints = append(hints, SearchHint{
				ItemId:          idolID,
				Id:              idolID,
				Name:            visibleIdolDisplayName(idol, prefs.preferZhIdol),
				PrimaryImageTag: fmt.Sprintf("a%d", idol.ID),
				Type:            "Person",
				IsFolder:        true,
			})
		}
	}

	if wantMovies && len(hints) < limit {
		remaining := limit - len(hints)
		parts, _, err := handler.store.SearchJavParts(ctx, nil, nil, term, "", "recent", remaining, 0, nil, nil, db.JavSearchFilters{
			StudioID:           -1,
			SearchMatchIdolIDs: matchedIDs,
		})
		if err == nil {
			for i := range parts {
				dto := handler.javPartToBaseItem(&parts[i], "", prefs, nil)
				var studios []string
				for _, st := range dto.Studios {
					studios = append(studios, st.Name)
				}
				hints = append(hints, SearchHint{
					ItemId:                  dto.Id,
					Id:                      dto.Id,
					Name:                    dto.Name,
					ProductionYear:          dto.ProductionYear,
					PrimaryImageTag:         dto.ImageTags["Primary"],
					ThumbImageTag:           dto.ImageTags["Thumb"],
					PrimaryImageAspectRatio: dto.PrimaryImageAspectRatio,
					Type:                    dto.Type,
					IsFolder:                false,
					RunTimeTicks:            dto.RunTimeTicks,
					MediaType:               dto.MediaType,
					Studios:                 studios,
				})
			}
		}
	}
	if wantMovies && len(hints) < limit {
		remaining := limit - len(hints)
		videos, err := handler.store.ListVideos(ctx, remaining, 0, nil, term, "recent", nil, nil)
		if err == nil {
			for i := range videos {
				if videos[i].Jav != nil {
					continue
				}
				dto := handler.videoToBaseItem(&videos[i], "", prefs, nil)
				hints = append(hints, SearchHint{
					ItemId:                  dto.Id,
					Id:                      dto.Id,
					Name:                    dto.Name,
					PrimaryImageTag:         dto.ImageTags["Primary"],
					ThumbImageTag:           dto.ImageTags["Thumb"],
					PrimaryImageAspectRatio: dto.PrimaryImageAspectRatio,
					Type:                    dto.Type,
					IsFolder:                false,
					RunTimeTicks:            dto.RunTimeTicks,
					MediaType:               dto.MediaType,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, SearchHintsResult{SearchHints: hints, TotalRecordCount: int64(len(hints))})
}

func (handler *Handler) handleGenres(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	prefs := handler.loadDisplayPrefs(ctx, "", false, false)
	tags, err := handler.store.ListJavTags(ctx, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	search := strings.ToLower(strings.TrimSpace(getQueryCI(r.URL.Query(), "SearchTerm")))
	items := make([]BaseItemDto, 0, len(tags))
	for _, tag := range tags {
		name := tag.Name
		if prefs.simplifyTags && tag.SimplifiedName != "" {
			name = tag.SimplifiedName
		}
		if search != "" && !strings.Contains(strings.ToLower(name), search) && !strings.Contains(strings.ToLower(tag.Name), search) {
			continue
		}
		id := handler.ids.Encode(KindTag, tag.ID)
		items = append(items, BaseItemDto{
			Name:              name,
			SortName:          name,
			ServerId:          handler.serverID,
			Id:                id,
			Type:              "Genre",
			IsFolder:          true,
			LocationType:      "FileSystem",
			ChildCount:        tag.Count,
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
		})
	}
	startIndex, limit := parsePaging(r.URL.Query(), defaultListLimit)
	total := int64(len(items))
	items = slicePage(items, startIndex, limit)
	writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: total, StartIndex: startIndex})
}

func (handler *Handler) handleStudios(w http.ResponseWriter, r *http.Request) {
	startIndex, limit := parsePaging(r.URL.Query(), defaultListLimit)
	search := strings.TrimSpace(getQueryCI(r.URL.Query(), "SearchTerm"))
	studios, total, err := handler.store.ListJavStudios(r.Context(), search, "", limit, startIndex, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	items := make([]BaseItemDto, 0, len(studios))
	for _, studio := range studios {
		id := handler.ids.Encode(KindStudio, studio.ID)
		items = append(items, BaseItemDto{
			Name:              studio.Name,
			SortName:          studio.Name,
			ServerId:          handler.serverID,
			Id:                id,
			Type:              "Studio",
			IsFolder:          true,
			LocationType:      "FileSystem",
			ChildCount:        studio.WorkCount,
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
		})
	}
	writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: total, StartIndex: startIndex})
}

func (handler *Handler) handlePersons(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	prefs := handler.loadDisplayPrefs(ctx, "", false, false)
	startIndex, limit := parsePaging(query, defaultListLimit)
	search := strings.TrimSpace(getQueryCI(query, "SearchTerm"))
	vrOnly := false
	if parentRaw := strings.TrimSpace(getQueryCI(query, "ParentId")); parentRaw != "" {
		if kind, id, ok := handler.ids.Decode(parentRaw); ok && kind == KindView && (id == ViewVRJav || id == ViewVRIdols) {
			vrOnly = true
		}
	}
	idols, err := handler.store.SearchVisibleJavIdols(ctx, search, vrOnly)
	if err != nil {
		logging.Error("jellyfin list persons: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	idols = handler.filterAndSortIdols(idols, query, prefs)
	total := int64(len(idols))
	idols = slicePage(idols, startIndex, limit)
	items := make([]BaseItemDto, 0, len(idols))
	for _, idol := range idols {
		name := visibleIdolDisplayName(idol, prefs.preferZhIdol)
		id := handler.ids.Encode(KindIdol, idol.ID)
		items = append(items, BaseItemDto{
			Name:               name,
			OriginalTitle:      idol.Name,
			SortName:           name,
			ServerId:           handler.serverID,
			Id:                 id,
			Type:               "Person",
			IsFolder:           true,
			LocationType:       "FileSystem",
			ChildCount:         idol.WorkCount,
			RecursiveItemCount: idol.WorkCount,
			ImageTags:          map[string]string{"Primary": fmt.Sprintf("a%d", idol.ID)},
			BackdropImageTags:  []string{},
		})
	}
	writeJSON(w, http.StatusOK, ItemsResult{Items: items, TotalRecordCount: total, StartIndex: startIndex})
}

func (handler *Handler) handlePersonByName(w http.ResponseWriter, r *http.Request, encodedName string) {
	name, err := url.PathUnescape(encodedName)
	if err != nil {
		name = encodedName
	}
	idol, err := handler.store.GetJavIdolByName(r.Context(), name)
	if err != nil || idol == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	prefs := handler.loadDisplayPrefs(r.Context(), "", true, false)
	dto, found := handler.loadSingleItem(r.Context(), KindIdol, idol.ID, prefs)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (handler *Handler) handlePersonImage(w http.ResponseWriter, r *http.Request, encodedName string) {
	name, err := url.PathUnescape(encodedName)
	if err != nil {
		name = encodedName
	}
	idol, err := handler.store.GetJavIdolByName(r.Context(), name)
	if err != nil || idol == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	handler.serveIdolAvatar(w, r, idol.ID)
}

func (handler *Handler) handleFilters(w http.ResponseWriter, r *http.Request) {
	prefs := handler.loadDisplayPrefs(r.Context(), "", false, false)
	tags, err := handler.store.ListJavTags(r.Context(), nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	genres := make([]string, 0, len(tags))
	for _, tag := range tags {
		name := tag.Name
		if prefs.simplifyTags && tag.SimplifiedName != "" {
			name = tag.SimplifiedName
		}
		if name != "" {
			genres = append(genres, name)
		}
	}
	writeJSON(w, http.StatusOK, FiltersResponse{
		Genres: genres,
		Tags:   genres,
		Years:  []int{},
	})
}

func (handler *Handler) handleItemCounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, javTotal, err := handler.store.SearchJavParts(ctx, nil, nil, "", "", "recent", 1, 0, nil, nil, db.JavSearchFilters{StudioID: -1})
	if err != nil {
		logging.Error("jellyfin count javs: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	videoTotal, err := handler.store.CountVideos(ctx, nil, "", nil)
	if err != nil {
		logging.Error("jellyfin count videos: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{
		"MovieCount":      javTotal,
		"SeriesCount":     0,
		"EpisodeCount":    0,
		"ArtistCount":     0,
		"ProgramCount":    0,
		"TrailerCount":    0,
		"SongCount":       0,
		"AlbumCount":      0,
		"MusicVideoCount": 0,
		"BoxSetCount":     0,
		"BookCount":       0,
		"ItemCount":       videoTotal,
	})
}

func includesAnyType(types []string, targets ...string) bool {
	if len(types) == 0 {
		return true
	}
	for _, itemType := range types {
		for _, target := range targets {
			if strings.EqualFold(itemType, target) {
				return true
			}
		}
	}
	return false
}

func (handler *Handler) handleItemImage(w http.ResponseWriter, r *http.Request, rawID, _ string) {
	kind, id, ok := handler.ids.Decode(rawID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	ctx := r.Context()
	switch kind {
	case KindJav:
		jav, err := handler.store.GetJav(ctx, id, nil)
		if err != nil || jav == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		handler.serveJavImage(w, r, jav)
	case KindLocation:
		video, err := handler.store.GetActiveVideoForLocationID(ctx, id)
		if err != nil || video == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		handler.serveVideoImage(w, r, video)
	case KindIdol, KindVRIdol:
		handler.serveIdolAvatar(w, r, id)
	case KindView, KindFavoriteGroup, KindPreset:
		handler.serveViewImage(w, r, kind, id)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{})
	}
}

func (handler *Handler) serveJavImage(w http.ResponseWriter, r *http.Request, jav *models.Jav) {
	appCfg := common.CurrentConfig()
	if appCfg != nil && jav.Code != "" {
		if path, ok := cover.FindPath(appCfg.JavCoverDir, jav.Code); ok {
			serveImageFile(w, r, path)
			return
		}
	}
	if len(jav.Videos) > 0 {
		handler.serveVideoImage(w, r, &jav.Videos[0])
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{})
}

func (handler *Handler) serveVideoImage(w http.ResponseWriter, r *http.Request, video *models.Video) {
	appCfg := common.CurrentConfig()
	if appCfg != nil && video.Jav != nil && video.Jav.Code != "" {
		if path, ok := cover.FindPath(appCfg.JavCoverDir, video.Jav.Code); ok {
			serveImageFile(w, r, path)
			return
		}
	}
	if appCfg != nil && video.ID > 0 {
		name := strings.TrimSpace(video.CoverScreenshotName)
		if isSafeScreenshotName(name) {
			dataDir := filepath.Dir(appCfg.DatabasePath)
			path := filepath.Join(dataDir, "video", strconv.FormatInt(video.ID, 10), "screenshot", name)
			if _, err := os.Stat(path); err == nil {
				serveImageFile(w, r, path)
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), imageWaitTimeout)
	defer cancel()
	if path, err := screenshot.GetThumbnail(ctx, video); err == nil {
		serveImageFile(w, r, path)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{})
}

func (handler *Handler) serveIdolAvatar(w http.ResponseWriter, r *http.Request, idolID int64) {
	appCfg := common.CurrentConfig()
	if appCfg != nil && strings.TrimSpace(appCfg.DatabasePath) != "" {
		avatarDir := filepath.Join(filepath.Dir(appCfg.DatabasePath), "avatars")
		if path, ok := enrichment.FindIdolAvatarPath(avatarDir, idolID); ok {
			serveImageFile(w, r, path)
			return
		}
	}
	if appCfg != nil && strings.TrimSpace(appCfg.JavCoverDir) != "" {
		if summary, err := handler.store.GetJavIdolSummary(r.Context(), idolID, nil); err == nil && summary != nil && summary.CoverCode != "" {
			if path, ok := cover.FindPath(appCfg.JavCoverDir, summary.CoverCode); ok {
				serveImageFile(w, r, path)
				return
			}
		}
	}
	if javs, _, err := handler.store.SearchJavWithPrefixFilters(r.Context(), []int64{idolID}, nil, "", "", "recent", 1, 0, nil, nil, db.JavSearchFilters{StudioID: -1}); err == nil && len(javs) > 0 {
		handler.serveJavImage(w, r, &javs[0])
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{})
}

func (handler *Handler) serveViewImage(w http.ResponseWriter, r *http.Request, kind byte, id int64) {
	ctx := r.Context()
	switch kind {
	case KindView:
		if id == ViewVRIdols || id == ViewAllIdols {
			idols, err := handler.store.SearchVisibleJavIdols(ctx, "", id == ViewVRIdols)
			if err == nil && len(idols) > 0 {
				handler.serveIdolAvatar(w, r, idols[0].ID)
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		if id == ViewVRVideos {
			videos, err := handler.store.ListVideos(ctx, 1, 0, nil, "", "recent", nil, nil, db.VideoFilter{HideJav: true, VROnly: true})
			if err == nil && len(videos) > 0 {
				handler.serveVideoImage(w, r, &videos[0])
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		if id == ViewAllVideos {
			videos, err := handler.store.ListVideos(ctx, 1, 0, nil, "", "recent", nil, nil)
			if err == nil && len(videos) > 0 {
				handler.serveVideoImage(w, r, &videos[0])
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		filters := db.JavSearchFilters{StudioID: -1}
		if id == ViewVRJav {
			filters.VROnly = true
		}
		javs, _, err := handler.store.SearchJavWithPrefixFilters(ctx, nil, nil, "", "", "recent", 1, 0, nil, nil, filters)
		if err == nil && len(javs) > 0 {
			handler.serveJavImage(w, r, &javs[0])
			return
		}
	case KindFavoriteGroup:
		javs, _, err := handler.store.SearchJavWithPrefixFilters(ctx, nil, nil, "", "", "recent", 1, 0, nil, nil, db.JavSearchFilters{StudioID: -1, FavoriteGroupID: id})
		if err == nil && len(javs) > 0 {
			handler.serveJavImage(w, r, &javs[0])
			return
		}
	case KindPreset:
		preset, err := handler.store.GetJavFilterPreset(ctx, id)
		if err == nil && preset != nil {
			idolIDs, tagIDs, search, prefix, filters := PresetToSearchFilters(preset.Filters)
			javs, _, err := handler.store.SearchJavWithPrefixFilters(ctx, idolIDs, tagIDs, search, prefix, "recent", 1, 0, nil, nil, filters)
			if err == nil && len(javs) > 0 {
				handler.serveJavImage(w, r, &javs[0])
				return
			}
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{})
}

func (handler *Handler) resolveTargetVideo(ctx context.Context, rawItemID, rawSourceID string) (*models.Video, error) {
	if strings.TrimSpace(rawSourceID) != "" {
		if kind, locID, ok := handler.ids.Decode(rawSourceID); ok && kind == KindLocation {
			return handler.store.GetActiveVideoForLocationID(ctx, locID)
		}
		return nil, nil
	}
	kind, id, ok := handler.ids.Decode(rawItemID)
	if !ok {
		return nil, nil
	}
	switch kind {
	case KindLocation:
		return handler.store.GetActiveVideoForLocationID(ctx, id)
	case KindJav:
		jav, err := handler.store.GetJav(ctx, id, nil)
		if err != nil || jav == nil || len(jav.Videos) == 0 {
			return nil, err
		}
		sortedVideos := sortedVideosByFilename(jav.Videos)
		video := sortedVideos[0]
		video.Jav = jav
		return &video, nil
	default:
		return nil, nil
	}
}

func (handler *Handler) handleVideoStream(w http.ResponseWriter, r *http.Request, rawItemID string) {
	sourceID := getQueryCI(r.URL.Query(), "MediaSourceId")
	video, err := handler.resolveTargetVideo(r.Context(), rawItemID, sourceID)
	if err != nil {
		logging.Error("jellyfin resolve stream target: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	if video == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	fullPath, err := resolveSafePath(video.Path, video.DirectoryRef.Path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	file, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]any{})
			return
		}
		logging.Error("jellyfin open video file: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		logging.Error("jellyfin disable stream write deadline: %v", err)
	}
	w.Header().Set("Content-Type", videoContentType(mediaContainer(video)))
	filename := video.Filename
	if filename == "" {
		filename = filepath.Base(fullPath)
	}
	http.ServeContent(w, r, filename, info.ModTime(), file)
}

func (handler *Handler) handleSubtitleStream(w http.ResponseWriter, r *http.Request, rawItemID, rawSourceID, rawIndex, format string) {
	idx, err := strconv.Atoi(rawIndex)
	if err != nil || idx < 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	video, err := handler.resolveTargetVideo(r.Context(), rawItemID, rawSourceID)
	if err != nil || video == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	fullPath, err := resolveSafePath(video.Path, video.DirectoryRef.Path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	prefs := handler.loadDisplayPrefs(r.Context(), "", false, false)
	subs := DiscoverSubtitles(r.Context(), video, fullPath, prefs.dataDir, prefs.subtitleLangs, 2)
	for _, sub := range subs {
		if sub.Index == idx {
			ServeSubtitle(w, r, sub, format, video.SubtitleSettings.OffsetMS)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{})
}

type playingReport struct {
	ItemId        string `json:"ItemId"`
	MediaSourceId string `json:"MediaSourceId"`
	PlaySessionId string `json:"PlaySessionId"`
	PositionTicks int64  `json:"PositionTicks"`
	IsPaused      bool   `json:"IsPaused"`
}

func (handler *Handler) playbackSessionKey(clientAuth ClientAuth, report playingReport) string {
	device := clientAuth.DeviceID
	if device == "" {
		device = "default"
	}
	if report.PlaySessionId != "" {
		return device + ":" + report.PlaySessionId
	}
	return device + ":" + report.ItemId + ":" + report.MediaSourceId
}

func (handler *Handler) resolvePlaybackIDs(ctx context.Context, report playingReport) (videoID, locationID, javID, durationTicks int64, ok bool) {
	video, err := handler.resolveTargetVideo(ctx, report.ItemId, report.MediaSourceId)
	if err != nil || video == nil {
		return 0, 0, 0, 0, false
	}
	if video.JavID != nil {
		javID = *video.JavID
	} else if video.Jav != nil {
		javID = video.Jav.ID
	}
	return video.ID, video.LocationID, javID, video.DurationSec * ticksPerSecond, true
}

func (handler *Handler) handlePlaying(w http.ResponseWriter, r *http.Request, clientAuth ClientAuth) {
	var report playingReport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&report); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if videoID, locID, javID, _, ok := handler.resolvePlaybackIDs(r.Context(), report); ok {
		handler.playback.Start(r.Context(), handler.playbackSessionKey(clientAuth, report), videoID, locID, javID, report.PositionTicks, report.IsPaused)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) handlePlayingProgress(w http.ResponseWriter, r *http.Request, clientAuth ClientAuth) {
	var report playingReport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&report); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if videoID, locID, javID, durationTicks, ok := handler.resolvePlaybackIDs(r.Context(), report); ok {
		handler.playback.Progress(r.Context(), handler.playbackSessionKey(clientAuth, report), videoID, locID, javID, report.PositionTicks, durationTicks, report.IsPaused)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) handlePlayingStopped(w http.ResponseWriter, r *http.Request, clientAuth ClientAuth) {
	var report playingReport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&report); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	videoID, locID, javID, durationTicks, _ := handler.resolvePlaybackIDs(r.Context(), report)
	handler.playback.Stop(r.Context(), handler.playbackSessionKey(clientAuth, report), videoID, locID, javID, report.PositionTicks, durationTicks)
	w.WriteHeader(http.StatusNoContent)
}

// Helpers

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func serveImageFile(w http.ResponseWriter, r *http.Request, path string) {
	file, err := os.Open(path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()))
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), file)
}

func resolveSafePath(rawPath, rawDirPath string) (string, error) {
	if strings.TrimSpace(rawPath) == "" || strings.TrimSpace(rawDirPath) == "" {
		return "", errors.New("path and dir_path are required")
	}
	dirPath := filepath.Clean(rawDirPath)
	if dirPath == "." || !filepath.IsAbs(dirPath) {
		return "", errors.New("invalid dir_path")
	}
	cleanPath := filepath.Clean(filepath.FromSlash(rawPath))
	if cleanPath == "." {
		return "", errors.New("invalid path")
	}
	fullPath := cleanPath
	if !filepath.IsAbs(cleanPath) {
		fullPath = filepath.Join(dirPath, cleanPath)
	}
	rel, err := filepath.Rel(dirPath, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes directory")
	}
	return fullPath, nil
}

func isSafeScreenshotName(name string) bool {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return false
	}
	if !strings.HasPrefix(name, "mpv_") {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

func splitPathSegments(raw string) []string {
	trimmed := strings.Trim(raw, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func matchPath(segments []string, want ...string) bool {
	if len(segments) != len(want) {
		return false
	}
	for i := range want {
		if segments[i] != want[i] {
			return false
		}
	}
	return true
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

func getQueryCI(query url.Values, key string) string {
	if value := query.Get(key); value != "" {
		return value
	}
	for queryKey, vals := range query {
		if strings.EqualFold(queryKey, key) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func parseQueryInt(query url.Values, key string, fallback int) int {
	raw := strings.TrimSpace(getQueryCI(query, key))
	if raw == "" {
		return fallback
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return val
}

func parsePaging(query url.Values, defaultLimit int) (int, int) {
	startIndex := max(parseQueryInt(query, "StartIndex", 0), 0)
	limit := parseQueryInt(query, "Limit", defaultLimit)
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	return startIndex, limit
}

func slicePage[T any](items []T, startIndex, limit int) []T {
	if startIndex >= len(items) {
		return []T{}
	}
	return items[startIndex:min(startIndex+limit, len(items))]
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func queryIncludesField(query url.Values, field string) bool {
	for _, item := range splitCSV(getQueryCI(query, "Fields")) {
		if strings.EqualFold(item, field) {
			return true
		}
	}
	return false
}

func parseYearsCSV(raw string) []int {
	var years []int
	for _, part := range splitCSV(raw) {
		if year, err := strconv.Atoi(part); err == nil && year > 0 {
			years = append(years, year)
		}
	}
	return years
}

type itemFilterFlags struct {
	favorite  bool
	played    bool
	unplayed  bool
	resumable bool
}

func (flags itemFilterFlags) any() bool {
	return flags.favorite || flags.played || flags.unplayed || flags.resumable
}

func parseFilterFlags(query url.Values) itemFilterFlags {
	var flags itemFilterFlags
	for _, token := range splitCSV(getQueryCI(query, "Filters")) {
		switch strings.ToLower(token) {
		case "isfavorite", "isfavoriteorlikes":
			flags.favorite = true
		case "isplayed":
			flags.played = true
		case "isunplayed":
			flags.unplayed = true
		case "isresumable":
			flags.resumable = true
		}
	}
	if strings.EqualFold(getQueryCI(query, "IsFavorite"), "true") {
		flags.favorite = true
	}
	if strings.EqualFold(getQueryCI(query, "IsPlayed"), "true") {
		flags.played = true
	} else if strings.EqualFold(getQueryCI(query, "IsPlayed"), "false") {
		flags.unplayed = true
	}
	return flags
}

func matchesPostFilter(dto BaseItemDto, years []int, flags itemFilterFlags) bool {
	if len(years) > 0 && !slices.Contains(years, dto.ProductionYear) {
		return false
	}
	if flags.any() && dto.UserData != nil {
		if flags.favorite && !dto.UserData.IsFavorite {
			return false
		}
		if flags.played && !dto.UserData.Played {
			return false
		}
		if flags.unplayed && dto.UserData.Played {
			return false
		}
		if flags.resumable && dto.UserData.PlaybackPositionTicks <= 0 {
			return false
		}
	}
	return true
}

func mapJavSort(sortBy, sortOrder string) string {
	asc := strings.EqualFold(strings.TrimSpace(sortOrder), "Ascending")
	first := ""
	if parts := splitCSV(sortBy); len(parts) > 0 {
		first = strings.ToLower(parts[0])
	}
	switch first {
	case "sortname", "name":
		if strings.EqualFold(strings.TrimSpace(sortOrder), "Descending") {
			return "code_desc"
		}
		return "code"
	case "premieredate", "productionyear":
		if asc {
			return "release_asc"
		}
		return "release"
	case "runtime":
		if asc {
			return "duration_asc"
		}
		return "duration"
	case "playcount", "dateplayed":
		if asc {
			return "watched_asc"
		}
		return "watched"
	case "communityrating":
		if asc {
			return "favorite_rating_asc"
		}
		return "favorite_rating"
	case "random":
		return "random"
	case "datecreated", "dateadded", "":
		if asc {
			return "recent_asc"
		}
		return "recent"
	default:
		return "recent"
	}
}

func mapVideoSort(sortBy, sortOrder string) string {
	asc := strings.EqualFold(strings.TrimSpace(sortOrder), "Ascending")
	first := ""
	if parts := splitCSV(sortBy); len(parts) > 0 {
		first = strings.ToLower(parts[0])
	}
	switch first {
	case "sortname", "name":
		if strings.EqualFold(strings.TrimSpace(sortOrder), "Descending") {
			return "filename_desc"
		}
		return "filename"
	case "runtime":
		if asc {
			return "duration_asc"
		}
		return "duration"
	case "playcount", "dateplayed":
		if asc {
			return "watched_asc"
		}
		return "watched"
	case "random":
		return "random"
	case "datecreated", "dateadded", "":
		if asc {
			return "recent_asc"
		}
		return "recent"
	default:
		return "recent"
	}
}

func requestClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
