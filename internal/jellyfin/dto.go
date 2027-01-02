package jellyfin

import (
	"cmp"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"javboss/internal/db"
	"javboss/internal/models"
	"javboss/internal/util"
)

const timeFormatISO = "2006-01-02T15:04:05.0000000Z"

type PublicSystemInfo struct {
	LocalAddress           string `json:"LocalAddress,omitempty"`
	ServerName             string `json:"ServerName"`
	Version                string `json:"Version"`
	ProductName            string `json:"ProductName"`
	OperatingSystem        string `json:"OperatingSystem"`
	Id                     string `json:"Id"`
	StartupWizardCompleted bool   `json:"StartupWizardCompleted"`
}

type SystemInfo struct {
	PublicSystemInfo
	OperatingSystemDisplayName string `json:"OperatingSystemDisplayName"`
	CanSelfRestart             bool   `json:"CanSelfRestart"`
	CanLaunchWebBrowser        bool   `json:"CanLaunchWebBrowser"`
	HasPendingRestart          bool   `json:"HasPendingRestart"`
	IsShuttingDown             bool   `json:"IsShuttingDown"`
	SupportsLibraryMonitor     bool   `json:"SupportsLibraryMonitor"`
	WebSocketPortNumber        int    `json:"WebSocketPortNumber"`
	HasUpdateAvailable         bool   `json:"HasUpdateAvailable"`
}

type UserConfiguration struct {
	PlayDefaultAudioTrack      bool     `json:"PlayDefaultAudioTrack"`
	SubtitleLanguagePreference string   `json:"SubtitleLanguagePreference"`
	DisplayMissingEpisodes     bool     `json:"DisplayMissingEpisodes"`
	GroupedFolders             []string `json:"GroupedFolders"`
	SubtitleMode               string   `json:"SubtitleMode"`
	DisplayCollectionsView     bool     `json:"DisplayCollectionsView"`
	EnableLocalPassword        bool     `json:"EnableLocalPassword"`
	OrderedViews               []string `json:"OrderedViews"`
	LatestItemsExcludes        []string `json:"LatestItemsExcludes"`
	MyMediaExcludes            []string `json:"MyMediaExcludes"`
	HidePlayedInLatest         bool     `json:"HidePlayedInLatest"`
	RememberAudioSelections    bool     `json:"RememberAudioSelections"`
	RememberSubtitleSelections bool     `json:"RememberSubtitleSelections"`
	EnableNextEpisodeAutoPlay  bool     `json:"EnableNextEpisodeAutoPlay"`
}

type UserPolicy struct {
	IsAdministrator                  bool     `json:"IsAdministrator"`
	IsHidden                         bool     `json:"IsHidden"`
	IsDisabled                       bool     `json:"IsDisabled"`
	EnableUserPreferenceAccess       bool     `json:"EnableUserPreferenceAccess"`
	EnableRemoteControlOfOtherUsers  bool     `json:"EnableRemoteControlOfOtherUsers"`
	EnableSharedDeviceControl        bool     `json:"EnableSharedDeviceControl"`
	EnableRemoteAccess               bool     `json:"EnableRemoteAccess"`
	EnableLiveTvManagement           bool     `json:"EnableLiveTvManagement"`
	EnableLiveTvAccess               bool     `json:"EnableLiveTvAccess"`
	EnableMediaPlayback              bool     `json:"EnableMediaPlayback"`
	EnableAudioPlaybackTranscoding   bool     `json:"EnableAudioPlaybackTranscoding"`
	EnableVideoPlaybackTranscoding   bool     `json:"EnableVideoPlaybackTranscoding"`
	EnablePlaybackRemuxing           bool     `json:"EnablePlaybackRemuxing"`
	EnableContentDeletion            bool     `json:"EnableContentDeletion"`
	EnableContentDownloading         bool     `json:"EnableContentDownloading"`
	EnableSyncTranscoding            bool     `json:"EnableSyncTranscoding"`
	EnableMediaConversion            bool     `json:"EnableMediaConversion"`
	EnableAllDevices                 bool     `json:"EnableAllDevices"`
	EnableAllChannels                bool     `json:"EnableAllChannels"`
	EnableAllFolders                 bool     `json:"EnableAllFolders"`
	EnabledFolders                   []string `json:"EnabledFolders"`
	InvalidLoginAttemptCount         int      `json:"InvalidLoginAttemptCount"`
	LoginAttemptsBeforeLockout       int      `json:"LoginAttemptsBeforeLockout"`
	MaxActiveSessions                int      `json:"MaxActiveSessions"`
	RemoteClientBitrateLimit         int      `json:"RemoteClientBitrateLimit"`
	AuthenticationProviderId         string   `json:"AuthenticationProviderId"`
	PasswordResetProviderId          string   `json:"PasswordResetProviderId"`
	SyncPlayAccess                   string   `json:"SyncPlayAccess"`
	ForceRemoteSourceTranscoding     bool     `json:"ForceRemoteSourceTranscoding"`
	EnableCollectionManagement       bool     `json:"EnableCollectionManagement"`
	EnableSubtitleManagement         bool     `json:"EnableSubtitleManagement"`
	EnableLyricManagement            bool     `json:"EnableLyricManagement"`
	EnablePublicSharing              bool     `json:"EnablePublicSharing"`
	BlockedTags                      []string `json:"BlockedTags"`
	AllowedTags                      []string `json:"AllowedTags"`
	EnableMediaDeletionFromFolders   []string `json:"EnableMediaDeletionFromFolders"`
	EnableContentDeletionFromFolders []string `json:"EnableContentDeletionFromFolders"`
}

