package loggraphhandler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/dmitriitimoshenko/nmrih/log_api/internal/pkg/dto"
	"github.com/dmitriitimoshenko/nmrih/log_api/internal/pkg/enums"
	"github.com/gin-gonic/gin"
)

const (
	errorKey = "error"
	dataKey  = "data"
)

type Handler struct {
	redisCache    redisCache
	csvRepository csvRepository
	csvParser     csvParser
	graphService  graphService
	defaultTTL    time.Duration
	cacheTimeout  time.Duration
}

func NewLogGraphHandler(
	redisCache redisCache,
	csvRepository csvRepository,
	csvParser csvParser,
	graphService graphService,
) *Handler {
	logGraphHandlerCacheTTLMinutes, err := strconv.Atoi(os.Getenv("LOG_GRAPH_HANDLER_CACHE_TTL_MINUTES"))
	if err != nil || logGraphHandlerCacheTTLMinutes <= 0 {
		log.Printf("LOG_GRAPH_HANDLER_CACHE_TTL_MINUTES not set or invalid (%v), using default value of 5\n", err)
		logGraphHandlerCacheTTLMinutes = 5
	}
	logGraphHandlerCacheTTL := time.Duration(logGraphHandlerCacheTTLMinutes) * time.Minute

	cacheTimeoutSeconds, err := strconv.Atoi(os.Getenv("LOG_GRAPH_HANDLER_CACHE_TIMEOUT_SECONDS"))
	if err != nil || cacheTimeoutSeconds <= 0 {
		log.Printf("LOG_GRAPH_HANDLER_CACHE_TIMEOUT_SECONDS not set or invalid (%v), using default value of 10\n", err)
		cacheTimeoutSeconds = 10
	}
	cacheTimeout := time.Duration(cacheTimeoutSeconds) * time.Second

	return &Handler{
		redisCache:    redisCache,
		csvRepository: csvRepository,
		csvParser:     csvParser,
		graphService:  graphService,
		defaultTTL:    logGraphHandlerCacheTTL,
		cacheTimeout:  cacheTimeout,
	}
}

func (h *Handler) Graph(ctx *gin.Context) {
	graphTypeParam, ok := ctx.GetQuery("type")
	if !ok {
		ctx.JSON(http.StatusBadRequest, gin.H{errorKey: "invalid graph type"})
		ctx.Abort()
		return
	}
	graphType := enums.GraphType(graphTypeParam)
	if !graphType.IsValid() {
		ctx.JSON(http.StatusBadRequest, gin.H{errorKey: "invalid graph type"})
		ctx.Abort()
		return
	}

	cached, err := h.getCacheIfApplicable(ctx, graphType)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{errorKey: err.Error()})
		ctx.Abort()
		return
	}
	if cached != nil {
		var response gin.H
		if err := json.Unmarshal([]byte(*cached), &response); err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{errorKey: err.Error()})
			ctx.Abort()
			return
		}
		ctx.JSON(http.StatusOK, response)
		return
	}

	logs, ok := h.readLogsIfNeeded(ctx, graphType)
	if !ok {
		return
	}

	response, ok := h.getResponseByGraphType(graphType, logs)
	if !ok {
		ctx.JSON(http.StatusInternalServerError, response)
		ctx.Abort()
		return
	}

	if err := h.saveCacheIfApplicable(ctx, graphType, response); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{errorKey: err.Error()})
		ctx.Abort()
		return
	}

	ctx.JSON(http.StatusOK, response)
}

// readLogsIfNeeded returns false once it has answered the request itself.
func (h *Handler) readLogsIfNeeded(ctx *gin.Context, graphType enums.GraphType) ([]*dto.LogData, bool) {
	if !graphType.NeedsLogs() {
		return nil, true
	}

	data, err := h.csvRepository.GetAllCSVData()
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{errorKey: err.Error()})
		ctx.Abort()
		return nil, false
	}

	logs, err := h.csvParser.Parse(data)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{errorKey: err.Error()})
		ctx.Abort()
		return nil, false
	}

	return logs, true
}

func (h *Handler) getCacheIfApplicable(ctx context.Context, graphType enums.GraphType) (*string, error) {
	if !graphType.CanCache() {
		return nil, nil
	}

	return h.redisCache.GetWithTimeout(ctx, "graph_data:"+graphType.String(), h.cacheTimeout)
}

func (h *Handler) saveCacheIfApplicable(ctx context.Context, graphType enums.GraphType, response gin.H) error {
	if !graphType.CanCache() {
		return nil
	}

	responseJSONBytes, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("failed to marshal response: %w", err)
	}

	if err := h.redisCache.SetWithTimeout(
		ctx,
		"graph_data:"+graphType.String(),
		string(responseJSONBytes),
		&h.defaultTTL,
		h.cacheTimeout,
	); err != nil {
		return fmt.Errorf("failed to save cached graph data: %w", err)
	}

	return nil
}

func (h *Handler) getResponseByGraphType(graphType enums.GraphType, logs []*dto.LogData) (gin.H, bool) {
	switch graphType {
	case enums.GraphTypes.TopTimeSpentGraphType():
		{
			return gin.H{dataKey: h.graphService.TopTimeSpent(logs)}, true
		}
	case enums.GraphTypes.TopCountriesGraphType():
		{
			return gin.H{dataKey: h.graphService.TopCountries(logs)}, true
		}
	case enums.GraphTypes.PlayersInfoGraphType():
		{
			result, err := h.graphService.PlayersInfo()
			if err != nil {
				return gin.H{errorKey: err.Error()}, false
			}
			return gin.H{dataKey: result}, true
		}
	case enums.GraphTypes.OnlineStatisticsGraphType():
		{
			return gin.H{dataKey: h.graphService.OnlineStatistics(logs)}, true
		}
	default:
		{
			return gin.H{dataKey: "none"}, true
		}
	}
}
