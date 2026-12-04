package api

import "git.buetow.org/player/player-server/internal/service"

func qualityDownloadService(compat service.CompatStreamService) service.QualityStreamService {
	quality, _ := compat.(service.QualityStreamService)
	return quality
}