type UserDto struct {
	Name                  string            `json:"Name"`
	ServerId              string            `json:"ServerId"`
	Id                    string            `json:"Id"`
	HasPassword           bool              `json:"HasPassword"`
	HasConfiguredPassword bool              `json:"HasConfiguredPassword"`
	HasConfiguredEasyPass bool              `json:"HasConfiguredEasyPassword"`
	EnableAutoLogin       bool              `json:"EnableAutoLogin"`
	Configuration         UserConfiguration `json:"Configuration"`
	Policy                UserPolicy        `json:"Policy"`
}

type SessionInfo struct {
	Id                    string   `json:"Id"`
	UserId                string   `json:"UserId"`
	UserName              string   `json:"UserName"`
	Client                string   `json:"Client"`
	DeviceId              string   `json:"DeviceId"`
	DeviceName            string   `json:"DeviceName"`
	ApplicationVersion    string   `json:"ApplicationVersion"`
	LastActivityDate      string   `json:"LastActivityDate"`
	IsActive              bool     `json:"IsActive"`
	SupportsRemoteControl bool     `json:"SupportsRemoteControl"`
	SupportsMediaControl  bool     `json:"SupportsMediaControl"`
	PlayableMediaTypes    []string `json:"PlayableMediaTypes"`
	SupportedCommands     []string `json:"SupportedCommands"`
}

type AuthenticationResult struct {
	User        UserDto     `json:"User"`
	SessionInfo SessionInfo `json:"SessionInfo"`
	AccessToken string      `json:"AccessToken"`
	ServerId    string      `json:"ServerId"`
}

type NameGuidPair struct {
	Name string `json:"Name"`
	Id   string `json:"Id"`
}

type BaseItemPerson struct {
	Name            string `json:"Name"`
	Id              string `json:"Id"`
	Role            string `json:"Role,omitempty"`
	Type            string `json:"Type"`
	PrimaryImageTag string `json:"PrimaryImageTag,omitempty"`
}

type UserItemDataDto struct {
	PlaybackPositionTicks int64  `json:"PlaybackPositionTicks"`
	PlayCount             int64  `json:"PlayCount"`
	IsFavorite            bool   `json:"IsFavorite"`
	Played                bool   `json:"Played"`
	Key                   string `json:"Key"`
	ItemId                string `json:"ItemId,omitempty"`
	LastPlayedDate        string `json:"LastPlayedDate,omitempty"`
}

type MediaStream struct {
	Codec                  string  `json:"Codec,omitempty"`
	Language               string  `json:"Language,omitempty"`
	Title                  string  `json:"Title,omitempty"`
	DisplayTitle           string  `json:"DisplayTitle,omitempty"`
	Type                   string  `json:"Type"`
	Index                  int     `json:"Index"`
	IsDefault              bool    `json:"IsDefault"`
	IsForced               bool    `json:"IsForced"`
	IsExternal             bool    `json:"IsExternal"`
	IsTextSubtitleStream   bool    `json:"IsTextSubtitleStream,omitempty"`
	SupportsExternalStream bool    `json:"SupportsExternalStream,omitempty"`
	DeliveryMethod         string  `json:"DeliveryMethod,omitempty"`
	DeliveryUrl            string  `json:"DeliveryUrl,omitempty"`
	Width                  int     `json:"Width,omitempty"`
	Height                 int     `json:"Height,omitempty"`
	AverageFrameRate       float64 `json:"AverageFrameRate,omitempty"`
	BitRate                int64   `json:"BitRate,omitempty"`
	Channels               int     `json:"Channels,omitempty"`
	SampleRate             int     `json:"SampleRate,omitempty"`
}

type MediaSourceInfo struct {
	Protocol                 string        `json:"Protocol"`
	Id                       string        `json:"Id"`
	Path                     string        `json:"Path"`
	Type                     string        `json:"Type"`
	Container                string        `json:"Container,omitempty"`
	Size                     int64         `json:"Size,omitempty"`
	Name                     string        `json:"Name"`
	IsRemote                 bool          `json:"IsRemote"`
	RunTimeTicks             int64         `json:"RunTimeTicks,omitempty"`
	Bitrate                  int64         `json:"Bitrate,omitempty"`
	ReadAtNativeFramerate    bool          `json:"ReadAtNativeFramerate"`
	IgnoreDts                bool          `json:"IgnoreDts"`
	IgnoreIndex              bool          `json:"IgnoreIndex"`
	GenPtsInput              bool          `json:"GenPtsInput"`
	SupportsTranscoding      bool          `json:"SupportsTranscoding"`
	SupportsDirectStream     bool          `json:"SupportsDirectStream"`
	SupportsDirectPlay       bool          `json:"SupportsDirectPlay"`
	IsInfiniteStream         bool          `json:"IsInfiniteStream"`
	RequiresOpening          bool          `json:"RequiresOpening"`
	RequiresClosing          bool          `json:"RequiresClosing"`
	RequiresLooping          bool          `json:"RequiresLooping"`
	SupportsProbing          bool          `json:"SupportsProbing"`
	VideoType                string        `json:"VideoType,omitempty"`
	DirectStreamUrl          string        `json:"DirectStreamUrl,omitempty"`
	MediaStreams             []MediaStream `json:"MediaStreams"`
	DefaultSubtitleStreamIdx *int          `json:"DefaultSubtitleStreamIndex,omitempty"`
}

