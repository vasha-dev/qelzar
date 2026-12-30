package jellyfin

import "github.com/vasha-dev/qelzar/internal/store"

// The official clients' administration screens expect these settings to exist.
// qelzar does not act on them; its own settings live in its own UI.

func libraryOptions(l *store.Library) M {
	infos := []M{}
	for _, p := range l.Paths {
		infos = append(infos, M{"Path": p})
	}
	m := M{"Enabled": true, "PathInfos": infos, "EnableInternetProviders": true, "TypeOptions": []M{}, "SeasonZeroDisplayName": "Specials",
		"EnableAutomaticSeriesGrouping": true, "SaveSubtitlesWithMedia": true, "AutomaticRefreshIntervalDays": 0, "AllowEmbeddedSubtitles": "AllowAll"}
	for _, k := range []string{"EnablePhotos", "EnableRealtimeMonitor", "EnableLUFSScan", "EnableChapterImageExtraction", "ExtractChapterImagesDuringLibraryScan",
		"EnableTrickplayImageExtraction", "ExtractTrickplayImagesDuringLibraryScan", "SaveLocalMetadata", "EnableEmbeddedTitles", "EnableEmbeddedExtrasTitles",
		"EnableEmbeddedEpisodeInfos", "SkipSubtitlesIfEmbeddedSubtitlesPresent", "SkipSubtitlesIfAudioTrackMatches", "RequirePerfectSubtitleMatch",
		"SaveLyricsWithMedia", "SaveTrickplayWithMedia", "PreferNonstandardArtistsTag", "UseCustomTagDelimiters", "AutomaticallyAddToCollection"} {
		m[k] = false
	}
	for _, k := range []string{"DisabledLocalMetadataReaders", "DisabledSubtitleFetchers", "SubtitleFetcherOrder", "DisabledMediaSegmentProviders",
		"MediaSegmentProviderOrder", "DisabledLyricFetchers", "LyricFetcherOrder", "CustomTagDelimiters", "DelimiterWhitelist"} {
		m[k] = []string{}
	}
	return m
}

func (s *Server) configuration() M {
	return M{"ServerName": s.Name(), "UICulture": "en-US", "PreferredMetadataLanguage": "en", "MetadataCountryCode": "US", "MetadataPath": "",
		"MinResumePct": minResumePct, "MaxResumePct": maxResumePct, "MinResumeDurationSeconds": minResumeSeconds, "MinAudiobookResume": 5, "MaxAudiobookResume": 5,
		"QuickConnectAvailable": true, "IsStartupWizardCompleted": s.SetupDone(), "EnableMetrics": false, "EnableFolderView": false, "IsPortAuthorized": true,
		"EnableNormalizedItemByNameIds": true, "EnableCaseSensitiveItemIds": true, "DisableLiveTvChannelUserDataName": true, "SkipDeserializationForBasicTypes": true,
		"SaveMetadataHidden": false, "EnableGroupingMoviesIntoCollections": false, "EnableGroupingShowsIntoCollections": false, "DisplaySpecialsWithinSeasons": true,
		"EnableExternalContentInSuggestions": false, "EnableSlowResponseWarning": false, "SlowResponseThresholdMs": 500, "EnableLegacyAuthorization": true,
		"AllowClientLogUpload": false, "RemoteClientBitrateLimit": 0, "InactiveSessionThreshold": 0, "LibraryMonitorDelay": 60, "LibraryUpdateDuration": 30,
		"CacheSize": 1800, "ImageSavingConvention": "Legacy", "ImageExtractionTimeoutMs": 0, "ActivityLogRetentionDays": 30, "LogFileRetentionDays": 3,
		"LibraryScanFanoutConcurrency": 0, "LibraryMetadataRefreshConcurrency": 0, "DummyChapterDuration": 0, "ChapterImageResolution": "MatchSource",
		"ParallelImageEncodingLimit": 0, "PluginRepositories": []M{}, "CastReceiverApplications": castApps, "MetadataOptions": []M{}, "ContentTypes": []M{},
		"PathSubstitutions": []M{}, "SortReplaceCharacters": []string{}, "SortRemoveCharacters": []string{}, "SortRemoveWords": []string{"the", "a", "an"},
		"CodecsUsed": []string{}, "CorsHosts": []string{"*"},
		"TrickplayOptions": M{"EnableHwAcceleration": false, "EnableHwEncoding": false, "EnableKeyFrameOnlyExtraction": false, "ScanBehavior": "NonBlocking",
			"ProcessPriority": "BelowNormal", "Interval": 10000, "WidthResolutions": []int{320}, "TileWidth": 10, "TileHeight": 10, "Qscale": 4, "JpegQuality": 90, "ProcessThreads": 1}}
}

func (s *Server) configSection(key string) M {
	switch key {
	case "livetv":
		return M{"TunerHosts": []M{}, "ListingProviders": []M{}, "MediaLocationsCreated": []string{}}
	case "encoding":
		return M{"EncodingThreadCount": -1, "HardwareAccelerationType": "none", "H264Crf": 23, "H265Crf": 28, "EncoderPreset": "auto", "MaxMuxingQueueSize": 2048,
			"EncoderAppPathDisplay": s.Lib.FFmpeg, "HardwareDecodingCodecs": []string{}, "AllowOnDemandMetadataBasedKeyframeExtractionForExtensions": []string{"mkv"},
			"DownMixAudioBoost": 2, "DownMixStereoAlgorithm": "None", "DeinterlaceMethod": "yadif", "TonemappingAlgorithm": "hable", "TonemappingMode": "auto",
			"TonemappingRange": "auto", "HlsAudioSeekStrategy": "TrimCopiedAudio", "EnableHardwareEncoding": false, "EnableSubtitleExtraction": true}
	case "network":
		return M{"BaseUrl": "", "EnableRemoteAccess": true, "EnableIPv4": true, "EnableIPv6": true, "EnableHttps": false, "RequireHttps": false,
			"InternalHttpPort": s.Port, "PublicHttpPort": s.Port, "InternalHttpsPort": 8920, "PublicHttpsPort": 8920, "AutoDiscovery": true, "KnownProxies": []string{},
			"LocalNetworkSubnets": []string{}, "LocalNetworkAddresses": []string{}, "RemoteIPFilter": []string{}, "PublishedServerUriBySubnet": []string{},
			"VirtualInterfaceNames": []string{}}
	}
	return M{}
}