type BaseItemDto struct {
	Name                    string            `json:"Name"`
	OriginalTitle           string            `json:"OriginalTitle,omitempty"`
	ServerId                string            `json:"ServerId"`
	Id                      string            `json:"Id"`
	Etag                    string            `json:"Etag,omitempty"`
	DateCreated             string            `json:"DateCreated,omitempty"`
	CanDelete               bool              `json:"CanDelete"`
	CanDownload             bool              `json:"CanDownload"`
	PlayAccess              string            `json:"PlayAccess,omitempty"`
	SortName                string            `json:"SortName,omitempty"`
	PremiereDate            string            `json:"PremiereDate,omitempty"`
	ProductionYear          int               `json:"ProductionYear,omitempty"`
	Overview                string            `json:"Overview,omitempty"`
	ParentId                string            `json:"ParentId,omitempty"`
	Path                    string            `json:"Path,omitempty"`
	CommunityRating         float64           `json:"CommunityRating,omitempty"`
	RunTimeTicks            int64             `json:"RunTimeTicks,omitempty"`
	IsFolder                bool              `json:"IsFolder"`
	Type                    string            `json:"Type"`
	CollectionType          string            `json:"CollectionType,omitempty"`
	MediaType               string            `json:"MediaType,omitempty"`
	VideoType               string            `json:"VideoType,omitempty"`
	LocationType            string            `json:"LocationType"`
	Width                   int               `json:"Width,omitempty"`
	Height                  int               `json:"Height,omitempty"`
	Container               string            `json:"Container,omitempty"`
	HasSubtitles            bool              `json:"HasSubtitles,omitempty"`
	PartCount               int               `json:"PartCount,omitempty"`
	ChildCount              int64             `json:"ChildCount,omitempty"`
	RecursiveItemCount      int64             `json:"RecursiveItemCount,omitempty"`
	PrimaryImageAspectRatio float64           `json:"PrimaryImageAspectRatio,omitempty"`
	ImageTags               map[string]string `json:"ImageTags"`
	BackdropImageTags       []string          `json:"BackdropImageTags"`
	Genres                  []string          `json:"Genres,omitempty"`
	GenreItems              []NameGuidPair    `json:"GenreItems,omitempty"`
	Tags                    []string          `json:"Tags,omitempty"`
	Studios                 []NameGuidPair    `json:"Studios,omitempty"`
	People                  []BaseItemPerson  `json:"People,omitempty"`
	ProviderIds             map[string]string `json:"ProviderIds,omitempty"`
	UserData                *UserItemDataDto  `json:"UserData,omitempty"`
	MediaSources            []MediaSourceInfo `json:"MediaSources,omitempty"`
}

type ItemsResult struct {
	Items            []BaseItemDto `json:"Items"`
	TotalRecordCount int64         `json:"TotalRecordCount"`
	StartIndex       int           `json:"StartIndex"`
}

type PlaybackInfoResponse struct {
	MediaSources  []MediaSourceInfo `json:"MediaSources"`
	PlaySessionId string            `json:"PlaySessionId"`
}

type SearchHint struct {
	ItemId                  string   `json:"ItemId"`
	Id                      string   `json:"Id"`
	Name                    string   `json:"Name"`
	ProductionYear          int      `json:"ProductionYear,omitempty"`
	PrimaryImageTag         string   `json:"PrimaryImageTag,omitempty"`
	ThumbImageTag           string   `json:"ThumbImageTag,omitempty"`
	PrimaryImageAspectRatio float64  `json:"PrimaryImageAspectRatio,omitempty"`
	Type                    string   `json:"Type"`
	IsFolder                bool     `json:"IsFolder"`
	RunTimeTicks            int64    `json:"RunTimeTicks,omitempty"`
	MediaType               string   `json:"MediaType,omitempty"`
	Studios                 []string `json:"Studios,omitempty"`
}

type SearchHintsResult struct {
	SearchHints      []SearchHint `json:"SearchHints"`
	TotalRecordCount int64        `json:"TotalRecordCount"`
}

type FiltersResponse struct {
	Genres []string `json:"Genres"`
	Tags   []string `json:"Tags"`
	Years  []int    `json:"Years"`
}

type RecommendationDto struct {
	Items              []BaseItemDto `json:"Items"`
	RecommendationType string        `json:"RecommendationType"`
	BaselineItemName   string        `json:"BaselineItemName,omitempty"`
	CategoryId         string        `json:"CategoryId,omitempty"`
}

type displayPreferences struct {
	preferZhTitle   bool
	preferZhIdol    bool
	simplifyTags    bool
	subtitleLangs   []string
	avatarDir       string
	dataDir         string
	includeDetail   bool
	includeMediaSrc bool
	token           string
}

// PresetToSearchFilters converts a saved JAV preset into db.SearchJavWithPrefixFilters arguments.
func PresetToSearchFilters(filters models.JavPresetFilters) (idolIDs, tagIDs []int64, search, prefix string, searchFilters db.JavSearchFilters) {
	// StudioID == -1 is JavBoss's sentinel for "no studio filter".
	searchFilters.StudioID = -1
	if filters.StudioID != nil {
		searchFilters.StudioID = *filters.StudioID
	}
	if filters.SeriesID != nil {
		searchFilters.SeriesID = *filters.SeriesID
		searchFilters.NoSeries = *filters.SeriesID == 0
	}
	if filters.FavoriteGroupID != nil {
		searchFilters.FavoriteGroupID = *filters.FavoriteGroupID
	}
	searchFilters.MovieType = filters.MovieType
	searchFilters.ActorCounts = append([]int64(nil), filters.ActorCounts...)
	searchFilters.FavoriteRatings = append([]float64(nil), filters.FavoriteRatings...)
	idolIDs = append([]int64(nil), filters.IdolIDs...)
	tagIDs = append([]int64(nil), filters.TagIDs...)
	search = strings.TrimSpace(filters.Search)
	prefix = strings.TrimSpace(filters.Prefix)
	return idolIDs, tagIDs, search, prefix, searchFilters
}

func javDisplayTitle(jav *models.Jav, preferZh bool) string {
	if jav == nil {
		return ""
	}
	code := strings.TrimSpace(jav.Code)
	title := strings.TrimSpace(jav.Title)
	if preferZh && strings.TrimSpace(jav.ZhTitle) != "" {
		title = strings.TrimSpace(jav.ZhTitle)
	}
	if code == "" {
		return title
	}
	if title == "" {
		return code
	}
	return code + " " + title
}

func idolDisplayName(idol models.JavIdol, preferChinese bool) string {
	if preferChinese && strings.TrimSpace(idol.ChineseName) != "" {
		return strings.TrimSpace(idol.ChineseName)
	}
	return strings.TrimSpace(idol.Name)
}

func tagDisplayName(tag models.JavTag, showSimplified bool) string {
	if showSimplified && !tag.IsUser {
		return util.SimplifyChineseName(tag.Name)
	}
	return tag.Name
}

func mediaContainer(video *models.Video) string {
	if video != nil {
		if container := strings.ToLower(strings.TrimSpace(video.MediaInfo.Container)); container != "" {
			return container
		}
		if ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(video.Filename), ".")); ext != "" {
			return ext
		}
		if ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(video.Path), ".")); ext != "" {
			return ext
		}
	}
	return "mp4"
}

func videoContentType(container string) string {
	switch strings.ToLower(strings.TrimSpace(container)) {
	case "mp4", "m4v":
		return "video/mp4"
	case "mkv", "matroska":
		return "video/x-matroska"
	case "webm":
		return "video/webm"
	case "mov", "qt":
		return "video/quicktime"
	case "avi":
		return "video/x-msvideo"
	case "ts", "m2ts":
		return "video/mp2t"
	case "wmv":
		return "video/x-ms-wmv"
	case "ogg", "ogv":
		return "video/ogg"
	default:
		return "application/octet-stream"
	}
}

func buildStreamURL(itemID, sourceID, token string) string {
	query := url.Values{}
	query.Set("static", "true")
	if sourceID != "" {
		query.Set("MediaSourceId", sourceID)
	}
	if token != "" {
		query.Set("api_key", token)
	}
	return "/Videos/" + itemID + "/stream?" + query.Encode()
}

func buildSubtitleURL(itemID, sourceID string, index int, codec, token string) string {
	if codec == "" {
		codec = "srt"
	}
	path := fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/Stream.%s", itemID, sourceID, index, codec)
	if token != "" {
		return path + "?api_key=" + url.QueryEscape(token)
	}
	return path
}

func buildMediaSource(codec *IDCodec, itemID string, video *models.Video, subs []ExternalSubtitle, token string) MediaSourceInfo {
	sourceID := codec.Encode(KindLocation, video.LocationID)
	container := mediaContainer(video)
	displayName := video.Filename
	if displayName == "" {
		displayName = filepath.Base(video.Path)
	}
	// Always keep the real filename in Path/Name so SKYBOX VR auto-detects VR180/360/SBS/Fisheye.
	streams := make([]MediaStream, 0, 2+len(subs))
	videoStream := MediaStream{
		Type:             "Video",
		Index:            0,
		Codec:            video.MediaInfo.VideoCodec,
		Width:            video.MediaInfo.Width,
		Height:           video.MediaInfo.Height,
		AverageFrameRate: video.MediaInfo.FPS,
		BitRate:          video.MediaInfo.VideoBitRate,
		IsDefault:        true,
	}
	if videoStream.Width > 0 && videoStream.Height > 0 {
		videoStream.DisplayTitle = fmt.Sprintf("%dx%d %s", videoStream.Width, videoStream.Height, strings.ToUpper(videoStream.Codec))
	}
	streams = append(streams, videoStream)

	if video.MediaInfo.AudioCodec != "" || video.MediaInfo.Channels > 0 {
		streams = append(streams, MediaStream{
			Type:         "Audio",
			Index:        1,
			Codec:        video.MediaInfo.AudioCodec,
			Channels:     video.MediaInfo.Channels,
			SampleRate:   video.MediaInfo.SampleRate,
			BitRate:      video.MediaInfo.AudioBitRate,
			IsDefault:    true,
			DisplayTitle: strings.ToUpper(video.MediaInfo.AudioCodec),
		})
	}

	var defaultSubIdx *int
	for _, sub := range subs {
		idx := sub.Index
		if sub.Default && defaultSubIdx == nil {
			defaultSubIdx = &idx
		}
		streams = append(streams, MediaStream{
			Codec:                  sub.Codec,
			Language:               sub.Language,
			Title:                  sub.Title,
			DisplayTitle:           sub.Title,
			Type:                   "Subtitle",
			Index:                  idx,
			IsDefault:              sub.Default,
			IsExternal:             true,
			IsTextSubtitleStream:   true,
			SupportsExternalStream: true,
			DeliveryMethod:         "External",
			DeliveryUrl:            buildSubtitleURL(itemID, sourceID, idx, sub.Codec, token),
		})
	}

	bitrate := video.MediaInfo.FormatBitRate
	if bitrate == 0 && video.DurationSec > 0 && video.Size > 0 {
		bitrate = (video.Size * 8) / video.DurationSec
	}
	return MediaSourceInfo{
		Protocol:                 "File",
		Id:                       sourceID,
		Path:                     displayName,
		Type:                     "Default",
		Container:                container,
		Size:                     video.Size,
		Name:                     displayName,
		SupportsTranscoding:      false,
		SupportsDirectStream:     true,
		SupportsDirectPlay:       true,
		RequiresOpening:          false,
		RequiresClosing:          false,
		SupportsProbing:          true,
		VideoType:                "VideoFile",
		RunTimeTicks:             video.DurationSec * ticksPerSecond,
		Bitrate:                  bitrate,
		DirectStreamUrl:          buildStreamURL(itemID, sourceID, token),
		MediaStreams:             streams,
		DefaultSubtitleStreamIdx: defaultSubIdx,
	}
}

func asciiLower(text string) string {
	buf := []byte(text)
	changed := false
	for i, ch := range buf {
		if ch >= 'A' && ch <= 'Z' {
			buf[i] = ch + ('a' - 'A')
			changed = true
		}
	}
	if !changed {
		return text
	}
	return string(buf)
}

func sortedVideosByFilename(videos []models.Video) []models.Video {
	if len(videos) <= 1 {
		return videos
	}
	sorted := slices.Clone(videos)
	slices.SortFunc(sorted, func(left, right models.Video) int {
		if order := cmp.Compare(asciiLower(left.Filename), asciiLower(right.Filename)); order != 0 {
			return order
		}
		return cmp.Compare(left.LocationID, right.LocationID)
	})
	return sorted
}

func javVideoPartPosition(videos []models.Video, locationID int64) (partIndex, partCount int) {
	sorted := sortedVideosByFilename(videos)
	partCount = len(sorted)
	for i := range sorted {
		if sorted[i].LocationID == locationID {
			return i + 1, partCount
		}
	}
	return 0, partCount
}

func javPartDisplayTitle(jav *models.Jav, partIndex, partCount int, preferZh bool) string {
	if jav == nil {
		return ""
	}
	if partCount <= 1 || partIndex <= 0 {
		return javDisplayTitle(jav, preferZh)
	}
	code := strings.TrimSpace(jav.Code)
	title := strings.TrimSpace(jav.Title)
	if preferZh && strings.TrimSpace(jav.ZhTitle) != "" {
		title = strings.TrimSpace(jav.ZhTitle)
	}
	badge := fmt.Sprintf("[%d/%d]", partIndex, partCount)
	switch {
	case code != "" && title != "":
		return code + " " + badge + " " + title
	case code != "":
		return code + " " + badge
	case title != "":
		return badge + " " + title
	default:
		return badge
	}
}

func (handler *Handler) javPartOverview(jav *models.Jav, video *models.Video, partIndex, partCount int, preferZh bool) string {
	var overviewParts []string
	if jav.Code != "" {
		overviewParts = append(overviewParts, "番号: "+jav.Code)
	}
	if partCount > 1 && partIndex > 0 {
		overviewParts = append(overviewParts, fmt.Sprintf("分集: %d/%d", partIndex, partCount))
	}
	if jav.Series != nil {
		seriesName := strings.TrimSpace(jav.Series.Name)
		if preferZh && strings.TrimSpace(jav.Series.ZhName) != "" {
			seriesName = strings.TrimSpace(jav.Series.ZhName)
		}
		if seriesName != "" {
			overviewParts = append(overviewParts, "系列: "+seriesName)
		}
	}
	if partCount > 1 && video != nil {
		filename := strings.TrimSpace(video.Filename)
		if filename == "" {
			filename = filepath.Base(video.Path)
		}
		if filename != "" {
			overviewParts = append(overviewParts, "文件: "+filename)
		}
	}
	return strings.Join(overviewParts, " | ")
}

func (handler *Handler) javPartToBaseItem(part *db.JavPart, parentID string, prefs displayPreferences, subs []ExternalSubtitle) BaseItemDto {
	var itemID string
	if part.PartCount > 1 {
		itemID = handler.ids.Encode(KindLocation, part.Video.LocationID)
	} else {
		itemID = handler.ids.Encode(KindJav, part.Jav.ID)
	}
	return handler.javPartToBaseItemWithID(part, itemID, parentID, prefs, subs)
}

func (handler *Handler) javPartToBaseItemWithID(part *db.JavPart, itemID, parentID string, prefs displayPreferences, subs []ExternalSubtitle) BaseItemDto {
	jav := &part.Jav
	video := &part.Video
	filename := strings.TrimSpace(video.Filename)
	if filename == "" {
		filename = filepath.Base(video.Path)
	}
	title := javPartDisplayTitle(jav, part.PartIndex, part.PartCount, prefs.preferZhTitle)
	if title == "" {
		title = filename
	}
	origTitle := strings.TrimSpace(jav.Title)
	if origTitle == "" {
		origTitle = strings.TrimSpace(jav.Code)
	}
	sortName := strings.TrimSpace(jav.Code)
	if part.PartCount > 1 && part.PartIndex > 0 {
		sortName = fmt.Sprintf("%s-%02d", sortName, part.PartIndex)
	}
	imageTag := fmt.Sprintf("j%d", jav.UpdatedAt.Unix())
	if jav.UpdatedAt.IsZero() {
		imageTag = strings.ToLower(strings.TrimSpace(jav.Code))
	}

	var runtimeTicks int64
	if video.DurationSec > 0 {
		runtimeTicks = video.DurationSec * ticksPerSecond
	} else if jav.DurationMin > 0 {
		runtimeTicks = int64(jav.DurationMin) * 60 * ticksPerSecond
	}

	dto := BaseItemDto{
		Name:                    title,
		OriginalTitle:           origTitle,
		SortName:                sortName,
		ServerId:                handler.serverID,
		Id:                      itemID,
		Etag:                    imageTag,
		ParentId:                parentID,
		Path:                    video.Filename,
		CanDelete:               false,
		CanDownload:             true,
		PlayAccess:              "Full",
		IsFolder:                false,
		Type:                    "Movie",
		MediaType:               "Video",
		VideoType:               "VideoFile",
		LocationType:            "FileSystem",
		RunTimeTicks:            runtimeTicks,
		Width:                   video.MediaInfo.Width,
		Height:                  video.MediaInfo.Height,
		Container:               mediaContainer(video),
		PrimaryImageAspectRatio: 1.49,
		ImageTags: map[string]string{
			"Primary": imageTag,
			"Thumb":   imageTag,
		},
		BackdropImageTags: []string{imageTag},
	}

	if !jav.CreatedAt.IsZero() {
		dto.DateCreated = jav.CreatedAt.UTC().Format(timeFormatISO)
	}
	if jav.ReleaseUnix > 0 {
		release := time.Unix(jav.ReleaseUnix, 0).UTC()
		dto.PremiereDate = release.Format(timeFormatISO)
		dto.ProductionYear = release.Year()
	}
	if jav.FavoriteRating > 0 {
		dto.CommunityRating = jav.FavoriteRating * 2
	}
	if jav.Code != "" {
		dto.ProviderIds = map[string]string{"JavBossCode": jav.Code}
	}
	if jav.Studio != nil && strings.TrimSpace(jav.Studio.Name) != "" {
		dto.Studios = []NameGuidPair{{
			Name: jav.Studio.Name,
			Id:   handler.ids.Encode(KindStudio, jav.Studio.ID),
		}}
	}
	dto.Overview = handler.javPartOverview(jav, video, part.PartIndex, part.PartCount, prefs.preferZhTitle)

	for _, tag := range jav.Tags {
		name := tagDisplayName(tag, prefs.simplifyTags)
		if name == "" {
			continue
		}
		dto.Genres = append(dto.Genres, name)
		dto.Tags = append(dto.Tags, name)
		dto.GenreItems = append(dto.GenreItems, NameGuidPair{
			Name: name,
			Id:   handler.ids.Encode(KindTag, tag.ID),
		})
	}

	for _, idol := range jav.Idols {
		name := idolDisplayName(idol, prefs.preferZhIdol)
		if name == "" {
			continue
		}
		person := BaseItemPerson{
			Name:            name,
			Id:              handler.ids.Encode(KindIdol, idol.ID),
			Type:            "Actor",
			PrimaryImageTag: fmt.Sprintf("a%d", idol.ID),
		}
		dto.People = append(dto.People, person)
	}

	played := video.WatchedMS > 0 || video.PlayCount > 0
	if part.PartCount <= 1 {
		played = jav.WatchedMS > 0 || played
	}
	dto.UserData = &UserItemDataDto{
		PlaybackPositionTicks: handler.playback.ResumePosition(video.LocationID),
		PlayCount:             video.PlayCount,
		IsFavorite:            jav.FavoriteCount > 0,
		Played:                played,
		Key:                   itemID,
		ItemId:                itemID,
	}

	if prefs.includeMediaSrc {
		if len(subs) > 0 {
			dto.HasSubtitles = true
		}
		dto.MediaSources = []MediaSourceInfo{buildMediaSource(handler.ids, itemID, video, subs, prefs.token)}
	}
	return dto
}

func (handler *Handler) javToBaseItem(jav *models.Jav, parentID string, prefs displayPreferences, subsByLoc map[int64][]ExternalSubtitle) BaseItemDto {
	sortedVideos := sortedVideosByFilename(jav.Videos)
	itemID := handler.ids.Encode(KindJav, jav.ID)
	title := javDisplayTitle(jav, prefs.preferZhTitle)
	origTitle := strings.TrimSpace(jav.Title)
	if origTitle == "" {
		origTitle = strings.TrimSpace(jav.Code)
	}
	imageTag := fmt.Sprintf("j%d", jav.UpdatedAt.Unix())
	if jav.UpdatedAt.IsZero() {
		imageTag = strings.ToLower(strings.TrimSpace(jav.Code))
	}

	var primaryVideo *models.Video
	var totalPlayCount int64
	for i := range sortedVideos {
		totalPlayCount += sortedVideos[i].PlayCount
		if primaryVideo == nil {
			primaryVideo = &sortedVideos[i]
		}
	}

	var runtimeTicks int64
	if primaryVideo != nil && primaryVideo.DurationSec > 0 {
		runtimeTicks = primaryVideo.DurationSec * ticksPerSecond
	} else if jav.DurationMin > 0 {
		runtimeTicks = int64(jav.DurationMin) * 60 * ticksPerSecond
	}

	dto := BaseItemDto{
		Name:                    title,
		OriginalTitle:           origTitle,
		SortName:                strings.TrimSpace(jav.Code),
		ServerId:                handler.serverID,
		Id:                      itemID,
		Etag:                    imageTag,
		ParentId:                parentID,
		CanDelete:               false,
		CanDownload:             true,
		PlayAccess:              "Full",
		IsFolder:                false,
		Type:                    "Movie",
		MediaType:               "Video",
		VideoType:               "VideoFile",
		LocationType:            "FileSystem",
		RunTimeTicks:            runtimeTicks,
		PrimaryImageAspectRatio: 1.49,
		ImageTags: map[string]string{
			"Primary": imageTag,
			"Thumb":   imageTag,
		},
		BackdropImageTags: []string{imageTag},
	}
	if len(sortedVideos) > 1 {
		dto.PartCount = len(sortedVideos)
	}

	if !jav.CreatedAt.IsZero() {
		dto.DateCreated = jav.CreatedAt.UTC().Format(timeFormatISO)
	}
	if jav.ReleaseUnix > 0 {
		release := time.Unix(jav.ReleaseUnix, 0).UTC()
		dto.PremiereDate = release.Format(timeFormatISO)
		dto.ProductionYear = release.Year()
	}
	if jav.FavoriteRating > 0 {
		dto.CommunityRating = jav.FavoriteRating * 2
	}
	if jav.Code != "" {
		dto.ProviderIds = map[string]string{"JavBossCode": jav.Code}
	}
	if jav.Studio != nil && strings.TrimSpace(jav.Studio.Name) != "" {
		dto.Studios = []NameGuidPair{{
			Name: jav.Studio.Name,
			Id:   handler.ids.Encode(KindStudio, jav.Studio.ID),
		}}
	}
	dto.Overview = handler.javPartOverview(jav, nil, 0, 0, prefs.preferZhTitle)

	for _, tag := range jav.Tags {
		name := tagDisplayName(tag, prefs.simplifyTags)
		if name == "" {
			continue
		}
		dto.Genres = append(dto.Genres, name)
		dto.Tags = append(dto.Tags, name)
		dto.GenreItems = append(dto.GenreItems, NameGuidPair{
			Name: name,
			Id:   handler.ids.Encode(KindTag, tag.ID),
		})
	}

	for _, idol := range jav.Idols {
		name := idolDisplayName(idol, prefs.preferZhIdol)
		if name == "" {
			continue
		}
		person := BaseItemPerson{
			Name:            name,
			Id:              handler.ids.Encode(KindIdol, idol.ID),
			Type:            "Actor",
			PrimaryImageTag: fmt.Sprintf("a%d", idol.ID),
		}
		dto.People = append(dto.People, person)
	}

	var resumeTicks int64
	if primaryVideo != nil {
		dto.Path = primaryVideo.Filename
		dto.Width = primaryVideo.MediaInfo.Width
		dto.Height = primaryVideo.MediaInfo.Height
		dto.Container = mediaContainer(primaryVideo)
		resumeTicks = handler.playback.ResumePosition(primaryVideo.LocationID)
	}

	dto.UserData = &UserItemDataDto{
		PlaybackPositionTicks: resumeTicks,
		PlayCount:             totalPlayCount,
		IsFavorite:            jav.FavoriteCount > 0,
		Played:                jav.WatchedMS > 0 || totalPlayCount > 0,
		Key:                   itemID,
		ItemId:                itemID,
	}

	if prefs.includeMediaSrc && len(sortedVideos) > 0 {
		sources := make([]MediaSourceInfo, 0, len(sortedVideos))
		for i := range sortedVideos {
			vid := &sortedVideos[i]
			subs := subsByLoc[vid.LocationID]
			if len(subs) > 0 {
				dto.HasSubtitles = true
			}
			sources = append(sources, buildMediaSource(handler.ids, itemID, vid, subs, prefs.token))
		}
		dto.MediaSources = sources
	}
	return dto
}

func (handler *Handler) videoToBaseItem(video *models.Video, parentID string, prefs displayPreferences, subs []ExternalSubtitle) BaseItemDto {
	return handler.videoToBaseItemWithPart(video, db.JavLocationPartInfo{}, parentID, prefs, subs)
}

func (handler *Handler) videoToBaseItemWithPart(video *models.Video, partInfo db.JavLocationPartInfo, parentID string, prefs displayPreferences, subs []ExternalSubtitle) BaseItemDto {
	itemID := handler.ids.Encode(KindLocation, video.LocationID)
	name := strings.TrimSpace(video.Filename)
	if name == "" {
		name = filepath.Base(video.Path)
	}
	origTitle := name
	aspectRatio := 1.7778
	if video.MediaInfo.Width > 0 && video.MediaInfo.Height > 0 {
		aspectRatio = float64(video.MediaInfo.Width) / float64(video.MediaInfo.Height)
	}
	imageTag := fmt.Sprintf("v%d", video.UpdatedAt.Unix())
	if video.UpdatedAt.IsZero() {
		imageTag = fmt.Sprintf("l%d", video.LocationID)
	}

	dto := BaseItemDto{
		Name:                    name,
		OriginalTitle:           origTitle,
		SortName:                name,
		ServerId:                handler.serverID,
		Id:                      itemID,
		Etag:                    imageTag,
		ParentId:                parentID,
		Path:                    name,
		CanDelete:               false,
		CanDownload:             true,
		PlayAccess:              "Full",
		IsFolder:                false,
		Type:                    "Movie",
		MediaType:               "Video",
		VideoType:               "VideoFile",
		LocationType:            "FileSystem",
		RunTimeTicks:            video.DurationSec * ticksPerSecond,
		Width:                   video.MediaInfo.Width,
		Height:                  video.MediaInfo.Height,
		Container:               mediaContainer(video),
		PrimaryImageAspectRatio: aspectRatio,
		ImageTags: map[string]string{
			"Primary": imageTag,
			"Thumb":   imageTag,
		},
		BackdropImageTags: []string{imageTag},
	}

	if !video.CreatedAt.IsZero() {
		dto.DateCreated = video.CreatedAt.UTC().Format(timeFormatISO)
	}

	isFavorite := false
	if video.Jav != nil {
		if title := javPartDisplayTitle(video.Jav, partInfo.PartIndex, partInfo.PartCount, prefs.preferZhTitle); title != "" {
			dto.Name = title
		}
		if partInfo.PartCount > 1 && partInfo.PartIndex > 0 {
			dto.SortName = fmt.Sprintf("%s-%02d", strings.TrimSpace(video.Jav.Code), partInfo.PartIndex)
			dto.Overview = handler.javPartOverview(video.Jav, video, partInfo.PartIndex, partInfo.PartCount, prefs.preferZhTitle)
		}
		if strings.TrimSpace(video.Jav.Title) != "" {
			dto.OriginalTitle = strings.TrimSpace(video.Jav.Title)
		}
		if video.Jav.ReleaseUnix > 0 {
			release := time.Unix(video.Jav.ReleaseUnix, 0).UTC()
			dto.PremiereDate = release.Format(timeFormatISO)
			dto.ProductionYear = release.Year()
		}
		if video.Jav.FavoriteRating > 0 {
			dto.CommunityRating = video.Jav.FavoriteRating * 2
		}
		isFavorite = video.Jav.FavoriteCount > 0
		if video.Jav.Studio != nil && strings.TrimSpace(video.Jav.Studio.Name) != "" {
			dto.Studios = []NameGuidPair{{
				Name: video.Jav.Studio.Name,
				Id:   handler.ids.Encode(KindStudio, video.Jav.Studio.ID),
			}}
		}
		for _, tag := range video.Jav.Tags {
			tagName := tagDisplayName(tag, prefs.simplifyTags)
			if tagName == "" {
				continue
			}
			dto.Genres = append(dto.Genres, tagName)
			dto.Tags = append(dto.Tags, tagName)
			dto.GenreItems = append(dto.GenreItems, NameGuidPair{
				Name: tagName,
				Id:   handler.ids.Encode(KindTag, tag.ID),
			})
		}
		for _, idol := range video.Jav.Idols {
			idolName := idolDisplayName(idol, prefs.preferZhIdol)
			if idolName == "" {
				continue
			}
			person := BaseItemPerson{
				Name:            idolName,
				Id:              handler.ids.Encode(KindIdol, idol.ID),
				Type:            "Actor",
				PrimaryImageTag: fmt.Sprintf("a%d", idol.ID),
			}
			dto.People = append(dto.People, person)
		}
		dto.PrimaryImageAspectRatio = 1.49
	} else {
		for _, tag := range video.Tags {
			if tag.Name != "" {
				dto.Tags = append(dto.Tags, tag.Name)
				dto.Genres = append(dto.Genres, tag.Name)
			}
		}
	}

	dto.UserData = &UserItemDataDto{
		PlaybackPositionTicks: handler.playback.ResumePosition(video.LocationID),
		PlayCount:             video.PlayCount,
		IsFavorite:            isFavorite,
		Played:                video.WatchedMS > 0 || video.PlayCount > 0,
		Key:                   itemID,
		ItemId:                itemID,
	}

	if prefs.includeMediaSrc {
		if len(subs) > 0 {
			dto.HasSubtitles = true
		}
		dto.MediaSources = []MediaSourceInfo{buildMediaSource(handler.ids, itemID, video, subs, prefs.token)}
	}
	return dto
}
